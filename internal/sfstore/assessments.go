package sfstore

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"octopus/internal/salesforce"
	"octopus/internal/source"
	"octopus/internal/text"
)

// assessment is how one assessment object maps onto a source.Record. Both
// objects link straight to the client's Person Account, have Status__c
// (Draft, Complete) and Completed_At__c, set by a flow when Status becomes
// Complete. Octopus reads an assessment once, when it's completed.
type assessment struct {
	// authorField is a User lookup naming the practitioner; when it's blank
	// (or the object has none), the record's creator is the author.
	authorField string
	dateField   string
	// people are fields holding other people's names (contacts, GP): they
	// get [CONTACT_n] tokens.
	people []string
	// skip are fields that say nothing about the client.
	skip []string
}

var assessments = map[string]assessment{
	source.AHAssessments.Object: {
		authorField: "Practitioner__c",
		dateField:   "Assessment_Date__c",
		// GP__c is a formula: the client's GP's name and practice address.
		// The name is tokenised; the field isn't sent (an address says
		// nothing the model needs and hints at where the client lives).
		people: []string{"GP__c"},
		skip:   []string{"GP__c"},
	},
	source.SAHAssessments.Object: {
		dateField: "Assessment_Date__c",
		people:    []string{"Primary_Contact_Name__c", "Alternative_Contact_Name__c", "GP_Name__c"},
		// The Account-sync flow's flags, and the GP practice's address.
		skip: []string{"Update_Account__c", "Account_Updated__c", "GP_Practice_Name_and_Address__c"},
	},
}

// notRendered are fields every assessment has that aren't sent as content:
// they're Octopus's own inputs, or bookkeeping.
var notRendered = map[string]bool{
	"Name": true, "Status__c": true, "Completed_At__c": true, "Client_Name__c": true,
}

// renderedTypes are the field types sent as content. Ids, lookups, phone
// numbers and email addresses aren't: they say nothing a model needs.
var renderedTypes = map[string]bool{
	"string": true, "textarea": true, "picklist": true, "multipicklist": true, "boolean": true,
	"double": true, "int": true, "percent": true, "currency": true, "date": true, "datetime": true,
}

