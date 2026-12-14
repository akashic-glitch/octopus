package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"octopus/internal/llm/llmtest"
	"octopus/internal/model"
	"octopus/internal/registry"
	"octopus/internal/registry/registrytest"
	"octopus/internal/salesforce"
	"octopus/internal/source"
	"octopus/internal/suggest"
	"octopus/internal/text"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeStore struct {
	staff       map[string]string
	notes       []source.Record
	reg         registry.Registry
	existing    map[string][]Existing
	upserted    []Suggestion
	superseded  []string
	upsertErr   error
	context     []ContextRecord
	contextErr  error
	fetchCalls  int
	registryErr error
}

func (f *fakeStore) RecordsAfter(_ context.Context, src source.Spec, after source.Cursor, until time.Time, limit int) ([]source.Record, error) {
	f.fetchCalls++
	var out []source.Record
	for _, n := range f.notes {
		if n.Object == src.Object && after.After(n) && !n.Version.After(until) && len(out) < limit {
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *fakeStore) Registry(context.Context) (registry.Registry, []string, error) {
	return f.reg, nil, f.registryErr
}

func (f *fakeStore) StaffByUser(_ context.Context, users []string) (map[string]string, error) {
	out := map[string]string{}
	for _, u := range users {
		if s, ok := f.staff[u]; ok {
			out[u] = s
		}
	}
	return out, nil
}

func (f *fakeStore) ClientContext(context.Context, string) ([]ContextRecord, error) {
	return f.context, f.contextErr
}

func (f *fakeStore) Suggestions(_ context.Context, id string) ([]Existing, error) {
	return f.existing[id], nil
}

// Upsert is all or none, like the real one, and later reads see what it wrote.
func (f *fakeStore) Upsert(_ context.Context, s []Suggestion) error {
	if f.upsertErr != nil {
		return f.upsertErr
	}
	f.upserted = append(f.upserted, s...)
	if f.existing == nil {
		f.existing = map[string][]Existing{}
	}
	for _, sg := range s {
		payload, _ := json.Marshal(sg.Payload)
		f.existing[sg.SourceID] = append(f.existing[sg.SourceID], Existing{
			ID: "sug-" + sg.Key[:8], Key: sg.Key, ActionType: sg.ActionType, TargetID: sg.TargetID, Status: sg.Status,
			SourceVersion: sg.SourceVersion, RunID: sg.RunID, Evidence: sg.Evidence, Payload: string(payload)})
	}
	return nil
}

func (f *fakeStore) Supersede(_ context.Context, ids []string) error {
	f.superseded = append(f.superseded, ids...)
	for src, es := range f.existing {
		for i := range es {
			if slices.Contains(ids, es[i].ID) {
				f.existing[src][i].Status = StatusSuperseded
			}
		}
	}
	return nil
}

// counting wraps a suggester and counts calls.
type counting struct {
	suggest.Suggester
	calls int
}

func (c *counting) Suggest(ctx context.Context, in suggest.Input) ([]suggest.Proposal, error) {
	c.calls++
	return c.Suggester.Suggest(ctx, in)
}

type memCheckpoints struct {
	c     source.Cursor
	saved bool
}

func (m *memCheckpoints) Load() (source.Cursor, bool, error) { return m.c, m.saved, nil }
func (m *memCheckpoints) Save(c source.Cursor) error         { m.c, m.saved = c, true; return nil }

var t0 = time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)

func note(id string, at time.Time, text string) source.Record {
	return source.Record{Spec: source.Notes, ID: id, ClientID: "001000000000001AAA", AuthorID: "005000000000001AAA",
		Date: "2026-11-26", Version: at, LastModified: at, Text: text}
}

// riskOnly is the real CREATE_RISK entry on its own, so a fall proposes one
// suggestion rather than a risk and a clinical event.
func riskOnly(mode string) registry.Registry {
	return registry.Registry{"CREATE_RISK": registrytest.Registry(mode)["CREATE_RISK"]}
}

func newProcessor(s Store) *Processor {
	return &Processor{Store: s, Suggester: suggest.DefaultRules(), Log: quiet}
}

func TestProcessWritesShadowSuggestion(t *testing.T) {
	store := &fakeStore{}
	p := newProcessor(store)
	n := note("a01000000000001AAA", t0, "Visited Mum at home.\nShe fell in the bathroom on Tuesday. No injuries.")

	c, err := p.Process(context.Background(), n, riskOnly(registry.ModeLive))
	if err != nil {
		t.Fatal(err)
	}
	if c.Written != 1 || len(store.upserted) != 1 {
		t.Fatalf("counts %+v, upserted %d", c, len(store.upserted))
	}
	s := store.upserted[0]
	if s.Status != StatusShadow {
		t.Errorf("status %q: Live types must stay Shadow unless AllowLive", s.Status)
	}
	if s.Evidence != "She fell in the bathroom on Tuesday." {
		t.Errorf("evidence %q", s.Evidence)
	}
	if s.Payload["category"] != "Falls" || s.Payload["dateAdded"] != "2026-11-26" || s.Payload["details"] != s.Evidence {
		t.Errorf("payload %v", s.Payload)
	}
	if s.SourceObject != source.Notes.Object || s.SourceID != n.ID || !s.SourceVersion.Equal(t0) ||
		s.ClientID != n.ClientID || s.AssignedTo != n.AuthorID || s.Model != "rules" || len(s.RunID) != 18 {
		t.Errorf("suggestion %+v", s)
	}
	want := IdempotencyKey(n.ID, "2026-11-26T01:00:00.000Z", "CREATE_RISK", "", 0)
	if s.Key != want || len(s.Key) != 64 {
		t.Errorf("key %q, want %q", s.Key, want)
	}
}

// A retry of the same note version (say, after a failed write) must reuse
// the run id, and a new version must get a new one.
func TestRunIDFollowsVersion(t *testing.T) {
	text := "She fell in the bathroom on Tuesday."
	runOf := func(n source.Record) string {
		store := &fakeStore{}
		if _, err := newProcessor(store).Process(context.Background(), n, riskOnly(registry.ModeShadow)); err != nil {
			t.Fatal(err)
		}
		if len(store.upserted) != 1 {
			t.Fatalf("upserted %d", len(store.upserted))
		}
		return store.upserted[0].RunID
	}
	first := runOf(note("a01000000000001AAA", t0, text))
	if again := runOf(note("a01000000000001AAA", t0, text)); again != first {
		t.Errorf("retry got run id %q, first run %q", again, first)
	}
	if edited := runOf(note("a01000000000001AAA", t0.Add(time.Minute), text)); edited == first {
		t.Error("a new version must get a new run id")
	}
	if len(first) != 18 || first != RunID("a01000000000001AAA", "2026-11-26T01:00:00.000Z") {
		t.Errorf("run id %q", first)
	}
}

func TestProcessAllowLive(t *testing.T) {
	store := &fakeStore{}
	p := newProcessor(store)
	p.AllowLive = true
	n := note("a01000000000001AAA", t0, "He slipped on the wet floor.")

	if _, err := p.Process(context.Background(), n, riskOnly(registry.ModeLive)); err != nil {
		t.Fatal(err)
	}
	if store.upserted[0].Status != StatusPending {
		t.Errorf("status %q", store.upserted[0].Status)
	}
	store.upserted = nil
	n.ID = "a01000000000002AAA"
	if _, err := p.Process(context.Background(), n, riskOnly(registry.ModeShadow)); err != nil {
		t.Fatal(err)
	}
	if store.upserted[0].Status != StatusShadow {
		t.Errorf("Shadow type written as %q", store.upserted[0].Status)
	}
}

func TestProcessSkipsAndNoMatch(t *testing.T) {
	reg := riskOnly(registry.ModeShadow)
	for _, tc := range []struct {
		name string
		n    source.Record
		reg  registry.Registry
		skip string
	}{
		{"empty", note("a1", t0, "  "), reg, "empty"},
		{"no client", func() source.Record { n := note("a1", t0, "fell"); n.ClientID = ""; return n }(), reg, "no client"},
		{"no types", note("a1", t0, "fell"), registry.Registry{}, "no action types enabled"},
		{"no match", note("a1", t0, "Enjoyed the music group."), reg, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeStore{}
			c, err := newProcessor(store).Process(context.Background(), tc.n, tc.reg)
			if err != nil || c.Skipped != tc.skip || len(store.upserted) != 0 {
				t.Errorf("counts %+v err %v upserted %d", c, err, len(store.upserted))
			}
		})
	}
}

