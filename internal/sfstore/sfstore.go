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

	"octopus/internal/notes"
	"octopus/internal/pipeline"
	"octopus/internal/registry"
	"octopus/internal/salesforce"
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

func (s *Store) NotesAfter(ctx context.Context, after notes.Cursor, until time.Time, limit int) ([]notes.Note, error) {
	// System timestamps have whole-second precision, so the cursor compares
	// exactly. The Id tie-break pages through notes saved in the same second.
	ts := after.LastModified.UTC().Format(soqlDateTime)
	from := "LastModifiedDate >= " + ts // fresh start: no note processed at ts yet
	if after.ID != "" {
		from = fmt.Sprintf("(LastModifiedDate > %s OR (LastModifiedDate = %s AND Id > %s))", ts, ts, salesforce.Quote(after.ID))
	}
	return s.queryNotes(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s AND LastModifiedDate <= %s "+
		"ORDER BY LastModifiedDate, Id LIMIT %d", noteFields, notes.Object, from, until.UTC().Format(soqlDateTime), limit))
}

// ClientNotes returns up to limit of a client's session notes, newest
// first, or only the note with noteID if it's given. The pipeline doesn't
// use it: it's for the preview command.
func (s *Store) ClientNotes(ctx context.Context, clientID, noteID string, limit int) ([]notes.Note, error) {
	where := "maica_cc__Contact__r.AccountId = " + salesforce.Quote(clientID)
	if noteID != "" {
		where += " AND Id = " + salesforce.Quote(noteID)
	}
	return s.queryNotes(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY CreatedDate DESC, Id DESC LIMIT %d",
		noteFields, notes.Object, where, limit))
}

func (s *Store) queryNotes(ctx context.Context, soql string) ([]notes.Note, error) {
	rows, err := salesforce.Query[noteRow](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	out := make([]notes.Note, 0, len(rows))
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

func (s *Store) toNote(r noteRow) (notes.Note, error) {
	lm, err := time.Parse(sfDateTime, r.LastModifiedDate)
	if err != nil {
		return notes.Note{}, fmt.Errorf("bad LastModifiedDate")
	}
	n := notes.Note{ID: r.ID, Name: r.Name, AuthorID: r.CreatedByID, LastModified: lm}
	if r.Notes != nil {
		n.Text = notes.PlainText(*r.Notes)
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
// A risk's fields are labelled with the payload keys of the Risk__c field
// maps (CREATE_RISK, UPDATE_RISK), so the model can tell which key holds
// which text.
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
		ID     string  `json:"Id"`
		Goal   *string `json:"Goal__c"`
		Status *string `json:"Status__c"`
	}](ctx, s.Client, fmt.Sprintf("SELECT Id, Goal__c, Status__c FROM Goals__c "+
		"WHERE Client_Name__c = %s AND Status__c != 'Achieved' ORDER BY CreatedDate DESC", client))
	if err != nil {
		return nil, fmt.Errorf("goals: %w", err)
	}
	out := make([]pipeline.ContextRecord, 0, len(risks)+len(goals))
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
		out = append(out, pipeline.ContextRecord{ID: g.ID, Object: "Goals__c", Summary: fmt.Sprintf("Goal: %s (status: %s)",
			orNone(g.Goal), orNone(g.Status))})
	}
	return out, nil
}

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
	Evidence      *string `json:"Evidence_Quote__c"`
	Payload       *string `json:"Proposed_Payload__c"`
}

func (s *Store) Suggestions(ctx context.Context, sourceID string) ([]pipeline.Existing, error) {
	soql := "SELECT Id, Idempotency_Key__c, Action_Type__c, Target_Record_Id__c, Status__c, Source_Version__c, " +
		"Evidence_Quote__c, Proposed_Payload__c " +
		"FROM Suggestion__c WHERE Source_Record_Id__c = " + salesforce.Quote(sourceID)
	rows, err := salesforce.Query[suggestionRow](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	out := make([]pipeline.Existing, 0, len(rows))
	for _, r := range rows {
		e := pipeline.Existing{ID: r.ID, Key: r.Key, ActionType: r.ActionType, Status: r.Status}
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
