// Package sfstore implements pipeline.Store with the Salesforce REST API,
// as the Octopus integration user.
package sfstore

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"octopus/internal/pipeline"
	"octopus/internal/registry"
	"octopus/internal/salesforce"
	"octopus/internal/source"
	"octopus/internal/text"
)

const (
	suggestionObject = "Suggestion__c"
	idempotencyField = "Idempotency_Key__c"
	sfDateTime       = "2006-01-02T15:04:05.000-0700" // how the REST API returns datetimes
	soqlDateTime     = "2006-01-02T15:04:05Z"         // SOQL datetime literal (UTC)
	writeDateTime    = "2006-01-02T15:04:05.000Z"
)

type Store struct {
	Client *salesforce.Client
	// TZ is the org's time zone, used to date a note by its creation time
	// when it has no appointment date.
	TZ *time.Location

	describes describeCache // assessment objects
}

var _ pipeline.Store = (*Store)(nil)

type noteRow struct {
	ID               string  `json:"Id"`
	Name             string  `json:"Name"`
	Notes            *string `json:"maica_cc__Notes__c"`
	CreatedByID      string  `json:"CreatedById"`
	CreatedDate      string  `json:"CreatedDate"`
	LastModifiedDate string  `json:"LastModifiedDate"`
	AppointmentDate  *string `json:"Appointment_Date__c"`
	Contact          *struct {
		AccountID *string `json:"AccountId"`
		FirstName *string `json:"FirstName"`
		LastName  *string `json:"LastName"`
	} `json:"maica_cc__Contact__r"`
	CreatedBy *struct {
		FirstName *string `json:"FirstName"`
		LastName  *string `json:"LastName"`
	} `json:"CreatedBy"`
}

// noteFields is what every note query selects: the fields of noteRow.
const noteFields = "Id, Name, maica_cc__Notes__c, maica_cc__Contact__r.AccountId, maica_cc__Contact__r.FirstName, " +
	"maica_cc__Contact__r.LastName, CreatedById, CreatedBy.FirstName, CreatedBy.LastName, CreatedDate, " +
	"LastModifiedDate, Appointment_Date__c"

// RecordsAfter returns a source's records after the cursor: notes by
// LastModifiedDate, assessments by Completed_At__c (so edits after
// completion don't bring one back).
func (s *Store) RecordsAfter(ctx context.Context, src source.Spec, after source.Cursor, until time.Time, limit int) ([]source.Record, error) {
	switch src.Object {
	case source.Notes.Object:
		return s.notesAfter(ctx, after, until, limit)
	case source.CallLogs.Object:
		return s.callsAfter(ctx, after, until, limit)
	}
	return s.assessmentsAfter(ctx, src, after, until, limit)
}

// ClientRecords returns up to limit of a client's records of one source,
// newest first, or only the record with id if it's given. Assessments of
// any status are included. The pipeline doesn't use it: it's for the
// preview command.
func (s *Store) ClientRecords(ctx context.Context, src source.Spec, clientID, id string, limit int) ([]source.Record, error) {
	switch src.Object {
	case source.Notes.Object:
		return s.clientNotes(ctx, clientID, id, limit)
	case source.CallLogs.Object:
		return s.clientCalls(ctx, clientID, id, limit)
	}
	where := "Client_Name__c = " + salesforce.Quote(clientID)
	if id != "" {
		where += " AND Id = " + salesforce.Quote(id)
	}
	return s.queryAssessments(ctx, src, where, "CreatedDate DESC, Id DESC", limit)
}

func (s *Store) notesAfter(ctx context.Context, after source.Cursor, until time.Time, limit int) ([]source.Record, error) {
	// System timestamps have whole-second precision, so the cursor compares
	// exactly. The Id tie-break pages through notes saved in the same second.
	ts := after.Version.UTC().Format(soqlDateTime)
	from := "LastModifiedDate >= " + ts // fresh start: no note processed at ts yet
	if after.ID != "" {
		from = fmt.Sprintf("(LastModifiedDate > %s OR (LastModifiedDate = %s AND Id > %s))", ts, ts, salesforce.Quote(after.ID))
	}
	return s.queryNotes(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s AND LastModifiedDate <= %s "+
		"ORDER BY LastModifiedDate, Id LIMIT %d", noteFields, source.Notes.Object, from, until.UTC().Format(soqlDateTime), limit))
}