type fixedSuggester struct{ props []suggest.Proposal }

func (f fixedSuggester) Suggest(context.Context, suggest.Input) ([]suggest.Proposal, error) {
	return f.props, nil
}
func (fixedSuggester) Model() string         { return "fixed" }
func (fixedSuggester) PromptVersion() string { return "1" }

func TestProcessDropsInvalidProposals(t *testing.T) {
	text := "She fell in the bathroom."
	good := func() suggest.Proposal {
		return suggest.Proposal{ActionType: "CREATE_RISK", Evidence: "She fell in the bathroom.", Rationale: "Fall.",
			Confidence: 0.9, Payload: map[string]any{"details": "Fell in bathroom", "category": "Falls"}}
	}
	mod := func(f func(*suggest.Proposal)) suggest.Proposal { p := good(); f(&p); return p }
	props := []suggest.Proposal{
		mod(func(p *suggest.Proposal) { p.ActionType = "DELETE_EVERYTHING" }),
		mod(func(p *suggest.Proposal) { p.Evidence = "She fell down the stairs." }), // not in note
		mod(func(p *suggest.Proposal) { p.Evidence = "" }),
		mod(func(p *suggest.Proposal) { p.Confidence = 0.1 }), // below threshold
		mod(func(p *suggest.Proposal) { p.Confidence = 1.5 }),
		mod(func(p *suggest.Proposal) { p.Rationale = "" }),
		mod(func(p *suggest.Proposal) { p.TargetID = "a02000000000001AAA" }), // target on a Create
		mod(func(p *suggest.Proposal) { p.Payload["category"] = "Nope" }),
		mod(func(p *suggest.Proposal) { p.Payload["Risk_Status__c"] = "Previous" }),
		good(),
		good(), // duplicate key
	}
	reg := riskOnly(registry.ModeShadow)
	reg["CREATE_RISK"].ConfidenceThreshold = 0.5
	store := &fakeStore{}
	p := &Processor{Store: store, Suggester: fixedSuggester{props}, Log: quiet}

	c, err := p.Process(context.Background(), note("a1", t0, text), reg)
	if err != nil {
		t.Fatal(err)
	}
	if c.Proposed != len(props) || c.Dropped != len(props)-1 || c.Written != 1 {
		t.Errorf("counts %+v", c)
	}
}

