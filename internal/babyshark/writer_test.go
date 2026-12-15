package babyshark

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"octopus/internal/safeerr"
	"octopus/internal/salesforce"
)

func testWriter(t *testing.T, h http.HandlerFunc) *SalesforceWriter {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &SalesforceWriter{
		Client: &salesforce.Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: staticTokens{}},
		Now:    func() time.Time { return t0 },
	}
}

var goodResult = Result{
	Call: Call{LogID: "a1w000000000001", TaskID: "00T000000000001"},
	Summary: Summary{Text: "Client said she fell on Tuesday.", Classification: "Clinical", Relevant: true,
		Excerpts: []string{"Mary: I fell on Tuesday.", "Jo: Are you hurt?\nMary: Just a bruise."}},
	Model:         "dummy",
	PromptVersion: "dummy-1",
}

func TestSalesforceWriterWritesOnlyItsFields(t *testing.T) {
	var method, path string
	var body map[string]any
	w := testWriter(t, func(rw http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		json.NewDecoder(r.Body).Decode(&body)
		rw.WriteHeader(http.StatusNoContent)
	})
	if err := w.Write(context.Background(), goodResult); err != nil {
		t.Fatal(err)
	}
	if method != "PATCH" || path != "/services/data/v64.0/sobjects/Dialpad__Call_Log__c/a1w000000000001" {
		t.Errorf("sent %s %s", method, path)
	}
	want := map[string]any{
		"Call_Summary__c":                goodResult.Summary.Text,
		"Call_Classification__c":         "Clinical",
		"Call_Relevant__c":               true,
		"Call_Excerpts__c":               "Mary: I fell on Tuesday.\n\nJo: Are you hurt?\nMary: Just a bruise.",
		"Call_Summary_Model__c":          "dummy",
		"Call_Summary_Prompt_Version__c": "dummy-1",
		"Call_Summarised_At__c":          "2026-12-14T01:00:00.000Z",
	}
	if len(body) != len(want) {
		t.Errorf("body has %d fields, want %d: %v", len(body), len(want), keys(body))
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %v, want %v", k, body[k], v)
		}
	}
}

func TestSalesforceWriterClearsExcerptsOfIrrelevantCall(t *testing.T) {
	var body map[string]any
	w := testWriter(t, func(rw http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		rw.WriteHeader(http.StatusNoContent)
	})
	r := goodResult
	r.Summary = Summary{Text: "Asked for a copy of the invoice.", Classification: "Other"}
	if err := w.Write(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if v, ok := body["Call_Excerpts__c"]; !ok || v != nil {
		t.Errorf("excerpts %v (sent %v), want null", v, ok)
	}
	if body["Call_Relevant__c"] != false {
		t.Errorf("relevant %v", body["Call_Relevant__c"])
	}
}

func TestSalesforceWriterRefusesBadResults(t *testing.T) {
	w := testWriter(t, func(rw http.ResponseWriter, r *http.Request) {
		t.Error("nothing should be sent")
	})
	bad := []func(*Result){
		func(r *Result) { r.Summary.Text = "" },
		func(r *Result) { r.Summary.Classification = "Urgent" },
		func(r *Result) { r.Call.LogID = "" },
		func(r *Result) { r.Model = "" },
		func(r *Result) { r.PromptVersion = strings.Repeat("v", 65) },
	}
	for i, f := range bad {
		r := goodResult
		f(&r)
		if err := w.Write(context.Background(), r); err == nil {
			t.Errorf("case %d: no error", i)
		}
	}
}

func TestSalesforceWriterErrorsDontEchoContent(t *testing.T) {
	w := testWriter(t, func(rw http.ResponseWriter, r *http.Request) {
		rw.WriteHeader(http.StatusBadRequest)
		rw.Write([]byte(`[{"errorCode":"STRING_TOO_LONG","message":"Call Summary: Client asked to move Tuesday's visit."}]`))
	})
	err := w.Write(context.Background(), goodResult)
	if err == nil {
		t.Fatal("no error")
	}
	if d := safeerr.Describe(err); d != "salesforce 400 STRING_TOO_LONG" || safeerr.Transient(err) {
		t.Errorf("described %q, transient %v", d, safeerr.Transient(err))
	}
}

func keys(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}
