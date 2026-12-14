package sfstore

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"octopus/internal/salesforce"
	"octopus/internal/source"
	"octopus/internal/text"
)

// A cut-down SAH assessment describe: generic labels, a phone number, a
// contact's name, the Account-sync flag, a rich text field and a formula.
var sahFields = []salesforce.FieldDescribe{
	{Name: "Id", Label: "Record ID", Type: "id"},
	{Name: "Name", Label: "SAH Assessment Name", Type: "string", Custom: false},
	{Name: "Status__c", Label: "Status", Type: "picklist", Custom: true},
	{Name: "Completed_At__c", Label: "Completed At", Type: "datetime", Custom: true},
	{Name: "Client_Name__c", Label: "Client Name", Type: "reference", Custom: true},
	{Name: "Assessment_Date__c", Label: "Assessment Date", Type: "date", Custom: true},
	{Name: "Lives_Alone__c", Label: "Lives Alone", Type: "picklist", Custom: true},
	{Name: "Lives_Alone_Support_Required__c", Label: "Support Required", Type: "textarea", Custom: true},
	{Name: "Mental_Health_Support_Required__c", Label: "Support Required", Type: "textarea", Custom: true},
	{Name: "Primary_Contact_Name__c", Label: "Primary Contact Name", Type: "string", Custom: true},
	{Name: "Primary_Contact_Phone__c", Label: "Primary Contact Phone", Type: "phone", Custom: true},
	{Name: "Update_Account__c", Label: "Update Account", Type: "boolean", Custom: true},
	{Name: "Key_Medical_Info__c", Label: "Key Medical Info", Type: "textarea", Custom: true, HTMLFormatted: true},
	{Name: "Concerns__c", Label: "Concerns", Type: "multipicklist", Custom: true},
	{Name: "Barthel_Total__c", Label: "Barthel Total", Type: "double", Custom: true, Calculated: true},
	{Name: "Rating__c", Label: "Rating", Type: "double", Custom: true}, // a plain number, left empty
	{Name: "Smoke_Alarm__c", Label: "Smoke Alarm Checked", Type: "boolean", Custom: true},
}

func TestFormFieldsAndLabels(t *testing.T) {
	fields := formFields(assessments[source.SAHAssessments.Object], sahFields)
	var names []string
	for _, f := range fields {
		names = append(names, f.Name)
	}
	want := "Assessment_Date__c,Lives_Alone__c,Lives_Alone_Support_Required__c,Mental_Health_Support_Required__c," +
		"Primary_Contact_Name__c,Key_Medical_Info__c,Concerns__c,Rating__c,Smoke_Alarm__c" // not the formula
	if strings.Join(names, ",") != want {
		t.Errorf("fields %s", strings.Join(names, ","))
	}
	labels := formLabels(fields)
	for api, want := range map[string]string{
		"Lives_Alone_Support_Required__c":   "Lives Alone Support Required", // shared label: from the API name
		"Mental_Health_Support_Required__c": "Mental Health Support Required",
		"Lives_Alone__c":                    "Lives Alone",
		"Key_Medical_Info__c":               "Key Medical Info",
	} {
		if labels[api] != want {
			t.Errorf("label %s = %q, want %q", api, labels[api], want)
		}
	}
	if got := labelFromName("maica_cc__Participant_Goal__c"); got != "Participant Goal" {
		t.Errorf("namespaced label %q", got)
	}
}

func TestRenderForm(t *testing.T) {
	fields := formFields(assessments[source.SAHAssessments.Object], sahFields)
	form := renderForm(fields, formLabels(fields), map[string]any{
		"Assessment_Date__c":                "2026-11-30",
		"Lives_Alone__c":                    "Yes",
		"Lives_Alone_Support_Required__c":   "Daily phone check.\n\n\nNeighbour has a key.",
		"Mental_Health_Support_Required__c": "  ",
		"Primary_Contact_Name__c":           "Susan Whitaker",
		"Key_Medical_Info__c":               "<p>Type 2 diabetes.</p><p>Hip replacement 2024.</p>",
		"Concerns__c":                       "Vision;Hearing",
		"Barthel_Total__c":                  85.0,
		"Smoke_Alarm__c":                    false,
	})
	want := "Assessment Date: 2026-11-30\n\n" +
		"Lives Alone: Yes\n\n" +
		"Lives Alone Support Required: Daily phone check.\nNeighbour has a key.\n\n" + // no blank line inside a field
		"Primary Contact Name: Susan Whitaker\n\n" +
		"Key Medical Info: Type 2 diabetes.\nHip replacement 2024.\n\n" +
		"Concerns: Vision; Hearing"
	if form != want {
		t.Errorf("text:\n%s\n--- want:\n%s", form, want)
	}
	if !text.WithinOneField(form, "Lives Alone Support Required: Daily phone check. Neighbour has a key.") ||
		text.WithinOneField(form, "Lives Alone: Yes Lives Alone Support Required") {
		t.Error("fields aren't separated as evidence checks expect")
	}
}