func TestProcessOwnedKeysAndRationale(t *testing.T) {
	prop := suggest.Proposal{ActionType: "CREATE_RISK", Evidence: "She  fell\nin the bathroom.", Confidence: 0.9,
		Rationale: strings.Repeat("r", 300),
		Payload:   map[string]any{"details": "d", "category": "Falls", "dateAdded": "1999-01-01", "assessedBy": "a03000000000001AAA"}}
	store := &fakeStore{}
	p := &Processor{Store: store, Suggester: fixedSuggester{[]suggest.Proposal{prop}}, Log: quiet}

	if _, err := p.Process(context.Background(), note("a1", t0, "She fell in the bathroom."), riskOnly(registry.ModeShadow)); err != nil {
		t.Fatal(err)
	}
	s := store.upserted[0]
	if s.Payload["dateAdded"] != "2026-11-26" {
		t.Errorf("dateAdded %v: Octopus fills it from the note", s.Payload["dateAdded"])
	}
	if _, ok := s.Payload["assessedBy"]; ok {
		t.Error("assessedBy must not come from the suggester")
	}
	if n := len([]rune(s.Rationale)); n != 255 {
		t.Errorf("rationale length %d", n)
	}
}

// A version is handled once: running it again doesn't ask the suggester
// (whose answer could differ) and writes nothing.
func TestProcessHandlesAVersionOnce(t *testing.T) {
	store := &fakeStore{}
	sg := &counting{Suggester: suggest.DefaultRules()}
	p := &Processor{Store: store, Suggester: sg, Log: quiet}
	n := note("a01000000000001AAA", t0, "She fell in the bathroom.")

	for range 2 {
		if _, err := p.Process(context.Background(), n, riskOnly(registry.ModeShadow)); err != nil {
			t.Fatal(err)
		}
	}
	if sg.calls != 1 || len(store.upserted) != 1 {
		t.Errorf("suggester calls %d, upserted %d", sg.calls, len(store.upserted))
	}

	// A failed write leaves nothing behind, so the retry asks again.
	store2 := &fakeStore{upsertErr: errors.New("boom")}
	sg2 := &counting{Suggester: suggest.DefaultRules()}
	p2 := &Processor{Store: store2, Suggester: sg2, Log: quiet}
	if _, err := p2.Process(context.Background(), n, riskOnly(registry.ModeShadow)); err == nil {
		t.Fatal("want error")
	}
	store2.upsertErr = nil
	c, err := p2.Process(context.Background(), n, riskOnly(registry.ModeShadow))
	if err != nil || c.Written != 1 || sg2.calls != 2 {
		t.Errorf("retry: counts %+v err %v calls %d", c, err, sg2.calls)
	}
}

func TestProcessSeveralOfOneType(t *testing.T) {
	store := &fakeStore{}
	n := note("a01000000000001AAA", t0, "She fell in the bathroom. Taken to hospital by ambulance.")
	reg := registry.Registry{"CLINICAL_EVENT": registrytest.Registry(registry.ModeShadow)["CLINICAL_EVENT"]}
	c, err := newProcessor(store).Process(context.Background(), n, reg)
	if err != nil || c.Written != 2 {
		t.Fatalf("counts %+v err %v", c, err)
	}
	version := "2026-11-26T01:00:00.000Z"
	if store.upserted[0].Key != IdempotencyKey(n.ID, version, "CLINICAL_EVENT", "", 0) ||
		store.upserted[1].Key != IdempotencyKey(n.ID, version, "CLINICAL_EVENT", "", 1) {
		t.Error("keys should number the events 0 and 1")
	}
}

