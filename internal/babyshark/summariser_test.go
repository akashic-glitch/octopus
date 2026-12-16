package babyshark

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"octopus/internal/babyshark/dialpad"
	"octopus/internal/llm"
	"octopus/internal/llm/llmtest"
	"octopus/internal/salesforce"
)

// A synthetic call: the client, a staff member and the client's daughter.
var testCall = Input{
	Call:   Call{LogID: "a1", Seconds: 240},
	People: CallPeople{Client: Name{First: "Edith", Last: "Carrow"}},
	Transcript: dialpad.Transcript{Lines: []dialpad.Line{
		{Speaker: "Jo Bloggs", Staff: true, Text: "Hello, it's Jo from the office. Is that Edith?"},
		{Speaker: "Edith Carrow", Text: "Yes. Jo, I had a fall on Tuesday, my daughter Susan Pike found me."},
		{Speaker: "Susan Pike", Text: "Mum's hip is bruised. Call me on 0412 345 678."},
		{Speaker: "Jo Bloggs", Staff: true, Text: "Thanks Susan, I'll let the nurse know."},
	}},
}

func TestModelSummariserPseudonymisesTheTranscript(t *testing.T) {
	fake := &llmtest.Fake{Respond: llmtest.Returns(map[string]any{
		"relevant": false, "classification": "Other", "summary": "x", "excerpts": []string{},
	})}
	if _, err := (&ModelSummariser{Client: fake}).Summarise(context.Background(), testCall); err != nil {
		t.Fatal(err)
	}
	user := fake.Requests[0].User
	for _, name := range []string{"Edith", "Carrow", "Jo", "Bloggs", "Susan", "Pike", "0412"} {
		if strings.Contains(user, name) {
			t.Errorf("%q reached the model", name)
		}
	}
	for _, want := range []string{"[STAFF_1]: Hello, it's [STAFF_1] from the office. Is that [CLIENT]?",
		"[CLIENT]: Yes. [STAFF_1], I had a fall", "[CONTACT_1]: Mum's hip", "Call me on [ID_1]", "A 4-minute call."} {
		if !strings.Contains(user, want) {
			t.Errorf("user message lacks %q:\n%s", want, user)
		}
	}
}

func TestModelSummariserRestoresNamesAndExcerpts(t *testing.T) {
	fake := &llmtest.Fake{Respond: llmtest.Returns(map[string]any{
		"relevant":       true,
		"classification": "Clinical",
		"summary":        "[CLIENT] told [STAFF_1] she fell on Tuesday; [CONTACT_1] says her hip is bruised.",
		"excerpts": []string{
			"[CLIENT]: Yes. [STAFF_1], I had a fall on Tuesday, my daughter [CONTACT_1] found me.\n[CONTACT_1]: Mum's hip is bruised.",
			"[CONTACT_1]: Mum's hip was bruised.", // paraphrased: dropped
		},
	})}
	s, err := (&ModelSummariser{Client: fake}).Summarise(context.Background(), testCall)
	if err != nil {
		t.Fatal(err)
	}
	// A token comes back as the first form of the name it replaced ("Is that Edith?").
	if s.Text != "Edith told Jo Bloggs she fell on Tuesday; Susan Pike says her hip is bruised." {
		t.Errorf("summary %q", s.Text)
	}
	want := "Edith Carrow: Yes. Jo, I had a fall on Tuesday, my daughter Susan Pike found me.\nSusan Pike: Mum's hip is bruised."
	if len(s.Excerpts) != 1 || s.Excerpts[0] != want {
		t.Errorf("excerpts %q", s.Excerpts)
	}
	if err := s.Validate(); err != nil {
		t.Error(err)
	}
	if err := s.CheckExcerpts(testCall.Transcript); err != nil {
		t.Error(err)
	}
}

