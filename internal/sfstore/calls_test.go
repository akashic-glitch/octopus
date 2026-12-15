package sfstore

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"octopus/internal/source"
)

func TestRecordsAfterCalls(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		soql = append(soql, q)
		switch {
		case strings.Contains(q, "FROM Dialpad__Call_Log__c"):
			w.Write([]byte(`{"done":true,"records":[
			  {"Id":"a1w000000000001AAA","Name":"CL-1","Call_Excerpts__c":"Mary Smith: I fell on Tuesday.\nSusan Pike: Mum's hip is bruised.\n\nWill Rose: I'll tell the nurse.",
			   "Call_Summarised_At__c":"2026-12-15T06:17:41.000+0000","LastModifiedDate":"2026-12-15T06:17:42.000+0000",
			   "CreatedDate":"2026-12-14T23:00:00.000+0000","Dialpad__ParentObjectId__c":"001000000000001",
			   "Dialpad__Time_of_Call__c":"2026-12-14T13:30:00.000+0000","OwnerId":"005000000000001AAA",
			   "Owner":{"FirstName":"Will","LastName":"Rose"}},
			  {"Id":"a1w000000000002AAA","Name":"CL-2","Call_Excerpts__c":"Jo: Hello.","Call_Summarised_At__c":"2026-12-15T06:17:41.000+0000",
			   "LastModifiedDate":"2026-12-15T06:17:41.000+0000","CreatedDate":"2026-12-14T23:00:00.000+0000",
			   "Dialpad__ParentObjectId__c":"003000000000009AAA","Dialpad__Time_of_Call__c":null,"OwnerId":"00G000000000001AAA","Owner":{"FirstName":null,"LastName":"Queue"}},
			  {"Id":"a1w000000000003AAA","Name":"CL-3","Call_Excerpts__c":"Jo: Hi.","Call_Summarised_At__c":"2026-12-15T06:17:41.000+0000",
			   "LastModifiedDate":"2026-12-15T06:17:41.000+0000","CreatedDate":"2026-12-14T23:00:00.000+0000",
			   "Dialpad__ParentObjectId__c":"001000000000005AAA","Dialpad__Time_of_Call__c":null,"OwnerId":"005000000000001AAA","Owner":null}]}`))
		case strings.Contains(q, "FROM Contact"):
			w.Write([]byte(`{"done":true,"records":[{"Id":"003000000000009AAA","AccountId":"001000000000002AAA"}]}`))
		case strings.Contains(q, "FROM Account"):
			w.Write([]byte(`{"done":true,"records":[
			  {"Id":"001000000000001AAA","FirstName":"Mary","LastName":"Smith","IsPersonAccount":true},
			  {"Id":"001000000000002AAA","FirstName":"Edith","LastName":"Carrow","IsPersonAccount":true},
			  {"Id":"001000000000005AAA","FirstName":null,"LastName":null,"IsPersonAccount":false}]}`))
		default:
			t.Errorf("unexpected query %s", q)
		}
	})
	until := time.Date(2026, 12, 15, 7, 0, 0, 0, time.UTC)
	after := source.Cursor{Version: time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC), ID: "a1w000000000000AAA"}
	got, err := s.RecordsAfter(context.Background(), source.CallLogs, after, until, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Call_Relevant__c = true AND Call_Summarised_At__c != null",
		"(Call_Summarised_At__c > 2026-12-15T06:00:00Z OR (Call_Summarised_At__c = 2026-12-15T06:00:00Z AND Id > 'a1w000000000000AAA'))",
		"Call_Summarised_At__c <= 2026-12-15T07:00:00Z ORDER BY Call_Summarised_At__c, Id LIMIT 50"} {
		if !strings.Contains(soql[0], want) {
			t.Errorf("soql lacks %q:\n%s", want, soql[0])
		}
	}
	if len(got) != 3 {
		t.Fatalf("got %d records", len(got))
	}

	c := got[0]
	// A 15-character parent Id matches the Account; 13:30 UTC on the 14th is the 15th in Sydney.
	if c.Spec != source.CallLogs || c.ClientID != "001000000000001AAA" || c.ClientFirstName != "Mary" ||
		c.AuthorID != "005000000000001AAA" || c.AuthorFirstName != "Will" || c.Date != "2026-12-15" ||
		!c.Version.Equal(time.Date(2026, 12, 15, 6, 17, 41, 0, time.UTC)) ||
		!c.LastModified.Equal(time.Date(2026, 12, 15, 6, 17, 42, 0, time.UTC)) {
		t.Errorf("call %+v", c)
	}
	if !strings.HasPrefix(c.Text, "Mary Smith: I fell") || !slices.Equal(c.Others, []string{"Mary Smith", "Susan Pike", "Will Rose"}) {
		t.Errorf("text %q, others %q", c.Text, c.Others)
	}
	// A Contact parent counts through its Account; a queue owner isn't an author.
	if got[1].ClientID != "001000000000002AAA" || got[1].AuthorID != "" || got[1].Date != "2026-12-15" {
		t.Errorf("contact-parent call %+v", got[1])
	}
	// A business Account isn't a client.
	if got[2].ClientID != "" {
		t.Errorf("business account call has client %q", got[2].ClientID)
	}
}

func TestCallSpeakers(t *testing.T) {
	got := CallSpeakers("Mary Smith: Hi.\n+61 412 345 678: Hello?\nMary Smith: Again.\nno label here\n: empty\n" +
		"A very long label that is surely not a person's name at all: x\n\nSusan Pike: Bye: for now.")
	if want := []string{"Mary Smith", "Susan Pike"}; !slices.Equal(got, want) {
		t.Errorf("speakers %q, want %q", got, want)
	}
}

func TestClientCalls(t *testing.T) {
	var soql []string
	s := newStore(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		soql = append(soql, q)
		if strings.Contains(q, "PersonContactId") {
			w.Write([]byte(`{"done":true,"records":[{"Id":"001000000000001AAA","PersonContactId":"003000000000001AAA"}]}`))
			return
		}
		w.Write([]byte(`{"done":true,"records":[]}`))
	})
	if _, err := s.ClientRecords(context.Background(), source.CallLogs, "001000000000001AAA", "", 5); err != nil {
		t.Fatal(err)
	}
	want := "Dialpad__ParentObjectId__c IN ('001000000000001AAA', '001000000000001', '003000000000001AAA', '003000000000001')"
	if len(soql) != 2 || !strings.Contains(soql[1], want) || !strings.Contains(soql[1], "Call_Relevant__c = true") {
		t.Errorf("soql %q", soql)
	}
}