func TestProcessSupersedesOnlyTheSameSuggestion(t *testing.T) {
	reg := riskOnly(registry.ModeShadow)
	store := &fakeStore{}
	p := newProcessor(store)
	v1 := note("a01000000000001AAA", t0, "She fell in the bathroom.")
	if _, err := p.Process(context.Background(), v1, reg); err != nil {
		t.Fatal(err)
	}
	first := store.existing[v1.ID][0].ID
	store.existing[v1.ID] = append(store.existing[v1.ID],
		Existing{ID: "dismissed", ActionType: "CREATE_RISK", Status: "Dismissed", SourceVersion: t0, Evidence: "She fell in the bathroom."},
		Existing{ID: "other-type", ActionType: "CREATE_GOAL", Status: StatusPending, SourceVersion: t0, Evidence: "She fell in the bathroom."})

	// v2 only adds a sentence: the risk is proposed again from the same
	// sentence, so it replaces the v1 one. Closed and other-type suggestions stay.
	v2 := v1
	v2.Version, v2.LastModified, v2.Text = t0.Add(time.Hour), t0.Add(time.Hour), "She fell in the bathroom.  Lunch was good."
	c, err := p.Process(context.Background(), v2, reg)
	if err != nil {
		t.Fatal(err)
	}
	if c.Written != 1 || !slices.Equal(store.superseded, []string{first}) {
		t.Fatalf("v2: counts %+v superseded %v", c, store.superseded)
	}

	// v3 rewrites the sentence: a new risk, but the v2 one isn't the same
	// suggestion, so it stays open (a duplicate, not a hidden suggestion).
	store.superseded = nil
	v3 := v1
	v3.Version, v3.LastModified, v3.Text = t0.Add(2*time.Hour), t0.Add(2*time.Hour), "She fell in the shower."
	if c, err := p.Process(context.Background(), v3, reg); err != nil || c.Written != 1 || len(store.superseded) != 0 {
		t.Fatalf("v3: counts %+v err %v superseded %v", c, err, store.superseded)
	}

	// v4 proposes nothing: everything stays.
	v4 := v1
	v4.Version, v4.LastModified, v4.Text = t0.Add(3*time.Hour), t0.Add(3*time.Hour), "Enjoyed the music group."
	if _, err := p.Process(context.Background(), v4, reg); err != nil || len(store.superseded) != 0 {
		t.Errorf("v4: err %v superseded %v", err, store.superseded)
	}
}

// When several old suggestions share a type, target and evidence, only exact
// payload matches are superseded: guessing could hide the wrong one.
func TestProcessSupersedeAmbiguous(t *testing.T) {
	const ev = "She fell and was taken to hospital by ambulance."
	reg := registry.Registry{"CLINICAL_EVENT": registrytest.Registry(registry.ModeShadow)["CLINICAL_EVENT"]}
	n := note("a01000000000001AAA", t0.Add(time.Hour), ev)
	payload := func(cat string) string {
		return `{"category":"` + cat + `","dateReported":"2026-11-26","detail":"` + ev + `"}`
	}
	store := &fakeStore{existing: map[string][]Existing{n.ID: {
		{ID: "old-fall", ActionType: "CLINICAL_EVENT", Status: StatusShadow, SourceVersion: t0, Evidence: ev, Payload: payload("Fall")},
		{ID: "old-hosp", ActionType: "CLINICAL_EVENT", Status: StatusShadow, SourceVersion: t0, Evidence: ev, Payload: payload("Unplanned Hospital Admission")},
	}}}
	fallOnly := fixedSuggester{[]suggest.Proposal{{ActionType: "CLINICAL_EVENT", Evidence: ev, Rationale: "r", Confidence: 0.9,
		Payload: map[string]any{"category": "Fall", "detail": ev}}}}
	p := &Processor{Store: store, Suggester: fallOnly, Log: quiet}
	if _, err := p.Process(context.Background(), n, reg); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.superseded, []string{"old-fall"}) {
		t.Errorf("superseded %v, want only old-fall", store.superseded)
	}
}

func newPoller(store *fakeStore, cp *memCheckpoints) *Poller {
	return &Poller{
		Source: source.Notes, Store: store, Processor: newProcessor(store), Checkpoints: cp,
		Interval: time.Minute, Settle: time.Minute, StartFrom: t0.Add(-time.Hour),
		BatchSize: 2, MaxAttempts: 3, Log: quiet, Now: func() time.Time { return t0.Add(10 * time.Minute) },
	}
}

func TestPollerAdvancesCheckpointThroughPages(t *testing.T) {
	store := &fakeStore{reg: riskOnly(registry.ModeShadow), notes: []source.Record{
		note("a01000000000001AAA", t0, "She fell."),
		note("a01000000000002AAA", t0, "Lunch was good."),
		note("a01000000000003AAA", t0.Add(time.Minute), "He tripped on the rug."),
		note("a01000000000004AAA", t0.Add(9*time.Minute+30*time.Second), "Fell again."), // not settled yet
	}}
	cp := &memCheckpoints{}
	p := newPoller(store, cp)

	if err := p.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.upserted) != 2 {
		t.Errorf("upserted %d, want 2", len(store.upserted))
	}
	if cp.c.ID != "a01000000000003AAA" {
		t.Errorf("checkpoint %+v", cp.c)
	}
	if h := p.Health(); h.LastSuccess.IsZero() || h.LastError != "" || h.Checkpoint != cp.c {
		t.Errorf("health %+v", h)
	}

	// Next cycle, later: only the newly settled note.
	p.Now = func() time.Time { return t0.Add(20 * time.Minute) }
	if err := p.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.upserted) != 3 || cp.c.ID != "a01000000000004AAA" {
		t.Errorf("upserted %d checkpoint %+v", len(store.upserted), cp.c)
	}
}

