package sfstore

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"octopus/internal/pipeline"
	"octopus/internal/registry"
	"octopus/internal/registry/registrytest"
	"octopus/internal/salesforce"
	"octopus/internal/source"
)

type staticTokens struct{}

func (staticTokens) AccessToken() string                     { return "t" }
func (staticTokens) Refresh(context.Context) (string, error) { return "t", nil }

func newStore(t *testing.T, h http.HandlerFunc) *Store {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tz, _ := time.LoadLocation("Australia/Sydney")
	return &Store{Client: &salesforce.Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: staticTokens{}}, TZ: tz}
}

func TestRecordsAfterNotes(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		soql = append(soql, r.URL.Query().Get("q"))
		w.Write([]byte(`{"done":true,"records":[
		  {"Id":"a01000000000001AAA","Name":"PN-1","maica_cc__Notes__c":"<p>She <i>fell</i>.</p>","CreatedById":"005000000000001AAA",
		   "CreatedDate":"2026-11-25T14:30:00.000+0000","LastModifiedDate":"2026-11-26T01:02:03.000+0000",
		   "Appointment_Date__c":null,"maica_cc__Contact__r":{"AccountId":"001000000000001AAA","FirstName":"Mary","LastName":"Smith"},
		   "CreatedBy":{"FirstName":"Will","LastName":"Rose"}},
		  {"Id":"a01000000000002AAA","Name":"PN-2","maica_cc__Notes__c":null,"CreatedById":"005000000000001AAA",
		   "CreatedDate":"2026-11-25T14:30:00.000+0000","LastModifiedDate":"2026-11-26T01:02:04.000+0000",
		   "Appointment_Date__c":"2026-11-20","maica_cc__Contact__r":null}]}`))
	})
	until := time.Date(2026, 11, 26, 2, 0, 0, 0, time.UTC)

	got, err := s.RecordsAfter(context.Background(), source.Notes, source.Cursor{Version: time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)}, until, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(soql[0], "WHERE LastModifiedDate >= 2026-11-26T01:00:00Z AND LastModifiedDate <= 2026-11-26T02:00:00Z ORDER BY LastModifiedDate, Id LIMIT 50") {
		t.Errorf("fresh-start soql: %s", soql[0])
	}
	n := got[0]
	// Created 14:30 UTC on the 25th is the 26th in Sydney.
	if n.Text != "She fell." || n.ClientID != "001000000000001AAA" || n.Date != "2026-11-26" ||
		!n.LastModified.Equal(time.Date(2026, 11, 26, 1, 2, 3, 0, time.UTC)) {
		t.Errorf("note %+v", n)
	}
	if n.ClientFirstName != "Mary" || n.ClientLastName != "Smith" || n.AuthorFirstName != "Will" || n.AuthorLastName != "Rose" {
		t.Errorf("names %+v", n)
	}
	if got[1].ClientID != "" || got[1].Text != "" || got[1].Date != "2026-11-20" {
		t.Errorf("note 2 %+v", got[1])
	}

	_, _ = s.RecordsAfter(context.Background(), source.Notes, source.Cursor{Version: n.Version, ID: "a01'x"}, until, 50)
	if !strings.Contains(soql[1], `(LastModifiedDate > 2026-11-26T01:02:03Z OR (LastModifiedDate = 2026-11-26T01:02:03Z AND Id > 'a01\'x'))`) {
		t.Errorf("cursor soql: %s", soql[1])
	}
}

func TestRegistry(t *testing.T) {
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/services/data/v64.0/query":
			if r.URL.Query().Get("q") != registry.Query {
				t.Errorf("q = %s", r.URL.Query().Get("q"))
			}
			json.NewEncoder(w).Encode(map[string]any{"done": true, "records": []registry.Row{registrytest.RiskRow(registry.ModeShadow)}})
		case "/services/data/v64.0/sobjects/Risk__c/describe":
			json.NewEncoder(w).Encode(registrytest.RiskDescribe())
		default:
			t.Errorf("path %s", r.URL.Path)
		}
	})
	reg, problems, err := s.Registry(context.Background())
	if err != nil || len(problems) > 0 || reg["CREATE_RISK"] == nil {
		t.Fatalf("reg %v problems %v err %v", reg, problems, err)
	}
}

