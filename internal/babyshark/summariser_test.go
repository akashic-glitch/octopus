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
	Client: ClientName{First: "Edith", Last: "Carrow"},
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
	in.Transcript.Lines = append(in.Transcript.Lines, dialpad.Line{Speaker: "+61 412 345 678", Text: "Hello?"})
	got := callPeople(in)
	var roles []string
	for _, p := range got {
		roles = append(roles, string(p.Role)+":"+p.Names[0])
	}
	// The client speaking isn't added again; a number isn't a name.
	if want := "CLIENT:Edith Carrow STAFF:Jo Bloggs CONTACT:Susan Pike"; strings.Join(roles, " ") != want {
		t.Errorf("people %v", roles)
	}
}

func TestClientName(t *testing.T) {
	var soql []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		soql = append(soql, q)
		if strings.Contains(q, "FROM Account") {
			w.Write([]byte(`{"done":true,"records":[{"Name":"Edith Carrow","FirstName":"Edith","LastName":"Carrow"}]}`))
			return
		}
		w.Write([]byte(`{"done":true,"records":[]}`))
	}))
	defer srv.Close()
	c := &SalesforceClients{Client: &salesforce.Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: staticTokens{}}}
	n, err := c.ClientName(context.Background(), "001000000000001AAA")
	if err != nil || n.First != "Edith" || n.Last != "Carrow" {
		t.Errorf("account: %+v %v", n, err)
	}
	n, err = c.ClientName(context.Background(), "003000000000001AAA")
	if err != nil || n != (ClientName{}) {
		t.Errorf("missing contact: %+v %v", n, err)
	}
	for _, id := range []string{"", "00T000000000001AAA", "001' OR Id != '"} {
		if n, err := c.ClientName(context.Background(), id); err != nil || n != (ClientName{}) {
			t.Errorf("%q: %+v %v", id, n, err)
		}
	}
	if len(soql) != 2 {
		t.Errorf("%d queries, want 2: %q", len(soql), soql)
	}
}