func TestAssessmentsAfter(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/describe") {
			w.Write([]byte(`{"name":"Assessment__c","fields":[
			  {"name":"Practitioner__c","label":"Practitioner","type":"reference","custom":true},
			  {"name":"GP__c","label":"GP","type":"string","custom":true},
			  {"name":"Assessment_Date__c","label":"Assessment Date","type":"date","custom":true},
			  {"name":"Recent_Falls_Details__c","label":"Recent Falls Details","type":"textarea","custom":true}]}`))
			return
		}
		soql = append(soql, r.URL.Query().Get("q"))
		w.Write([]byte(`{"done":true,"records":[{"Id":"a0A1","Name":"AH-1","Status__c":"Complete",
		  "Completed_At__c":"2026-11-30T05:00:00.000+0000","LastModifiedDate":"2026-11-30T05:10:00.000+0000",
		  "CreatedDate":"2026-11-29T01:00:00.000+0000","Client_Name__c":"001000000000001AAA",
		  "Client_Name__r":{"FirstName":"Edith","LastName":"Carrow"},
		  "CreatedById":"005ADMIN","CreatedBy":{"FirstName":"Ada","LastName":"Admin"},
		  "Practitioner__c":"005PHYSIO","Practitioner__r":{"FirstName":"Dana","LastName":"Lee"},
		  "GP__c":"Dr Anita Patel","Assessment_Date__c":null,"Recent_Falls_Details__c":"Fell twice."}]}`))
	})
	until := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	got, err := s.RecordsAfter(context.Background(), source.AHAssessments,
		source.Cursor{Version: time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC), ID: "a0A0"}, until, 50)
	if err != nil {
		t.Fatal(err)
	}
	q := soql[0]
	for _, want := range []string{"Practitioner__r.FirstName", "GP__c", "Recent_Falls_Details__c", "FROM Assessment__c",
		"WHERE Status__c = 'Complete' AND (Completed_At__c > 2026-11-30T04:00:00Z OR (Completed_At__c = 2026-11-30T04:00:00Z AND Id > 'a0A0')) AND Completed_At__c <= 2026-11-30T06:00:00Z",
		"ORDER BY Completed_At__c, Id LIMIT 50"} {
		if !strings.Contains(q, want) {
			t.Errorf("soql lacks %q:\n%s", want, q)
		}
	}
	if len(got) != 1 {
		t.Fatalf("records %+v", got)
	}
	r := got[0]
	if r.Object != "Assessment__c" || !r.Form || r.Status != "Complete" || r.ClientID != "001000000000001AAA" ||
		r.ClientLastName != "Carrow" || r.AuthorID != "005PHYSIO" || r.AuthorFirstName != "Dana" ||
		!r.Version.Equal(time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC)) ||
		!r.LastModified.Equal(time.Date(2026, 11, 30, 5, 10, 0, 0, time.UTC)) ||
		r.Date != "2026-11-30" || len(r.Others) != 1 || r.Others[0] != "Dr Anita Patel" {
		t.Errorf("record %+v", r)
	}
	if r.Text != "Recent Falls Details: Fell twice." { // GP__c is read for its name, not sent
		t.Errorf("text %q", r.Text)
	}
}

// A client's earlier assessments, other than Drafts, make a record a
// reassessment; the latest one created before it gives the date.
func TestPreviousAssessment(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/describe") {
			w.Write([]byte(`{"name":"HCP_Assessment__c","fields":[
			  {"name":"Assessment_Date__c","label":"Assessment Date","type":"date","custom":true}]}`))
			return
		}
		q := r.URL.Query().Get("q")
		soql = append(soql, q)
		if strings.Contains(q, "Client_Name__c IN") {
			// Joan: an old record with no Status__c (dated), a later one with
			// no date, then the record itself. Edith: only herself.
			w.Write([]byte(`{"done":true,"records":[
			  {"Id":"a0H0","Client_Name__c":"001JOAN","CreatedDate":"2025-03-01T01:00:00.000+0000","Assessment_Date__c":"2025-02-27"},
			  {"Id":"a0H1","Client_Name__c":"001JOAN","CreatedDate":"2026-05-10T23:30:00.000+0000","Assessment_Date__c":null},
			  {"Id":"a0H2","Client_Name__c":"001JOAN","CreatedDate":"2026-11-29T01:00:00.000+0000"},
			  {"Id":"a0H3","Client_Name__c":"001EDITH","CreatedDate":"2026-11-29T02:00:00.000+0000"}]}`))
			return
		}
		rec := func(id, client, created string) string {
			return `{"Id":"` + id + `","Status__c":"Complete","Completed_At__c":"2026-11-30T05:00:00.000+0000",
			  "LastModifiedDate":"2026-11-30T05:00:00.000+0000","CreatedDate":"` + created + `","Client_Name__c":"` + client + `",
			  "Assessment_Date__c":"2026-11-29"}`
		}
		w.Write([]byte(`{"done":true,"records":[` + rec("a0H2", "001JOAN", "2026-11-29T01:00:00.000+0000") + `,` +
			rec("a0H3", "001EDITH", "2026-11-29T02:00:00.000+0000") + `]}`))
	})
	got, err := s.RecordsAfter(context.Background(), source.SAHAssessments, source.Cursor{}, time.Now(), 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(soql) != 2 || !strings.Contains(soql[1], "FROM HCP_Assessment__c WHERE Client_Name__c IN ('001JOAN', '001EDITH') "+
		"AND (Status__c = null OR Status__c != 'Draft')") {
		t.Errorf("soql %q", soql)
	}
	// a0H1 has no Assessment_Date__c: its CreatedDate, in Sydney, is 11 May.
	if len(got) != 2 || got[0].Previous != "2026-05-11" || got[1].Previous != "" {
		t.Errorf("previous %q %q", got[0].Previous, got[1].Previous)
	}
}