func TestUpsertAndSupersede(t *testing.T) {
	var bodies []map[string]any
	var paths []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		if strings.HasSuffix(r.URL.Path, "/Idempotency_Key__c") {
			w.Write([]byte(`[{"id":"a0X1","success":true,"created":true,"errors":[]}]`))
			return
		}
		w.Write([]byte(`[{"success":false,"errors":[{"statusCode":"ENTITY_IS_LOCKED","message":"Mum fell"}]},
		                 {"success":false,"errors":[{"statusCode":"UNABLE_TO_LOCK_ROW","message":"x"}]}]`))
	})
	sg := pipeline.Suggestion{Key: "k1", Status: "Shadow", ActionType: "CREATE_RISK", ClientID: "001", SourceObject: source.Notes.Object,
		SourceID: "a01", SourceVersion: time.Date(2026, 11, 26, 1, 2, 3, 0, time.UTC), Payload: map[string]any{"category": "Falls"},
		Evidence: "She fell.", Rationale: "r", Confidence: 0.5, RunID: "run", Model: "rules", PromptVersion: "rules-3"}
	if err := s.Upsert(context.Background(), []pipeline.Suggestion{sg}); err != nil {
		t.Fatal(err)
	}
	if paths[0] != "PATCH /services/data/v64.0/composite/sobjects/Suggestion__c/Idempotency_Key__c" {
		t.Errorf("path %s", paths[0])
	}
	rec := bodies[0]["records"].([]any)[0].(map[string]any)
	if rec["Idempotency_Key__c"] != "k1" || rec["Status__c"] != "Shadow" || rec["Source_Version__c"] != "2026-11-26T01:02:03.000Z" ||
		rec["Proposed_Payload__c"] != `{"category":"Falls"}` || rec["Target_Record_Id__c"] != nil ||
		rec["attributes"].(map[string]any)["type"] != "Suggestion__c" || bodies[0]["allOrNone"] != true {
		t.Errorf("record %v", rec)
	}

	err := s.Supersede(context.Background(), []string{"a0X1", "a0X2"})
	we, ok := err.(*pipeline.WriteError)
	if !ok || we.Failed != 2 || we.Transient || strings.Contains(err.Error(), "Mum") {
		t.Fatalf("err = %v", err)
	}
	if rec := bodies[1]["records"].([]any)[1].(map[string]any); rec["id"] != "a0X2" || rec["Status__c"] != "Superseded" {
		t.Errorf("supersede record %v", rec)
	}
}

func TestWriteErrorRolledBack(t *testing.T) {
	fail := func(code string) salesforce.SaveResult {
		return salesforce.SaveResult{Errors: []salesforce.SaveError{{StatusCode: code}}}
	}
	// A locked row rolls back the rest: still worth retrying.
	err := writeError([]salesforce.SaveResult{fail("UNABLE_TO_LOCK_ROW"), fail(rolledBack)})
	if we, ok := err.(*pipeline.WriteError); !ok || !we.Transient || we.Failed != 2 {
		t.Errorf("lock: %v", err)
	}
	// A real rejection rolls back the rest: not transient.
	err = writeError([]salesforce.SaveResult{fail(rolledBack), fail("STRING_TOO_LONG")})
	if we, ok := err.(*pipeline.WriteError); !ok || we.Transient {
		t.Errorf("too long: %v", err)
	}
	if writeError([]salesforce.SaveResult{{Success: true}}) != nil {
		t.Error("success should be nil")
	}
}

func TestSuggestions(t *testing.T) {
	var q string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query().Get("q")
		w.Write([]byte(`{"done":true,"records":[
		  {"Id":"a0X1","Idempotency_Key__c":"k1","Action_Type__c":"CREATE_RISK","Target_Record_Id__c":null,"Status__c":"Shadow",
		   "Source_Version__c":"2026-11-26T01:02:03.000+0000","Evidence_Quote__c":"She fell.","Proposed_Payload__c":"{\"category\":\"Falls\"}"},
		  {"Id":"a0X2","Idempotency_Key__c":null,"Action_Type__c":"CREATE_RISK","Target_Record_Id__c":null,"Status__c":"Pending",
		   "Source_Version__c":null,"Evidence_Quote__c":null,"Proposed_Payload__c":null}]}`))
	})
	got, err := s.Suggestions(context.Background(), "a01000000000001AAA")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "WHERE Source_Record_Id__c = 'a01000000000001AAA'") || !strings.Contains(q, "Evidence_Quote__c") {
		t.Errorf("soql %s", q)
	}
	// The record with no version wasn't written by Octopus, so it's left out.
	if len(got) != 1 || got[0].Evidence != "She fell." || got[0].Payload != `{"category":"Falls"}` ||
		!got[0].SourceVersion.Equal(time.Date(2026, 11, 26, 1, 2, 3, 0, time.UTC)) {
		t.Errorf("got %+v", got)
	}
}

