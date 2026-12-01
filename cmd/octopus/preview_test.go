package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"octopus/internal/pipeline"
	"octopus/internal/registry"
	"octopus/internal/registry/registrytest"
	"octopus/internal/sfstore"
	"octopus/internal/source"
)

type fakePreviewStore struct {
	clients []sfstore.Client
	notes   []source.Record
	writes  int
	asked   struct{ client, note, source string }
}

func (f *fakePreviewStore) FindClients(context.Context, string) ([]sfstore.Client, error) {
	return f.clients, nil
}

func (f *fakePreviewStore) ClientRecords(_ context.Context, src source.Spec, clientID, id string, limit int) ([]source.Record, error) {
	f.asked.client, f.asked.note, f.asked.source = clientID, id, src.Object
	return f.notes[:min(limit, len(f.notes))], nil
}

func (f *fakePreviewStore) RecordsAfter(context.Context, source.Spec, source.Cursor, time.Time, int) ([]source.Record, error) {
	return nil, errors.New("not used")
}

func (f *fakePreviewStore) Registry(context.Context) (registry.Registry, []string, error) {
	return registrytest.Registry(registry.ModeShadow), nil, nil
}

func (f *fakePreviewStore) StaffByUser(context.Context, []string) (map[string]string, error) {
	return map[string]string{"005A": "a0S1"}, nil
}

func (f *fakePreviewStore) ClientContext(context.Context, string) ([]pipeline.ContextRecord, error) {
	return []pipeline.ContextRecord{{ID: "a1r000000000001AAA", Object: "Risk__c",
		Summary: "Risk: Falls (status: Current)\ncontrolMeasures: Edith uses her walker."}}, nil
}

func (f *fakePreviewStore) Suggestions(context.Context, string) ([]pipeline.Existing, error) {
	return []pipeline.Existing{{ID: "a0X1"}}, nil // already handled: the preview must still show it
}

func (f *fakePreviewStore) Upsert(context.Context, []pipeline.Suggestion) error {
	f.writes++
	return nil
}
func (f *fakePreviewStore) Supersede(context.Context, []string) error { f.writes++; return nil }

func previewNote(id, text string) source.Record {
	return source.Record{Spec: source.Notes, ID: id, Name: "CN-" + id, Text: text, ClientID: "001000000000001AAA",
		ClientFirstName: "Edith", ClientLastName: "Carrow", AuthorID: "005A", AuthorFirstName: "Dana",
		AuthorLastName: "Lee", Date: "2026-11-30", LastModified: time.Now()}
}

func runPreviewTest(t *testing.T, store *fakePreviewStore, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	err := preview(context.Background(), &out, store, args)
	return out.String(), err
}

func TestPreview(t *testing.T) {
	store := &fakePreviewStore{
		clients: []sfstore.Client{{ID: "001000000000001AAA", Name: "Edith Carrow"}},
		notes: []source.Record{
			previewNote("a3n2", "Edith Carrow fell again. Dana Lee rang 0412 345 678."),
			previewNote("a3n1", "Edith slipped in the bathroom."),
		},
	}
	out, err := runPreviewTest(t, store, "Edith", "Carrow")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Client: Edith Carrow (001000000000001AAA)",
		"######## Session note CN-a3n2 (a3n2), dated 2026-11-30",
		"=== SYSTEM PROMPT\n", "UPDATE_RISK", // offered: the client has a risk
		"=== USER MESSAGE\n", "R1 (Risk__c):\n  Risk: Falls (status: Current)\n  controlMeasures: [CLIENT] uses her walker.",
		"The session note:\n<record>\n[CLIENT] fell again. [STAFF_1] rang [ID_1].\n</record>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	userPart := out[strings.Index(out, "=== USER MESSAGE"):]
	for _, leak := range []string{"Carrow", "Dana", "0412", "a1r0"} {
		if strings.Contains(userPart, leak) {
			t.Errorf("user message shows %q", leak)
		}
	}
	if strings.Contains(out, "CN-a3n1") {
		t.Error("previewed more than the newest note")
	}
	if store.writes != 0 {
		t.Errorf("%d writes", store.writes)
	}

	// --all: every note, the system prompt once; --user-only: none.
	out, err = runPreviewTest(t, store, "--all", "Edith Carrow")
	if err != nil || !strings.Contains(out, "CN-a3n1") || !strings.Contains(out, "=== SYSTEM PROMPT: the same as above") {
		t.Errorf("--all: %v\n%s", err, out)
	}
	out, err = runPreviewTest(t, store, "--user-only", "--note", "a3n2", "001000000000001AAA")
	if err != nil || strings.Contains(out, "SYSTEM PROMPT") || store.asked.note != "a3n2" {
		t.Errorf("--user-only --note: %v asked %+v\n%s", err, store.asked, out)
	}

	// A note a real run would skip says so.
	store.notes = []source.Record{previewNote("a3n3", "  ")}
	if out, err = runPreviewTest(t, store, "Edith"); err != nil || !strings.Contains(out, "would skip this record (empty)") {
		t.Errorf("skipped note: %v\n%s", err, out)
	}
}

func TestPreviewClientLookup(t *testing.T) {
	store := &fakePreviewStore{}
	if _, err := runPreviewTest(t, store, "Nobody"); err == nil || !strings.Contains(err.Error(), `no client matches "Nobody"`) {
		t.Errorf("no match: %v", err)
	}
	store.clients = []sfstore.Client{{ID: "001A", Name: "Joan Whitaker"}, {ID: "001B", Name: "Joan Whitaker"}}
	out, err := runPreviewTest(t, store, "Joan")
	if err == nil || !strings.Contains(out, "001A  Joan Whitaker") || !strings.Contains(out, "001B  Joan Whitaker") {
		t.Errorf("several: %v\n%s", err, out)
	}
	store.clients = store.clients[:1]
	if _, err := runPreviewTest(t, store, "Joan"); err == nil || !strings.Contains(err.Error(), "no session notes") {
		t.Errorf("no notes: %v", err)
	}
	if _, err := runPreviewTest(t, store); err == nil {
		t.Error("no client given: want an error")
	}
}

func TestPreviewAssessment(t *testing.T) {
	draft := source.Record{Spec: source.AHAssessments, ID: "a0A1", Name: "AH-1", Status: "Draft",
		ClientID: "001000000000001AAA", ClientFirstName: "Edith", ClientLastName: "Carrow", AuthorID: "005A",
		Date: "2026-12-01", Version: time.Time{}, LastModified: time.Now(),
		Text: "Recent Falls Details: Edith fell in the lounge.\n\nNew Goal 1: Walk to the letterbox daily."}
	store := &fakePreviewStore{clients: []sfstore.Client{{ID: "001000000000001AAA", Name: "Edith Carrow"}},
		notes: []source.Record{draft}}
	out, err := runPreviewTest(t, store, "--source", "ah", "Edith")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"######## Allied health assessment AH-1 (a0A1)",
		"Status Draft: a real run only reads an assessment once it's Complete.",
		"The allied health assessment:\n<record>\nRecent Falls Details: [CLIENT] fell in the lounge.",
		"CREATE_GOAL",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if store.asked.source != "Assessment__c" || strings.Contains(out, "CLINICAL_EVENT:") {
		t.Errorf("asked %+v; output:\n%s", store.asked, out)
	}
	if _, err := runPreviewTest(t, store, "--source", "calls", "Edith"); err == nil {
		t.Error("unknown source: want an error")
	}
}