func TestModelSummariserRejects(t *testing.T) {
	for name, out := range map[string]any{
		"relevant, no exact excerpt": map[string]any{"relevant": true, "classification": "Clinical", "summary": "x",
			"excerpts": []string{"[CLIENT]: I fell over."}},
		"made-up token": map[string]any{"relevant": false, "classification": "Other", "summary": "[PERSON_1] rang.",
			"excerpts": []string{}},
	} {
		fake := &llmtest.Fake{Respond: llmtest.Returns(out)}
		if _, err := (&ModelSummariser{Client: fake}).Summarise(context.Background(), testCall); !errors.Is(err, ErrBadSummary) {
			t.Errorf("%s: %v", name, err)
		}
	}
	fake := &llmtest.Fake{Respond: func(llm.Request) (llm.Response, error) { return llm.Response{Output: []byte("not json")}, nil }}
	if _, err := (&ModelSummariser{Client: fake}).Summarise(context.Background(), testCall); !errors.Is(err, llm.ErrBadOutput) {
		t.Errorf("bad JSON: %v", err)
	}
}

func TestModelSummariserIgnoresExcerptsOfIrrelevantCall(t *testing.T) {
	fake := &llmtest.Fake{Respond: llmtest.Returns(map[string]any{
		"relevant": false, "classification": "Scheduling", "summary": "[CLIENT] moved her visit.",
		"excerpts": []string{"[CONTACT_1]: Mum's hip is bruised."},
	})}
	s, err := (&ModelSummariser{Client: fake}).Summarise(context.Background(), testCall)
	if err != nil || len(s.Excerpts) != 0 || s.Validate() != nil {
		t.Errorf("%+v %v", s, err)
	}
}

func TestCallPeople(t *testing.T) {
	in := testCall
	in.People.Owner = Name{First: "Jo", Last: "Bloggs"} // also a speaker: listed once
	in.People.Related = []Related{
		{Name: Name{First: "Anita", Last: "Patel"}, Note: "the client's GP"},
		{Name: Name{First: "Susan", Last: "Pike"}, Note: "the client's child"}, // also a speaker
	}
	in.Transcript.Lines = append(in.Transcript.Lines, dialpad.Line{Speaker: "+61 412 345 678", Text: "Hello?"},
		dialpad.Line{Speaker: "Kim Lee", Staff: true, Text: "Hi."})
	var got []string
	for _, p := range callPeople(in) {
		got = append(got, string(p.Role)+":"+p.Names[0]+":"+p.Note)
	}
	// The client speaking isn't added again; a number isn't a name.
	want := "CLIENT:Edith Carrow: STAFF:Jo Bloggs: CONTACT:Anita Patel:the client's GP CONTACT:Susan Pike:the client's child STAFF:Kim Lee:"
	if strings.Join(got, " ") != want {
		t.Errorf("people\n got %v\nwant %s", got, want)
	}
}