func TestStaffByUser(t *testing.T) {
	var q string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query().Get("q")
		w.Write([]byte(`{"done":true,"records":[
		  {"Id":"a0S1","User__c":"005A"},
		  {"Id":"a0S2","User__c":"005B"},{"Id":"a0S3","User__c":"005B"},{"Id":"a0S4","User__c":"005B"}]}`))
	})
	got, err := s.StaffByUser(context.Background(), []string{"005A", "005B", "005C"})
	if err != nil {
		t.Fatal(err)
	}
	if q != "SELECT Id, User__c FROM Staff__c WHERE Inactive__c = false AND User__c IN ('005A', '005B', '005C')" {
		t.Errorf("soql %s", q)
	}
	if len(got) != 1 || got["005A"] != "a0S1" {
		t.Errorf("staff %v: users with several Staff records are left out", got)
	}
}

func TestClientContext(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		soql = append(soql, q)
		if strings.Contains(q, "FROM Risk__c") {
			w.Write([]byte(`{"done":true,"records":[{"Id":"a0R1","Category__c":"Falls;Mobility","Risk_Status__c":"Current",
			  "Risk_Details__c":"Unsteady standing up.","Risk_Control_Measures__c":"Walker indoors.\nRaised cushion.",
			  "Who_Is_At_Risk__c":" ","Review_Date__c":"2027-01-31"}]}`))
			return
		}
		if strings.Contains(q, "FROM Incidents_Complaints__c") {
			w.Write([]byte(`{"done":true,"records":[{"Id":"a0I1","Event_Type__c":"Incident","Incident_Type__c":"Near Miss",
			  "Date_of_Event__c":"2026-11-02","Event_Status__c":"Event Reported","Summary_of_Event__c":"Nearly fell on the stairs"},
			  {"Id":"a0I2","Event_Type__c":"Complaint","Incident_Type__c":"Complaint","Date_of_Event__c":"2026-07-06",
			  "Event_Status__c":"Investigation Completed","Summary_of_Event__c":"Unhappy about CM communication"}]}`))
			return
		}
		if strings.Contains(q, "FROM Account") {
			w.Write([]byte(`{"done":true,"records":[{"Id":"001000000000001AAA","Medications__c":"Panadol\nCoversyl",
			  "Allergies__c":" ","Mobility_Details__c":"Four-wheeled walker"}]}`))
			return
		}
		if strings.Contains(q, "FROM Clinicial_Indicator__c") {
			w.Write([]byte(`{"done":true,"records":[{"Id":"a0E1","Category__c":"Fall","Date_Reported__c":"2026-11-20",
			  "Detail__c":"Found on the lounge floor."},{"Id":"a0E2","Category__c":"Hospital Admission","Date_Reported__c":null}]}`))
			return
		}
		w.Write([]byte(`{"done":true,"records":[{"Id":"a0G1","Goal__c":"Mary to walk\nto the shops.","Status__c":null},
		  {"Id":"a0G2","Goal__c":"` + strings.Repeat("x", 500) + `","Status__c":"Refocused"}]}`))
	})
	got, err := s.ClientContext(context.Background(), "001000000000001AAA")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(soql[0], "WHERE Client_Name__c = '001000000000001AAA' AND Risk_Status__c = 'Current'") ||
		!strings.Contains(soql[1], "FROM Goals__c WHERE Client_Name__c = '001000000000001AAA' AND Status__c != 'Achieved'") {
		t.Errorf("soql %q", soql)
	}
	if !strings.Contains(soql[0], "Risk_Details__c") || strings.Contains(soql[0], "LIMIT") {
		t.Errorf("risk soql %q", soql[0])
	}
	want := []pipeline.ContextRecord{
		{ID: "a0R1", Object: "Risk__c", Summary: "Risk: Falls, Mobility (status: Current)\ncategory: Falls;Mobility\n" +
			"details: Unsteady standing up.\ncontrolMeasures: Walker indoors.\nRaised cushion.\nreviewDate: 2027-01-31"},
		{ID: "a0G1", Object: "Goals__c", Summary: "Goal (status: (none))\ngoal: Mary to walk\nto the shops."},
	}
	// Content isn't clipped: blank fields are left out, the rest is whole.
	if len(got) != 8 || got[0] != want[0] || got[1] != want[1] || len([]rune(got[2].Summary)) < 500 {
		t.Errorf("got %+v", got)
	}
	// Clinical events from the past year, after the risks and goals.
	since := time.Now().In(s.TZ).AddDate(-1, 0, 0).Format(time.DateOnly)
	if !strings.Contains(soql[2], "FROM Clinicial_Indicator__c WHERE Client_Name__c = '001000000000001AAA' AND (Date_Reported__c >= "+since) {
		t.Errorf("event soql %q", soql[2])
	}
	events := []pipeline.ContextRecord{
		{ID: "a0E1", Object: "Clinicial_Indicator__c", Summary: "Clinical event: Fall (date: 2026-11-20)\ndetail: Found on the lounge floor."},
		{ID: "a0E2", Object: "Clinicial_Indicator__c", Summary: "Clinical event: Hospital Admission (date: (none))"},
	}
	if len(got) == 8 && (got[3] != events[0] || got[4] != events[1]) {
		t.Errorf("events %+v", got[3:])
	}
	if !strings.Contains(soql[3], "FROM Incidents_Complaints__c WHERE Client_Name__c = '001000000000001AAA' AND (Date_of_Event__c >= "+since) {
		t.Errorf("incident soql %q", soql[3])
	}
	inc := pipeline.ContextRecord{ID: "a0I1", Object: "Incidents_Complaints__c",
		Summary: "Incident: Near Miss (date: 2026-11-02; status: Event Reported)\nsummary: Nearly fell on the stairs"}
	complaint := pipeline.ContextRecord{ID: "a0I2", Object: "Incidents_Complaints__c",
		Summary: "Complaint (date: 2026-07-06; status: Investigation Completed)\nsummary: Unhappy about CM communication"}
	if len(got) == 8 && (got[5] != inc || got[6] != complaint) {
		t.Errorf("incidents %+v", got[5:])
	}
	// The profile comes last, by the client's own Id.
	if !strings.Contains(soql[4], "FROM Account WHERE Id = '001000000000001AAA'") {
		t.Errorf("profile soql %q", soql[4])
	}
	profile := pipeline.ContextRecord{ID: "001000000000001AAA", Object: "Account",
		Summary: "Client profile\nmedications: Panadol\nCoversyl\nmobilityDetails: Four-wheeled walker"}
	if len(got) == 8 && got[7] != profile {
		t.Errorf("profile %+v", got[7])
	}
}