func (s *Store) clientNotes(ctx context.Context, clientID, noteID string, limit int) ([]source.Record, error) {
	where := "maica_cc__Contact__r.AccountId = " + salesforce.Quote(clientID)
	if noteID != "" {
		where += " AND Id = " + salesforce.Quote(noteID)
	}
	return s.queryNotes(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY CreatedDate DESC, Id DESC LIMIT %d",
		noteFields, source.Notes.Object, where, limit))
}

func (s *Store) queryNotes(ctx context.Context, soql string) ([]source.Record, error) {
	rows, err := salesforce.Query[noteRow](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	out := make([]source.Record, 0, len(rows))
	for _, r := range rows {
		n, err := s.toNote(r)
		if err != nil {
			return nil, fmt.Errorf("note %s: %w", r.ID, err)
		}
		out = append(out, n)
	}
	return out, nil
}

// Client is a client found by FindClients.
type Client struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
}

// idPattern is a 15- or 18-character Account Id.
var idPattern = regexp.MustCompile(`^001[0-9A-Za-z]{12}([0-9A-Za-z]{3})?$`)

// FindClients finds clients (Person Accounts) by Id or by name. A name
// matches exactly first (SOQL ignores case); if nothing does, anywhere in
// the name. At most 20 are returned. Used by the preview command, not by
// the pipeline.
func (s *Store) FindClients(ctx context.Context, idOrName string) ([]Client, error) {
	idOrName = strings.TrimSpace(idOrName)
	if idOrName == "" {
		return nil, nil
	}
	const q = "SELECT Id, Name FROM Account WHERE IsPersonAccount = true AND %s ORDER BY Name, Id LIMIT 20"
	if idPattern.MatchString(idOrName) {
		return salesforce.Query[Client](ctx, s.Client, fmt.Sprintf(q, "Id = "+salesforce.Quote(idOrName)))
	}
	found, err := salesforce.Query[Client](ctx, s.Client, fmt.Sprintf(q, "Name = "+salesforce.Quote(idOrName)))
	if err != nil || len(found) > 0 {
		return found, err
	}
	return salesforce.Query[Client](ctx, s.Client, fmt.Sprintf(q, "Name LIKE "+salesforce.QuoteLike(idOrName)))
}

func (s *Store) toNote(r noteRow) (source.Record, error) {
	lm, err := time.Parse(sfDateTime, r.LastModifiedDate)
	if err != nil {
		return source.Record{}, fmt.Errorf("bad LastModifiedDate")
	}
	n := source.Record{Spec: source.Notes, ID: r.ID, Name: r.Name, AuthorID: r.CreatedByID, Version: lm, LastModified: lm}
	if r.Notes != nil {
		n.Text = text.PlainText(*r.Notes)
	}
	if r.Contact != nil {
		n.ClientID = deref(r.Contact.AccountID)
		n.ClientFirstName, n.ClientLastName = deref(r.Contact.FirstName), deref(r.Contact.LastName)
	}
	if r.CreatedBy != nil {
		n.AuthorFirstName, n.AuthorLastName = deref(r.CreatedBy.FirstName), deref(r.CreatedBy.LastName)
	}
	if r.AppointmentDate != nil && *r.AppointmentDate != "" {
		n.Date = *r.AppointmentDate
	} else if cd, err := time.Parse(sfDateTime, r.CreatedDate); err == nil {
		n.Date = cd.In(s.TZ).Format(time.DateOnly)
	}
	return n, nil
}

func (s *Store) Registry(ctx context.Context) (registry.Registry, []string, error) {
	rows, err := salesforce.Query[registry.Row](ctx, s.Client, registry.Query)
	if err != nil {
		return nil, nil, err
	}
	describes := map[string]salesforce.ObjectDescribe{}
	var problems []string
	for _, r := range rows {
		obj := r.Target_Object__c
		if _, done := describes[obj]; done || obj == "" {
			continue
		}
		d, err := s.Client.Describe(ctx, obj)
		if err != nil {
			if pipeline.Transient(err) {
				return nil, nil, err
			}
			problems = append(problems, fmt.Sprintf("describe %s: %s", obj, pipeline.SafeError(err)))
		}
		describes[obj] = d
	}
	reg, more := registry.Build(rows, describes)
	return reg, append(problems, more...), nil
}