func TestPollerRetriesThenSkips(t *testing.T) {
	store := &fakeStore{reg: riskOnly(registry.ModeShadow), notes: []source.Record{
		note("a01000000000001AAA", t0, "She fell."),
		note("a01000000000002AAA", t0.Add(time.Second), "He fell."),
	}}
	cp := &memCheckpoints{}
	p := newPoller(store, cp)
	ctx := context.Background()

	// Transient failures never use up attempts.
	store.upsertErr = &net.OpError{Op: "dial", Err: errors.New("refused")}
	for range 5 {
		if err := p.Cycle(ctx); err == nil {
			t.Fatal("want error")
		}
	}
	if cp.c.ID != "" {
		t.Fatalf("checkpoint moved on a transient error: %+v", cp.c)
	}
	if h := p.Health(); h.LastError != "network error" {
		t.Errorf("health error %q", h.LastError)
	}

	// Write rejections never use up attempts either: they mean Octopus or
	// the org needs fixing, not that the note is bad.
	store.upsertErr = &WriteError{Failed: 1, Codes: []string{"STRING_TOO_LONG"}}
	for range 6 {
		if err := p.Cycle(ctx); err == nil {
			t.Fatal("want error")
		}
	}
	if cp.c.ID != "" {
		t.Fatalf("checkpoint moved on a write rejection: %+v", cp.c)
	}

	// Permanent failures are retried MaxAttempts times, then skipped.
	store.upsertErr = errors.New("suggest: broken")
	for range 2 {
		if err := p.Cycle(ctx); err == nil {
			t.Fatal("want error")
		}
	}
	if cp.c.ID != "" {
		t.Fatalf("skipped too early: %+v", cp.c)
	}
	_ = p.Cycle(ctx) // third attempt: first note skipped; second note then fails once
	if cp.c.ID != "a01000000000001AAA" {
		t.Fatalf("checkpoint %+v", cp.c)
	}
}

func TestTransientAndSafeError(t *testing.T) {
	for _, tc := range []struct {
		err       error
		transient bool
		safe      string
	}{
		{&salesforce.APIError{Status: 400, Code: "STRING_TOO_LONG", Message: "value: Mum fell"}, false, "salesforce 400 STRING_TOO_LONG"},
		{&salesforce.APIError{Status: 503, Code: "SERVER_UNAVAILABLE"}, true, "salesforce 503 SERVER_UNAVAILABLE"},
		{&salesforce.OAuthError{Status: 400, Code: "invalid_client"}, true, "salesforce oauth 400 invalid_client"},
		{&WriteError{Failed: 1, Codes: []string{"UNABLE_TO_LOCK_ROW"}, Transient: true}, true, "1 record(s) rejected: UNABLE_TO_LOCK_ROW"},
		{&WriteError{Failed: 1, Codes: []string{"STRING_TOO_LONG"}}, true, "1 record(s) rejected: STRING_TOO_LONG"},
		{errors.New("suggest: broken"), false, "suggest: broken"},
	} {
		if got := Transient(tc.err); got != tc.transient {
			t.Errorf("Transient(%v) = %v", tc.err, got)
		}
		if got := SafeError(tc.err); got != tc.safe {
			t.Errorf("SafeError = %q, want %q", got, tc.safe)
		}
	}
}

func TestStaffAndClinicalEvent(t *testing.T) {
	const staffID = "a0S000000000001AAA"
	n := note("a01000000000001AAA", t0, "She fell in the bathroom.")
	store := &fakeStore{
		reg:   registrytest.Registry(registry.ModeShadow),
		notes: []source.Record{n},
		staff: map[string]string{n.AuthorID: staffID},
	}
	p := newPoller(store, &memCheckpoints{})
	if err := p.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	byType := map[string]Suggestion{}
	for _, s := range store.upserted {
		byType[s.ActionType] = s
	}
	if len(byType) != 2 {
		t.Fatalf("upserted %+v", store.upserted)
	}
	risk, event := byType["CREATE_RISK"], byType["CLINICAL_EVENT"]
	if risk.Payload["assessedBy"] != staffID || risk.Payload["dateAdded"] != "2026-11-26" {
		t.Errorf("risk payload %v", risk.Payload)
	}
	if event.Payload["reportedBy"] != staffID || event.Payload["dateReported"] != "2026-11-26" ||
		event.Payload["category"] != "Fall" || event.Payload["detail"] != "She fell in the bathroom." || event.Status != StatusShadow {
		t.Errorf("event %+v", event)
	}
	if risk.Key == event.Key {
		t.Error("types must have different keys")
	}

	// No Staff record for the author: left blank, still proposed.
	store.upserted, store.staff = nil, nil
	store.notes = []source.Record{note("a01000000000002AAA", t0.Add(time.Second), "She fell again.")}
	if err := p.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, s := range store.upserted {
		if _, ok := s.Payload["assessedBy"]; ok {
			t.Errorf("assessedBy set without a Staff record: %v", s.Payload)
		}
		if _, ok := s.Payload["reportedBy"]; ok {
			t.Errorf("reportedBy set without a Staff record: %v", s.Payload)
		}
	}
	if len(store.upserted) != 2 {
		t.Errorf("upserted %d", len(store.upserted))
	}
}

