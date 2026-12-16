package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"octopus/internal/babyshark"
	"octopus/internal/babyshark/dialpad"
	"octopus/internal/llm/llmtest"
)

type oneCall struct{ call babyshark.Call }

func (o oneCall) Call(_ context.Context, id string) (babyshark.Call, bool, error) {
	return o.call, id == o.call.LogID, nil
}

type oneTranscript struct{ tr dialpad.Transcript }

func (o oneTranscript) Transcript(context.Context, string) (dialpad.Transcript, error) {
	return o.tr, nil
}

type onePeople struct{ p babyshark.CallPeople }

func (o onePeople) CallPeople(context.Context, babyshark.Call) (babyshark.CallPeople, error) {
	return o.p, nil
}

func previewRig(fake *llmtest.Fake) previewDeps {
	return previewDeps{
		Calls: oneCall{babyshark.Call{LogID: "a1w000000000001AAA", CallID: "1001", ParentID: "001000000000001AAA", Seconds: 180}},
		Transcripts: oneTranscript{dialpad.Transcript{Lines: []dialpad.Line{
			{Speaker: "Jo Bloggs", Staff: true, Text: "Hi Edith, it's Jo."},
			{Speaker: "Edith Carrow", Text: "I fell on Tuesday."},
		}}},
		People:     onePeople{babyshark.CallPeople{Client: babyshark.Name{First: "Edith", Last: "Carrow"}}},
		Summariser: &babyshark.ModelSummariser{Client: fake},
		CanCall:    fake != nil,
	}
}

func TestPreviewPrintsWhatTheModelSees(t *testing.T) {
	var out bytes.Buffer
	if err := preview(context.Background(), &out, previewRig(nil), []string{"a1w000000000001AAA"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"=== System prompt (" + babyshark.PromptVersion, "[STAFF_1]: Hi [CLIENT], it's [STAFF_1].",
		"[CLIENT]: I fell on Tuesday.", "A 3-minute call."} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	user := got[strings.Index(got, "=== User message"):]
	for _, name := range []string{"Edith", "Carrow", "Jo", "Bloggs"} {
		if strings.Contains(user, name) {
			t.Errorf("%q in the user message", name)
		}
	}
	if strings.Contains(got, "what would be written") {
		t.Error("called the model without --model")
	}
}

func TestPreviewWithModel(t *testing.T) {
	fake := &llmtest.Fake{Respond: llmtest.Returns(map[string]any{
		"relevant": true, "classification": "Clinical", "summary": "[CLIENT] fell on Tuesday.",
		"excerpts": []string{"[CLIENT]: I fell on Tuesday."},
	})}
	var out bytes.Buffer
	if err := preview(context.Background(), &out, previewRig(fake), []string{"--model", "--user-only", "a1w000000000001AAA"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"Relevant: true", "Classification: Clinical", "Edith fell on Tuesday.",
		"Excerpts (1):", "Edith Carrow: I fell on Tuesday."} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "System prompt") || strings.Contains(got, "Would NOT") {
		t.Errorf("output:\n%s", got)
	}
}

func TestPreviewErrors(t *testing.T) {
	var out bytes.Buffer
	if err := preview(context.Background(), &out, previewRig(nil), []string{"--model", "a1w000000000001AAA"}); err == nil ||
		!strings.Contains(err.Error(), "SUMMARISER=openrouter") {
		t.Errorf("--model without settings: %v", err)
	}
	if err := preview(context.Background(), &out, previewRig(nil), []string{"a1w000000000002AAA"}); err == nil {
		t.Error("unknown call log: no error")
	}
	if err := preview(context.Background(), &out, previewRig(nil), nil); err == nil {
		t.Error("no Id: no error")
	}
}