func TestFindClients(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		soql = append(soql, q)
		switch {
		case strings.Contains(q, "Name = 'Edith'"):
			w.Write([]byte(`{"done":true,"records":[]}`))
		case strings.Contains(q, "Name LIKE"):
			w.Write([]byte(`{"done":true,"records":[{"Id":"001000000000001AAA","Name":"Edith Carrow"}]}`))
		default:
			w.Write([]byte(`{"done":true,"records":[{"Id":"001000000000002AAA","Name":"O'Brien"}]}`))
		}
	})
	ctx := context.Background()

	// By Id: one query, by Id.
	got, err := s.FindClients(ctx, " 001000000000002AAA ")
	if err != nil || len(got) != 1 || len(soql) != 1 || !strings.Contains(soql[0], "IsPersonAccount = true AND Id = '001000000000002AAA'") {
		t.Fatalf("by id: %v %v %q", got, err, soql)
	}

	// By name: exact first, then anywhere in the name.
	soql = nil
	got, err = s.FindClients(ctx, "Edith")
	if err != nil || len(got) != 1 || got[0].Name != "Edith Carrow" || len(soql) != 2 || !strings.Contains(soql[1], "Name LIKE '%Edith%'") {
		t.Fatalf("by name: %v %v %q", got, err, soql)
	}

	// Quotes and wildcards are escaped; an exact match stops there.
	soql = nil
	if _, err := s.FindClients(ctx, "O'Brien"); err != nil || len(soql) != 1 || !strings.Contains(soql[0], `Name = 'O\'Brien'`) {
		t.Fatalf("quoting: %v %q", err, soql)
	}
	soql = nil
	if _, err := s.FindClients(ctx, "  "); err != nil || len(soql) != 0 {
		t.Fatalf("blank: %v %q", err, soql)
	}
}

func TestClientNotes(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		soql = append(soql, r.URL.Query().Get("q"))
		w.Write([]byte(`{"done":true,"records":[{"Id":"a3n1","Name":"CN-1","maica_cc__Notes__c":"<p>She fell.</p>",
			"CreatedDate":"2026-11-30T05:00:00.000+0000","LastModifiedDate":"2026-11-30T05:00:00.000+0000",
			"maica_cc__Contact__r":{"AccountId":"001000000000001AAA","FirstName":"Edith","LastName":"Carrow"}}]}`))
	})
	got, err := s.ClientRecords(context.Background(), source.Notes, "001000000000001AAA", "a3n1", 5)
	if err != nil || len(got) != 1 || got[0].Text != "She fell." || got[0].ClientLastName != "Carrow" {
		t.Fatalf("notes %+v %v", got, err)
	}
	if !strings.Contains(soql[0], "WHERE maica_cc__Contact__r.AccountId = '001000000000001AAA' AND Id = 'a3n1' "+
		"ORDER BY CreatedDate DESC, Id DESC LIMIT 5") {
		t.Errorf("soql %q", soql[0])
	}
}