// seeing records what the suggester was given, then proposes fixed proposals.
type seeing struct {
	fixedSuggester
	text string
}

func (s *seeing) Suggest(ctx context.Context, in suggest.Input) ([]suggest.Proposal, error) {
	s.text = in.Text
	return s.fixedSuggester.Suggest(ctx, in)
}

func TestProcessPseudonymises(t *testing.T) {
	n := note("a01000000000001AAA", t0, "Mary's  daughter rang 0412 345 678.\nMary Smith fell in the bathroom; Will Rose helped.")
	n.ClientFirstName, n.ClientLastName, n.AuthorFirstName, n.AuthorLastName = "Mary", "Smith", "Will", "Rose"
	prop := func(evidence, details string) suggest.Proposal {
		return suggest.Proposal{ActionType: "CREATE_RISK", Evidence: evidence, Rationale: "[CLIENT] fell.", Confidence: 0.9,
			Payload: map[string]any{"details": details, "category": "Falls"}}
	}
	sg := &seeing{fixedSuggester: fixedSuggester{[]suggest.Proposal{
		prop("[CLIENT] fell in the bathroom; [STAFF_1] helped.", "[CLIENT] fell; [STAFF_1] attended."),
		prop("[CLIENT] fell in the bathroom", "[FAMILY_1] says [CLIENT] fell."), // token never issued
		prop("Mary fell in the bathroom", "x"),                                  // quotes real text the model never saw
	}}}
	store := &fakeStore{}
	p := &Processor{Store: store, Suggester: sg, Log: quiet}
	c, err := p.Process(context.Background(), n, riskOnly(registry.ModeShadow))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"Mary", "Smith", "Will", "Rose", "0412"} {
		if strings.Contains(sg.text, leak) {
			t.Errorf("suggester saw %q: %q", leak, sg.text)
		}
	}
	if c.Written != 1 || c.Dropped != 2 {
		t.Fatalf("counts %+v", c)
	}
	s := store.upserted[0]
	if s.Evidence != "Mary Smith fell in the bathroom; Will Rose helped." || !text.ContainsVerbatim(n.Text, s.Evidence) {
		t.Errorf("evidence %q", s.Evidence)
	}
	// A token comes back as the first form of the name the note used.
	if s.Payload["details"] != "Mary fell; Will Rose attended." || s.Rationale != "Mary fell." {
		t.Errorf("payload %v rationale %q", s.Payload, s.Rationale)
	}
}

func TestEveryOwnedKeyIsFilled(t *testing.T) {
	for _, k := range registry.OwnedKeys {
		if _, ok := octopusOwned[k]; !ok {
			t.Errorf("no fill for owned key %q", k)
		}
	}
	if len(octopusOwned) != len(registry.OwnedKeys) {
		t.Error("octopusOwned has keys registry.OwnedKeys doesn't")
	}
}

func withUpdateRisk() registry.Registry {
	reg := registrytest.Registry(registry.ModeShadow)
	upd := *reg["CREATE_RISK"]
	upd.Key, upd.Operation = "UPDATE_RISK", "Update"
	reg["UPDATE_RISK"] = &upd
	return reg
}