func TestWhoIsWhoAndAddresses(t *testing.T) {
	in := testCall
	in.People.Related = []Related{
		{Name: Name{First: "Anita", Last: "Patel"}, Note: "the client's GP"},
		{Name: Name{First: "Susan", Last: "Pike"}, Note: "the client's child"},
		{Name: Name{First: "Rob", Last: "Ng"}, Note: "the client's primary contact"}, // not mentioned: not listed
	}
	in.Transcript.Lines = append(in.Transcript.Lines,
		dialpad.Line{Speaker: "Susan Pike", Text: "Dr Patel at 210 Great Western Hwy saw her. Anita said rest."})
	fake := &llmtest.Fake{Respond: llmtest.Returns(map[string]any{
		"relevant": false, "classification": "Other", "summary": "x", "excerpts": []string{},
	})}
	if _, err := (&ModelSummariser{Client: fake}).Summarise(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	user := fake.Requests[0].User
	for _, want := range []string{"Who some of the people are:\n- [CONTACT_1]: the client's GP\n- [CONTACT_2]: the client's child\n\nTranscript:",
		"[CONTACT_2]: Dr [CONTACT_1] at [ADDRESS_1] saw her. [CONTACT_1] said rest."} {
		if !strings.Contains(user, want) {
			t.Errorf("user message lacks %q:\n%s", want, user)
		}
	}
	for _, leak := range []string{"Patel", "Anita", "Great Western", "Rob", "primary contact"} {
		if strings.Contains(user, leak) {
			t.Errorf("%q in the user message", leak)
		}
	}
	if fake.Requests[0].System == "" || !strings.Contains(fake.Requests[0].System, "[ADDRESS_1]") {
		t.Error("system prompt doesn't explain [ADDRESS_n]")
	}
}

func TestSalesforcePeople(t *testing.T) {
	var soql []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		soql = append(soql, q)
		switch {
		case strings.Contains(q, "FROM User"):
			w.Write([]byte(`{"done":true,"records":[{"FirstName":"Jo","LastName":"Bloggs"}]}`))
		case strings.Contains(q, "AccountId FROM Contact"):
			t.Errorf("Baby Shark can't read Contact.AccountId: %s", q)
		case strings.Contains(q, "FROM Contact WHERE Id = '003000000000002AAA'"):
			w.Write([]byte(`{"done":true,"records":[{"FirstName":"Acme","LastName":"Pharmacy"}]}`))
		case strings.Contains(q, "FROM Account WHERE PersonContactId = '003000000000002AAA'"):
			w.Write([]byte(`{"done":true,"records":[]}`))
		case strings.Contains(q, "FROM AccountContactRelation"):
			w.Write([]byte(`{"done":true,"records":[
			  {"Contact":{"FirstName":"Susan","LastName":"Pike"},"Relationship_to_Client__c":"Child;Other Family"},
			  {"Contact":{"FirstName":"Edith","LastName":"Carrow"},"Relationship_to_Client__c":"Self"},
			  {"Contact":{"FirstName":"Bo","LastName":"Ng"},"Relationship_to_Client__c":null}]}`))
		case strings.Contains(q, "FROM Account"):
			if !strings.Contains(q, "WHERE PersonContactId = '003000000000001AAA'") {
				t.Errorf("account query %s", q)
			}
			w.Write([]byte(`{"done":true,"records":[{"Id":"001000000000001AAA","Name":"Edith Carrow","FirstName":"Edith","LastName":"Carrow","IsPersonAccount":true,
			  "GP__r":{"FirstName":"Anita","LastName":"Patel"},"Primary_Contact__r":null,"Alt_Contact__r":{"FirstName":null,"LastName":null},
			  "Preferred_Contact__r":null,"Referral_Contact__r":{"FirstName":"Rob","LastName":"Lee"}}]}`))
		default:
			t.Errorf("unexpected query %s", q)
		}
	}))
	defer srv.Close()
	s := &SalesforcePeople{Client: &salesforce.Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: staticTokens{}}}

	// Through the client's person contact.
	p, err := s.CallPeople(context.Background(), Call{ParentID: "003000000000001AAA", OwnerID: "005000000000001AAA"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Client != (Name{First: "Edith", Last: "Carrow"}) || p.Owner != (Name{First: "Jo", Last: "Bloggs"}) {
		t.Errorf("client %+v owner %+v", p.Client, p.Owner)
	}
	var related []string
	for _, r := range p.Related {
		related = append(related, r.Name.First+":"+r.Note)
	}
	want := "Anita:the client's GP|Rob:the person who referred the client|Susan:the client's child and other family|Edith:|Bo:"
	if strings.Join(related, "|") != want {
		t.Errorf("related\n got %s\nwant %s", strings.Join(related, "|"), want)
	}
	if q := strings.Join(soql, "\n"); strings.Contains(q, "IsActive") || strings.Contains(q, "IsDirect") {
		t.Errorf("relations query uses fields Baby Shark can't read: %q", soql)
	}

	// A Contact that isn't a client's: its own name only. A queue owner and a bad Id: nothing.
	soql = nil
	p, err = s.CallPeople(context.Background(), Call{ParentID: "003000000000002AAA", OwnerID: "00G000000000001AAA"})
	if err != nil || p.Client != (Name{First: "Acme", Last: "Pharmacy"}) || !p.Owner.IsZero() || len(p.Related) != 0 || len(soql) != 2 {
		t.Errorf("non-client contact: %+v %v %q", p, err, soql)
	}
	if p, err := s.CallPeople(context.Background(), Call{ParentID: "001' OR Id != '"}); err != nil || !p.Client.IsZero() {
		t.Errorf("bad id: %+v %v", p, err)
	}
}