func (s *Store) StaffByUser(ctx context.Context, userIDs []string) (map[string]string, error) {
	quoted := make([]string, len(userIDs))
	for i, id := range userIDs {
		quoted[i] = salesforce.Quote(id)
	}
	soql := "SELECT Id, User__c FROM Staff__c WHERE Inactive__c = false AND User__c IN (" + strings.Join(quoted, ", ") + ")"
	rows, err := salesforce.Query[struct {
		ID     string `json:"Id"`
		UserID string `json:"User__c"`
	}](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	ambiguous := map[string]bool{}
	for _, r := range rows {
		if _, dup := out[r.UserID]; dup || ambiguous[r.UserID] {
			ambiguous[r.UserID] = true
			delete(out, r.UserID)
			continue
		}
		out[r.UserID] = r.ID
	}
	return out, nil
}

// ClientContext returns the client's current risks and the goals not yet
// achieved, with their content, so a suggester can recognise a record and
// propose an update that keeps what's already there. Summaries are
// pseudonymised before a model sees them, and there's no limit on their
// length (the privacy officer's concern is names, not volume; see CLAUDE.md).
//
// Fields are labelled with the payload keys of the field maps (CREATE_RISK
// and UPDATE_RISK, CREATE_GOAL and UPDATE_GOAL, UPDATE_PROFILE), so the
// model can tell which key holds which text.
//
// The client's profile (fields on their Account) comes last, always, even
// when it's blank: UPDATE_PROFILE targets it, and a blank field is one a
// record can fill.
func (s *Store) ClientContext(ctx context.Context, clientID string) ([]pipeline.ContextRecord, error) {
	client := salesforce.Quote(clientID)
	risks, err := salesforce.Query[struct {
		ID               string  `json:"Id"`
		Category         *string `json:"Category__c"`
		Status           *string `json:"Risk_Status__c"`
		Details          *string `json:"Risk_Details__c"`
		WhoIsAtRisk      *string `json:"Who_Is_At_Risk__c"`
		ImpactedActivity *string `json:"Impacted_Activity__c"`
		ControlMeasures  *string `json:"Risk_Control_Measures__c"`
		Impact           *string `json:"Risk_Impact__c"`
		Probability      *string `json:"Risk_Probability__c"`
		ReviewDate       *string `json:"Review_Date__c"`
	}](ctx, s.Client, fmt.Sprintf("SELECT Id, Category__c, Risk_Status__c, Risk_Details__c, Who_Is_At_Risk__c, "+
		"Impacted_Activity__c, Risk_Control_Measures__c, Risk_Impact__c, Risk_Probability__c, Review_Date__c FROM Risk__c "+
		"WHERE Client_Name__c = %s AND Risk_Status__c = 'Current' ORDER BY CreatedDate DESC", client))
	if err != nil {
		return nil, fmt.Errorf("risks: %w", err)
	}
	goals, err := salesforce.Query[struct {
		ID            string  `json:"Id"`
		Goal          *string `json:"Goal__c"`
		Status        *string `json:"Status__c"`
		Progress      *string `json:"Progress__c"`
		RelatedTo     *string `json:"Related_To__c"`
		PlanToAchieve *string `json:"Plan_to_Achieve__c"`
		Barriers      *string `json:"Identified_Barriers_or_Concerns__c"`
		TargetDate    *string `json:"Target_Date__c"`
		ReviewDate    *string `json:"Review_Date__c"`
	}](ctx, s.Client, fmt.Sprintf("SELECT Id, Goal__c, Status__c, Progress__c, Related_To__c, Plan_to_Achieve__c, "+
		"Identified_Barriers_or_Concerns__c, Target_Date__c, Review_Date__c FROM Goals__c "+
		"WHERE Client_Name__c = %s AND Status__c != 'Achieved' ORDER BY CreatedDate DESC", client))
	if err != nil {
		return nil, fmt.Errorf("goals: %w", err)
	}
	// Clinical events from the past year, so a model can tell when a
	// record reports one already on file. Unlike risks and goals they pile
	// up for as long as a client is with us, and one from years ago isn't
	// what a new record repeats.
	since := time.Now().In(s.TZ).AddDate(0, -eventMonths, 0).Format(time.DateOnly)
	events, err := salesforce.Query[struct {
		ID       string  `json:"Id"`
		Category *string `json:"Category__c"`
		Date     *string `json:"Date_Reported__c"`
		Detail   *string `json:"Detail__c"`
	}](ctx, s.Client, fmt.Sprintf("SELECT Id, Category__c, Date_Reported__c, Detail__c FROM Clinicial_Indicator__c "+
		"WHERE Client_Name__c = %s AND (Date_Reported__c >= %s OR (Date_Reported__c = null AND CreatedDate >= LAST_N_MONTHS:%d)) "+
		"ORDER BY Date_Reported__c DESC NULLS FIRST, CreatedDate DESC", client, since, eventMonths))
	if err != nil {
		return nil, fmt.Errorf("clinical events: %w", err)
	}
	// Incidents and complaints from the past year, for the same reason.
	// Many are lodged days after the visit, so a new one may well not be
	// here yet when its note is read.
	incidents, err := salesforce.Query[struct {
		ID        string  `json:"Id"`
		EventType *string `json:"Event_Type__c"`
		Type      *string `json:"Incident_Type__c"`
		Date      *string `json:"Date_of_Event__c"`
		Status    *string `json:"Event_Status__c"`
		Summary   *string `json:"Summary_of_Event__c"`
	}](ctx, s.Client, fmt.Sprintf("SELECT Id, Event_Type__c, Incident_Type__c, Date_of_Event__c, Event_Status__c, Summary_of_Event__c "+
		"FROM Incidents_Complaints__c "+
		"WHERE Client_Name__c = %s AND (Date_of_Event__c >= %s OR (Date_of_Event__c = null AND CreatedDate >= LAST_N_MONTHS:%d)) "+
		"ORDER BY Date_of_Event__c DESC NULLS FIRST, CreatedDate DESC", client, since, eventMonths))
	if err != nil {
		return nil, fmt.Errorf("incidents: %w", err)
	}
	profile, err := salesforce.Query[struct {
		ID                    string  `json:"Id"`
		KeyMedicalInfo        *string `json:"Key_Medical_Info__c"`
		Medications           *string `json:"Medications__c"`
		Allergies             *string `json:"Allergies__c"`
		FunctionalDetails     *string `json:"Functional_Details__c"`
		MobilityDetails       *string `json:"Mobility_Details__c"`
		FallsHistory          *string `json:"Falls_History_and_Details__c"`
		ClinicalIndicators    *string `json:"Clinical_Indicators__c"`
		CognitionAndWellbeing *string `json:"Cognition_and_Emotional_Wellbeing__c"`
		WorkerNotes           *string `json:"Support_Considerations__c"`
		InternalNotes         *string `json:"Special_Considerations__c"`
	}](ctx, s.Client, fmt.Sprintf("SELECT Id, Key_Medical_Info__c, Medications__c, Allergies__c, Functional_Details__c, "+
		"Mobility_Details__c, Falls_History_and_Details__c, Clinical_Indicators__c, Cognition_and_Emotional_Wellbeing__c, "+
		"Support_Considerations__c, Special_Considerations__c FROM Account WHERE Id = %s", client))
	if err != nil {
		return nil, fmt.Errorf("profile: %w", err)
	}
	out := make([]pipeline.ContextRecord, 0, len(risks)+len(goals)+len(events)+len(incidents)+len(profile))
	for _, r := range risks {
		var b strings.Builder
		fmt.Fprintf(&b, "Risk: %s (status: %s)", strings.ReplaceAll(orNone(r.Category), ";", ", "), orNone(r.Status))
		for _, f := range []struct {
			key string
			val *string
		}{
			{"category", r.Category}, {"details", r.Details}, {"whoIsAtRisk", r.WhoIsAtRisk},
			{"impactedActivity", r.ImpactedActivity}, {"controlMeasures", r.ControlMeasures},
			{"impact", r.Impact}, {"probability", r.Probability}, {"reviewDate", r.ReviewDate},
		} {
			if v := strings.TrimSpace(deref(f.val)); v != "" {
				fmt.Fprintf(&b, "\n%s: %s", f.key, v)
			}
		}
		out = append(out, pipeline.ContextRecord{ID: r.ID, Object: "Risk__c", Summary: b.String()})
	}
	for _, g := range goals {
		var b strings.Builder
		fmt.Fprintf(&b, "Goal (status: %s)", orNone(g.Status))
		for _, f := range []struct {
			key string
			val *string
		}{
			{"goal", g.Goal}, {"status", g.Status}, {"progress", g.Progress}, {"relatedTo", g.RelatedTo},
			{"planToAchieve", g.PlanToAchieve}, {"barriers", g.Barriers}, {"targetDate", g.TargetDate},
			{"reviewDate", g.ReviewDate},
		} {
			if v := strings.TrimSpace(deref(f.val)); v != "" {
				fmt.Fprintf(&b, "\n%s: %s", f.key, v)
			}
		}
		out = append(out, pipeline.ContextRecord{ID: g.ID, Object: "Goals__c", Summary: b.String()})
	}
	for _, e := range events {
		var b strings.Builder
		fmt.Fprintf(&b, "Clinical event: %s (date: %s)", orNone(e.Category), orNone(e.Date))
		if v := strings.TrimSpace(deref(e.Detail)); v != "" {
			fmt.Fprintf(&b, "\ndetail: %s", v)
		}
		out = append(out, pipeline.ContextRecord{ID: e.ID, Object: "Clinicial_Indicator__c", Summary: b.String()})
	}
	for _, i := range incidents {
		kind := strings.TrimSpace(deref(i.EventType))
		if kind == "" {
			kind = "Incident"
		}
		var b strings.Builder
		if kind == "Complaint" { // its type is Complaint too
			fmt.Fprintf(&b, "Complaint (date: %s; status: %s)", orNone(i.Date), orNone(i.Status))
		} else {
			fmt.Fprintf(&b, "%s: %s (date: %s; status: %s)", kind, orNone(i.Type), orNone(i.Date), orNone(i.Status))
		}
		if v := strings.TrimSpace(deref(i.Summary)); v != "" {
			fmt.Fprintf(&b, "\nsummary: %s", v)
		}
		out = append(out, pipeline.ContextRecord{ID: i.ID, Object: "Incidents_Complaints__c", Summary: b.String()})
	}
	for _, p := range profile {
		var b strings.Builder
		b.WriteString("Client profile")
		blank := true
		for _, f := range []struct {
			key string
			val *string
		}{
			{"keyMedicalInfo", p.KeyMedicalInfo}, {"medications", p.Medications}, {"allergies", p.Allergies},
			{"functionalDetails", p.FunctionalDetails}, {"mobilityDetails", p.MobilityDetails},
			{"fallsHistory", p.FallsHistory}, {"clinicalIndicators", p.ClinicalIndicators},
			{"cognitionAndWellbeing", p.CognitionAndWellbeing}, {"workerNotes", p.WorkerNotes},
			{"internalNotes", p.InternalNotes},
		} {
			if v := strings.TrimSpace(deref(f.val)); v != "" {
				fmt.Fprintf(&b, "\n%s: %s", f.key, v)
				blank = false
			}
		}
		if blank {
			b.WriteString(" (every field blank)")
		}
		out = append(out, pipeline.ContextRecord{ID: p.ID, Object: "Account", Summary: b.String()})
	}
	return out, nil
}

// eventMonths is how far back the client context's clinical events and
// incidents go.
const eventMonths = 12

func orNone(s *string) string {
	if s == nil || strings.TrimSpace(*s) == "" {
		return "(none)"
	}
	return strings.Join(strings.Fields(*s), " ")
}

type suggestionRow struct {
	ID            string  `json:"Id"`
	Key           string  `json:"Idempotency_Key__c"`
	ActionType    string  `json:"Action_Type__c"`
	TargetID      *string `json:"Target_Record_Id__c"`
	Status        string  `json:"Status__c"`
	SourceVersion *string `json:"Source_Version__c"`
	RunID         *string `json:"Run_Id__c"`
	Evidence      *string `json:"Evidence_Quote__c"`
	Payload       *string `json:"Proposed_Payload__c"`
}

func (s *Store) Suggestions(ctx context.Context, sourceID string) ([]pipeline.Existing, error) {
	soql := "SELECT Id, Idempotency_Key__c, Action_Type__c, Target_Record_Id__c, Status__c, Source_Version__c, " +
		"Run_Id__c, Evidence_Quote__c, Proposed_Payload__c " +
		"FROM Suggestion__c WHERE Source_Record_Id__c = " + salesforce.Quote(sourceID)
	rows, err := salesforce.Query[suggestionRow](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	out := make([]pipeline.Existing, 0, len(rows))
	for _, r := range rows {
		e := pipeline.Existing{ID: r.ID, Key: r.Key, ActionType: r.ActionType, Status: r.Status, RunID: deref(r.RunID)}
		if r.TargetID != nil {
			e.TargetID = *r.TargetID
		}
		if r.Evidence != nil {
			e.Evidence = *r.Evidence
		}
		if r.Payload != nil {
			e.Payload = *r.Payload
		}
		if r.SourceVersion == nil {
			continue // not written by Octopus; never matched or superseded
		}
		t, err := time.Parse(sfDateTime, *r.SourceVersion)
		if err != nil {
			continue
		}
		e.SourceVersion = t
		out = append(out, e)
	}
	return out, nil
}

func (s *Store) Upsert(ctx context.Context, sugs []pipeline.Suggestion) error {
	recs := make([]salesforce.Record, 0, len(sugs))
	for _, sg := range sugs {
		payload, err := json.Marshal(sg.Payload)
		if err != nil {
			return err
		}
		r := salesforce.NewRecord(suggestionObject)
		r[idempotencyField] = sg.Key
		r["Status__c"] = sg.Status
		r["Action_Type__c"] = sg.ActionType
		r["Client__c"] = sg.ClientID
		r["Assigned_To__c"] = nilIfEmpty(sg.AssignedTo)
		r["Source_Object__c"] = sg.SourceObject
		r["Source_Record_Id__c"] = sg.SourceID
		r["Source_Version__c"] = sg.SourceVersion.UTC().Format(writeDateTime)
		r["Target_Record_Id__c"] = nilIfEmpty(sg.TargetID)
		r["Proposed_Payload__c"] = string(payload)
		r["Evidence_Quote__c"] = sg.Evidence
		r["Rationale__c"] = sg.Rationale
		r["Confidence__c"] = sg.Confidence
		r["Run_Id__c"] = sg.RunID
		r["Model__c"] = sg.Model
		r["Prompt_Version__c"] = sg.PromptVersion
		recs = append(recs, r)
	}
	res, err := s.Client.UpsertCollection(ctx, suggestionObject, idempotencyField, true, recs)
	if err != nil {
		return err
	}
	return writeError(res)
}

func (s *Store) Supersede(ctx context.Context, ids []string) error {
	recs := make([]salesforce.Record, 0, len(ids))
	for _, id := range ids {
		r := salesforce.NewRecord(suggestionObject)
		r["id"] = id
		r["Status__c"] = pipeline.StatusSuperseded
		recs = append(recs, r)
	}
	res, err := s.Client.UpdateCollection(ctx, false, recs)
	if err != nil {
		return err
	}
	return writeError(res)
}

// rolledBack is the code an all-or-none write gives the records that were
// fine but rolled back because another one failed.
const rolledBack = "ALL_OR_NONE_OPERATION_ROLLED_BACK"

// writeError summarises per-record failures by status code (no messages).
// It's transient only if every real failure is: the rolled-back records say
// nothing about whether a retry will work.
func writeError(res []salesforce.SaveResult) error {
	we := &pipeline.WriteError{}
	real := 0
	transient := true
	for _, r := range res {
		if r.Success {
			continue
		}
		we.Failed++
		for _, e := range r.Errors {
			if !slices.Contains(we.Codes, e.StatusCode) {
				we.Codes = append(we.Codes, e.StatusCode)
			}
			if e.StatusCode == rolledBack {
				continue
			}
			real++
			if !salesforce.IsTransient(&salesforce.APIError{Status: 400, Code: e.StatusCode}) {
				transient = false
			}
		}
	}
	if we.Failed == 0 {
		return nil
	}
	we.Transient = real > 0 && transient
	return we
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