func TestProcessClientContext(t *testing.T) {
	n := note("a01000000000001AAA", t0, "Mary fell again in the bathroom.")
	n.ClientFirstName, n.ClientLastName = "Mary", "Smith"
	store := &fakeStore{context: []ContextRecord{
		{ID: "a0R000000000001AAA", Object: "Risk__c", Summary: "Risk: Falls (status: Current)"},
		{ID: "a0G000000000001AAA", Object: "Goals__c", Summary: "Goal: Mary Smith to walk to the shops (status: Working Towards)"},
	}}
	update := func(target string) suggest.Proposal {
		return suggest.Proposal{ActionType: "UPDATE_RISK", TargetID: target, Evidence: "[CLIENT] fell again", Rationale: "Another fall.",
			Confidence: 0.9, Payload: map[string]any{"impact": "Major"}}
	}
	sg := &seeingInput{fixedSuggester: fixedSuggester{[]suggest.Proposal{
		update("R1"),
		update("R9"),                 // not handed out
		update("R2"),                 // a goal, not a risk
		update("a0R000000000001AAA"), // a real Id: the suggester never sees those
	}}}
	p := &Processor{Store: store, Suggester: sg, ClientContext: true, Log: quiet}
	c, err := p.Process(context.Background(), n, withUpdateRisk())
	if err != nil {
		t.Fatal(err)
	}
	got := sg.in.Context
	if len(got) != 2 || got[0] != (suggest.Record{Handle: "R1", Object: "Risk__c", Summary: "Risk: Falls (status: Current)"}) ||
		got[1].Summary != "Goal: [CLIENT] to walk to the shops (status: Working Towards)" {
		t.Errorf("context %+v", got)
	}
	if c.Written != 1 || c.Dropped != 3 || store.upserted[0].TargetID != "a0R000000000001AAA" {
		t.Errorf("counts %+v upserted %+v", c, store.upserted)
	}

	// A permanent failure loading context: suggest without it.
	store2 := &fakeStore{contextErr: &salesforce.APIError{Status: 400, Code: "INVALID_TYPE"}}
	p2 := &Processor{Store: store2, Suggester: suggest.DefaultRules(), ClientContext: true, Log: quiet}
	if c, err := p2.Process(context.Background(), note("a1", t0, "She fell."), riskOnly(registry.ModeShadow)); err != nil || c.Written != 1 {
		t.Errorf("permanent context error: counts %+v err %v", c, err)
	}
	// A transient one: try the note again later.
	store2.contextErr = &salesforce.APIError{Status: 503, Code: "SERVER_UNAVAILABLE"}
	if _, err := p2.Process(context.Background(), note("a2", t0, "She fell."), riskOnly(registry.ModeShadow)); err == nil || !Transient(err) {
		t.Errorf("transient context error: %v", err)
	}
}

type seeingInput struct {
	fixedSuggester
	in suggest.Input
}

func (s *seeingInput) Suggest(ctx context.Context, in suggest.Input) ([]suggest.Proposal, error) {
	s.in = in
	return s.fixedSuggester.Suggest(ctx, in)
}

// The whole path with a model: what the model sees has no names or Ids,
// and what's written has them back.
func TestProcessWithModel(t *testing.T) {
	n := note("a01000000000001AAA", t0, "Mary Smith slipped in the shower; Will Rose found her.\nRang Tom on 0412 345 678.")
	n.ClientFirstName, n.ClientLastName, n.AuthorFirstName, n.AuthorLastName = "Mary", "Smith", "Will", "Rose"
	store := &fakeStore{context: []ContextRecord{{ID: "a0R000000000001AAA", Object: "Risk__c", Summary: "Risk: Falls (status: Current)"}}}
	fake := &llmtest.Fake{Respond: llmtest.Returns(map[string]any{"suggestions": []any{
		map[string]any{"actionType": "CLINICAL_EVENT", "evidence": "[CLIENT] slipped in the shower; [STAFF_1] found her.",
			"rationale": "[CLIENT] had a fall.", "confidence": 0.85,
			"payload": []any{map[string]any{"field": "category", "value": "Fall"},
				map[string]any{"field": "detail", "value": "[CLIENT] slipped in the shower and was found by [STAFF_1]."}}},
		map[string]any{"actionType": "UPDATE_RISK", "target": "R1", "evidence": "[CLIENT] slipped in the shower",
			"rationale": "Another fall.", "confidence": 0.7, "payload": []any{
				map[string]any{"field": "controlMeasures", "value": "Non-slip mat; call [FAMILY_1]."}}},
	}})}
	p := &Processor{Store: store, Suggester: &model.Suggester{Client: fake}, ClientContext: true, Log: quiet}
	c, err := p.Process(context.Background(), n, withUpdateRisk())
	if err != nil {
		t.Fatal(err)
	}
	req := fake.Requests[0]
	for _, leak := range []string{"Mary", "Smith", "Will", "Rose", "0412", "a0R0", "001000"} {
		if strings.Contains(req.System+req.User, leak) {
			t.Errorf("model saw %q", leak)
		}
	}
	if !strings.Contains(req.User, "R1 (Risk__c):\n  Risk: Falls (status: Current)") || !strings.Contains(req.System, "UPDATE_RISK") {
		t.Errorf("request:\n%s\n%s", req.System, req.User)
	}
	// The update's [FAMILY_1] was never issued (Tom has no record), so it's dropped.
	if c.Written != 1 || c.Dropped != 1 {
		t.Fatalf("counts %+v", c)
	}
	s := store.upserted[0]
	if s.Evidence != "Mary Smith slipped in the shower; Will Rose found her." ||
		s.Payload["detail"] != "Mary Smith slipped in the shower and was found by Will Rose." ||
		s.Rationale != "Mary Smith had a fall." || s.Model != "fake" || s.PromptVersion != model.PromptVersion {
		t.Errorf("suggestion %+v", s)
	}
}