// formFields picks the fields of an assessment to send, in describe order.
// Formula fields aren't sent: they're derived from other fields or records
// (test scores from Tool__c, the client's GP), and show 0 or ":" when
// there's nothing to derive from.
func formFields(a assessment, fields []salesforce.FieldDescribe) []salesforce.FieldDescribe {
	var out []salesforce.FieldDescribe
	for _, f := range fields {
		if !f.Custom || f.Calculated || !renderedTypes[f.Type] || notRendered[f.Name] || f.Name == a.authorField ||
			slices.Contains(a.skip, f.Name) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// formLabels gives each field the label it's shown with. A label that more
// than one field shares ("Details", "Support Required": short labels for a
// form layout) is replaced by one made from the API name, which says what
// the field is: Lives_Alone_Support_Required__c becomes "Lives Alone
// Support Required".
func formLabels(fields []salesforce.FieldDescribe) map[string]string {
	count := map[string]int{}
	for _, f := range fields {
		count[strings.ToLower(f.Label)]++
	}
	out := make(map[string]string, len(fields))
	for _, f := range fields {
		if f.Label == "" || count[strings.ToLower(f.Label)] > 1 {
			out[f.Name] = labelFromName(f.Name)
		} else {
			out[f.Name] = f.Label
		}
	}
	return out
}

func labelFromName(api string) string {
	name := strings.TrimSuffix(api, "__c")
	if i := strings.Index(name, "__"); i >= 0 { // a namespace prefix
		name = name[i+2:]
	}
	return strings.Join(strings.FieldsFunc(name, func(r rune) bool { return r == '_' }), " ")
}

// renderForm turns an assessment's filled-in fields into text: one
// "Label: value" field per paragraph, blank lines between them, so evidence
// can be checked to come from a single field. Empty fields, and checkboxes
// left unticked, are left out.
func renderForm(fields []salesforce.FieldDescribe, labels map[string]string, row map[string]any) string {
	var parts []string
	for _, f := range fields {
		v := formValue(f, row[f.Name])
		if v == "" {
			continue
		}
		parts = append(parts, labels[f.Name]+": "+v)
	}
	return strings.Join(parts, "\n\n")
}

func formValue(f salesforce.FieldDescribe, raw any) string {
	switch v := raw.(type) {
	case nil:
		return ""
	case bool:
		if v {
			return "Yes"
		}
		return ""
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case string:
		if f.HTMLFormatted {
			v = text.PlainText(v)
		}
		if f.Type == "multipicklist" {
			v = strings.ReplaceAll(v, ";", "; ")
		}
		// Blank lines separate fields, so a value mustn't contain one.
		var lines []string
		for line := range strings.SplitSeq(v, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				lines = append(lines, line)
			}
		}
		return strings.Join(lines, "\n")
	default:
		return fmt.Sprint(v)
	}
}

// describeCache holds assessment describes for the life of the process: a
// field added in Salesforce is picked up on restart.
type describeCache struct {
	mu sync.Mutex
	m  map[string]salesforce.ObjectDescribe
}

func (s *Store) describe(ctx context.Context, object string) (salesforce.ObjectDescribe, error) {
	s.describes.mu.Lock()
	defer s.describes.mu.Unlock()
	if d, ok := s.describes.m[object]; ok {
		return d, nil
	}
	d, err := s.Client.Describe(ctx, object)
	if err != nil {
		return d, err
	}
	if s.describes.m == nil {
		s.describes.m = map[string]salesforce.ObjectDescribe{}
	}
	s.describes.m[object] = d
	return d, nil
}

// queryAssessments returns the assessments matching where, in the given
// order, rendered as records.
func (s *Store) queryAssessments(ctx context.Context, src source.Spec, where, order string, limit int) ([]source.Record, error) {
	a, ok := assessments[src.Object]
	if !ok {
		return nil, fmt.Errorf("unknown assessment object %s", src.Object)
	}
	d, err := s.describe(ctx, src.Object)
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", src.Object, err)
	}
	fields := formFields(a, d.Fields)
	labels := formLabels(fields)

	sel := []string{"Id", "Name", "Status__c", "Completed_At__c", "LastModifiedDate", "CreatedDate",
		"Client_Name__c", "Client_Name__r.FirstName", "Client_Name__r.LastName",
		"CreatedById", "CreatedBy.FirstName", "CreatedBy.LastName"}
	if a.authorField != "" {
		rel := strings.TrimSuffix(a.authorField, "__c") + "__r"
		sel = append(sel, a.authorField, rel+".FirstName", rel+".LastName")
	}
	seen := map[string]bool{}
	for _, f := range sel {
		seen[f] = true
	}
	for _, f := range fields {
		if !seen[f.Name] {
			sel = append(sel, f.Name)
			seen[f.Name] = true
		}
	}
	for _, f := range append([]string{a.dateField}, a.people...) {
		if f != "" && !seen[f] && hasField(d.Fields, f) {
			sel = append(sel, f)
			seen[f] = true
		}
	}
	soql := fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY %s LIMIT %d", strings.Join(sel, ", "), src.Object, where, order, limit)
	rows, err := salesforce.Query[map[string]any](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	out := make([]source.Record, 0, len(rows))
	for _, row := range rows {
		r, err := s.toAssessment(src, a, d.Fields, fields, labels, row)
		if err != nil {
			return nil, fmt.Errorf("%s %v: %w", src.Object, row["Id"], err)
		}
		out = append(out, r)
	}
	if err := s.setPrevious(ctx, src, a, out, rows); err != nil {
		return nil, fmt.Errorf("previous %s: %w", src.Object, err)
	}
	return out, nil
}

// setPrevious sets each record's Previous: the date (Assessment_Date__c,
// else when it was created) of the client's latest assessment of the same
// object created before it, other than Drafts.
// Assessments from before Status__c existed have none, and count. rows are
// the records' query rows, in the same order.
func (s *Store) setPrevious(ctx context.Context, src source.Spec, a assessment, recs []source.Record, rows []map[string]any) error {
	if len(recs) == 0 {
		return nil
	}
	var clients []string
	seen := map[string]bool{}
	for _, r := range recs {
		if r.ClientID != "" && !seen[r.ClientID] {
			seen[r.ClientID] = true
			clients = append(clients, salesforce.Quote(r.ClientID))
		}
	}
	if len(clients) == 0 {
		return nil
	}
	sel := "Id, Client_Name__c, CreatedDate"
	if a.dateField != "" {
		sel += ", " + a.dateField
	}
	earlier, err := salesforce.Query[map[string]any](ctx, s.Client, fmt.Sprintf(
		"SELECT %s FROM %s WHERE Client_Name__c IN (%s) AND (Status__c = null OR Status__c != 'Draft') ORDER BY CreatedDate, Id",
		sel, src.Object, strings.Join(clients, ", ")))
	if err != nil {
		return err
	}
	for i := range recs {
		created, err := time.Parse(sfDateTime, str(rows[i]["CreatedDate"]))
		if err != nil {
			return fmt.Errorf("bad CreatedDate")
		}
		for _, e := range earlier { // oldest first: the last match is the latest
			ec, err := time.Parse(sfDateTime, str(e["CreatedDate"]))
			// Created in the same second (say, in one batch): Ids increase.
			before := ec.Before(created) || ec.Equal(created) && str(e["Id"]) < recs[i].ID
			if err != nil || str(e["Client_Name__c"]) != recs[i].ClientID || str(e["Id"]) == recs[i].ID || !before {
				continue
			}
			recs[i].Previous = ec.In(s.TZ).Format(time.DateOnly)
			if a.dateField != "" && str(e[a.dateField]) != "" {
				recs[i].Previous = str(e[a.dateField])
			}
		}
	}
	return nil
}

func (s *Store) toAssessment(src source.Spec, a assessment, all, fields []salesforce.FieldDescribe,
	labels map[string]string, row map[string]any) (source.Record, error) {
	r := source.Record{Spec: src, ID: str(row["Id"]), Name: str(row["Name"]), Status: str(row["Status__c"]),
		ClientID: str(row["Client_Name__c"])}
	lm, err := time.Parse(sfDateTime, str(row["LastModifiedDate"]))
	if err != nil {
		return r, fmt.Errorf("bad LastModifiedDate")
	}
	r.LastModified = lm
	if c := str(row["Completed_At__c"]); c != "" {
		if r.Version, err = time.Parse(sfDateTime, c); err != nil {
			return r, fmt.Errorf("bad Completed_At__c")
		}
	}
	r.ClientFirstName, r.ClientLastName = names(row["Client_Name__r"])
	r.AuthorID = str(row["CreatedById"])
	r.AuthorFirstName, r.AuthorLastName = names(row["CreatedBy"])
	if a.authorField != "" && str(row[a.authorField]) != "" {
		r.AuthorID = str(row[a.authorField])
		r.AuthorFirstName, r.AuthorLastName = names(row[strings.TrimSuffix(a.authorField, "__c")+"__r"])
	}
	for _, f := range a.people {
		if v := strings.TrimSpace(str(row[f])); v != "" {
			r.Others = append(r.Others, v)
		}
	}
	switch {
	case a.dateField != "" && str(row[a.dateField]) != "":
		r.Date = str(row[a.dateField])
	case !r.Version.IsZero():
		r.Date = r.Version.In(s.TZ).Format(time.DateOnly)
	default:
		if cd, err := time.Parse(sfDateTime, str(row["CreatedDate"])); err == nil {
			r.Date = cd.In(s.TZ).Format(time.DateOnly)
		}
	}
	r.Text = renderForm(fields, labels, row)
	return r, nil
}

// assessmentsAfter returns completed assessments after the cursor, in
// (Completed_At__c, Id) order.
func (s *Store) assessmentsAfter(ctx context.Context, src source.Spec, after source.Cursor, until time.Time, limit int) ([]source.Record, error) {
	ts := after.Version.UTC().Format(soqlDateTime)
	from := "Completed_At__c >= " + ts
	if after.ID != "" {
		from = fmt.Sprintf("(Completed_At__c > %s OR (Completed_At__c = %s AND Id > %s))", ts, ts, salesforce.Quote(after.ID))
	}
	where := fmt.Sprintf("Status__c = 'Complete' AND %s AND Completed_At__c <= %s", from, until.UTC().Format(soqlDateTime))
	return s.queryAssessments(ctx, src, where, "Completed_At__c, Id", limit)
}

func names(rel any) (first, last string) {
	m, _ := rel.(map[string]any)
	return str(m["FirstName"]), str(m["LastName"])
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func hasField(fields []salesforce.FieldDescribe, name string) bool {
	for _, f := range fields {
		if f.Name == name {
			return true
		}
	}
	return false
}