// An assessment: offered risks and goals but not clinical events, contacts
// tokenised, evidence held to one field, and its version (Completed_At__c)
// kept apart from the LastModifiedDate written for the stale check.
func TestProcessAssessment(t *testing.T) {
	completed, modified := t0, t0.Add(5*time.Minute) // the SAH flow saves again after completion
	n := source.Record{Spec: source.SAHAssessments, ID: "a0H000000000001AAA", ClientID: "001000000000001AAA",
		AuthorID: "005000000000001AAA", Date: "2026-11-26", Version: completed, LastModified: modified,
		ClientFirstName: "Joan", ClientLastName: "Whitaker", Others: []string{"Susan Whitaker (daughter)", "Dr Anita Patel"},
		Text: "Primary Contact Name: Susan Whitaker (daughter)\n\nGP Name: Dr Anita Patel\n\n" +
			"Recent Falls Details: Tripped on the front step in October.\n\n" +
			"Home Modifications Maintenance Required: Rail needed at the front step."}
	ev := func(e string) suggest.Proposal {
		return suggest.Proposal{ActionType: "CREATE_RISK", Evidence: e, Rationale: "Falls risk.", Confidence: 0.8,
			Payload: map[string]any{"details": "Trips on the front step.", "category": "Falls"}}
	}
	sg := &seeingInput{fixedSuggester: fixedSuggester{[]suggest.Proposal{
		ev("Recent Falls Details: Tripped on the front step in October."),
		ev("in October. Home Modifications Maintenance Required: Rail needed"), // crosses two fields
		{ActionType: "CLINICAL_EVENT", Evidence: "Tripped on the front step in October.", Rationale: "A fall.",
			Confidence: 0.9, Payload: map[string]any{"category": "Fall", "detail": "Tripped."}},
	}}}
	store := &fakeStore{}
	p := &Processor{Store: store, Suggester: sg, Log: quiet}
	c, err := p.Process(context.Background(), n, registrytest.Registry(registry.ModeShadow))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sg.in.Types["CLINICAL_EVENT"]; ok {
		t.Error("CLINICAL_EVENT offered for an assessment")
	}
	if _, ok := sg.in.Types["CREATE_GOAL"]; !ok {
		t.Error("CREATE_GOAL not offered for an assessment")
	}
	if sg.in.Kind != "Support at Home assessment" || !sg.in.Form ||
		!strings.Contains(sg.in.Text, "Primary Contact Name: [CONTACT_1] (daughter)") || // a known contact, not a [FAMILY_n] guess
		!strings.Contains(sg.in.Text, "GP Name: Dr [CONTACT_2]") || strings.Contains(sg.in.Text, "Patel") || strings.Contains(sg.in.Text, "Susan") {
		t.Errorf("input %q kind %q", sg.in.Text, sg.in.Kind)
	}
	if c.Written != 1 || c.Dropped != 2 {
		t.Fatalf("counts %+v", c)
	}
	s := store.upserted[0]
	if s.SourceObject != "HCP_Assessment__c" || !s.SourceVersion.Equal(modified) || s.RunID != RunID(n.ID, completed.UTC().Format(versionLayout)) {
		t.Errorf("suggestion %+v", s)
	}

	// The same completion again (say after a restart): already handled, even
	// though LastModifiedDate has moved on since.
	n.LastModified = modified.Add(time.Hour)
	sg2 := &counting{Suggester: sg}
	p2 := &Processor{Store: store, Suggester: sg2, Log: quiet}
	if c, err := p2.Process(context.Background(), n, registrytest.Registry(registry.ModeShadow)); err != nil || c.AlreadyThere != 1 || sg2.calls != 0 {
		t.Errorf("rerun: %+v %v calls %d", c, err, sg2.calls)
	}
}

// A reassessment may propose clinical events, and the model is told when the
// previous assessment was.
func TestProcessReassessment(t *testing.T) {
	n := source.Record{Spec: source.AHAssessments, ID: "a0A000000000002AAA", ClientID: "001000000000001AAA",
		AuthorID: "005000000000001AAA", Date: "2026-11-30", Version: t0, LastModified: t0, Previous: "2026-08-14",
		ClientFirstName: "Edith", ClientLastName: "Carrow",
		Text: "Recent Falls Details: Fell getting up from her armchair last week. No injuries."}
	sg := &seeingInput{fixedSuggester: fixedSuggester{[]suggest.Proposal{
		{ActionType: "CLINICAL_EVENT", Evidence: "Recent Falls Details: Fell getting up from her armchair last week.",
			Rationale: "A fall.", Confidence: 0.9, Payload: map[string]any{"category": "Fall", "detail": "Fell from armchair."}},
	}}}
	store := &fakeStore{}
	p := &Processor{Store: store, Suggester: sg, Log: quiet}
	c, err := p.Process(context.Background(), n, registrytest.Registry(registry.ModeShadow))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sg.in.Types["CLINICAL_EVENT"]; !ok || sg.in.Previous != "2026-08-14" || sg.in.Date != "2026-11-30" {
		t.Errorf("types %v previous %q date %q", slices.Collect(maps.Keys(sg.in.Types)), sg.in.Previous, sg.in.Date)
	}
	if c.Written != 1 || store.upserted[0].ActionType != "CLINICAL_EVENT" {
		t.Errorf("counts %+v", c)
	}
}
