package babyshark

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"octopus/internal/babyshark/dialpad"
	"octopus/internal/salesforce"
)

var t0 = time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)

type fakeCalls struct {
	calls  []Call
	asked  []time.Time
	failed error
}

func (f *fakeCalls) CallsSince(_ context.Context, since time.Time) ([]Call, error) {
	f.asked = append(f.asked, since)
	if f.failed != nil {
		return nil, f.failed
	}
	var out []Call
	for _, c := range f.calls {
		if c.Modstamp.After(since) {
			out = append(out, c)
		}
	}
	return out, nil
}

type fakeTranscripts struct {
	text  map[string]string // by call ID; missing = not ready
	err   map[string]error
	asked int
}

func (f *fakeTranscripts) Transcript(_ context.Context, callID string) (dialpad.Transcript, error) {
	f.asked++
	if err := f.err[callID]; err != nil {
		return dialpad.Transcript{}, err
	}
	s, ok := f.text[callID]
	if !ok {
		return dialpad.Transcript{}, dialpad.ErrNoTranscript
	}
	return dialpad.Transcript{Lines: []dialpad.Line{{Speaker: "Jo", Text: s}}}, nil
}

type fakeWriter struct{ written []Result }

func (f *fakeWriter) Write(_ context.Context, r Result) error {
	f.written = append(f.written, r)
	return nil
}

type memState struct {
	st    State
	saved bool
}

func (m *memState) Load() (State, bool, error) { return m.st, m.saved, nil }
func (m *memState) Save(s State) error         { m.st, m.saved = s, true; return nil }

type rig struct {
	p     *Poller
	calls *fakeCalls
	tr    *fakeTranscripts
	w     *fakeWriter
	state *memState
	now   time.Time
}

func newRig() *rig {
	r := &rig{calls: &fakeCalls{}, tr: &fakeTranscripts{text: map[string]string{}, err: map[string]error{}},
		w: &fakeWriter{}, state: &memState{}, now: t0}
	r.p = &Poller{Calls: r.calls, Transcripts: r.tr, Summariser: Dummy{}, Writer: r.w, State: r.state,
		Overlap: 15 * time.Minute, StartFrom: t0.Add(-time.Hour), RetryDelay: 5 * time.Minute,
		TranscriptWait: time.Hour, MaxAttempts: 2, Keep: 24 * time.Hour,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return r.now }}
	return r
}

func call(log, id string, mod time.Time) Call {
	return Call{LogID: log, CallID: id, ParentID: "001A", TaskID: "00TA", Seconds: 300, Modstamp: mod}
}

func (r *rig) cycle(t *testing.T) {
	t.Helper()
	if err := r.p.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReadyCallIsSummarisedOnce(t *testing.T) {
	r := newRig()
	r.calls.calls = []Call{call("a1", "1001", t0.Add(-30*time.Minute))}
	r.tr.text["1001"] = "I had a fall yesterday."
	r.cycle(t)
	if len(r.w.written) != 1 || r.w.written[0].Summary.Classification != "Clinical" || r.w.written[0].Model != "dummy" {
		t.Fatalf("written %+v", r.w.written)
	}
	if r.state.st.Calls["a1"].Status != Done || !r.state.st.Since.Equal(t0.Add(-30*time.Minute)) {
		t.Errorf("state %+v", r.state.st)
	}
	// The next cycle reads from Overlap before Since and sees the log again:
	// it isn't handled twice.
	r.now = t0.Add(2 * time.Minute)
	r.cycle(t)
	if len(r.w.written) != 1 || !r.calls.asked[1].Equal(t0.Add(-45*time.Minute)) {
		t.Errorf("written %d, asked %v", len(r.w.written), r.calls.asked)
	}
}

func TestWaitingForTranscriptDoesntHoldBackSince(t *testing.T) {
	r := newRig()
	r.calls.calls = []Call{call("a1", "1001", t0.Add(-50*time.Minute)), call("a2", "1002", t0.Add(-10*time.Minute))}
	r.tr.text["1002"] = "Can we book a visit?"
	r.cycle(t)
	if !r.state.st.Since.Equal(t0.Add(-10*time.Minute)) || r.state.st.Calls["a1"].Status != Pending || len(r.w.written) != 1 {
		t.Fatalf("state %+v, written %d", r.state.st, len(r.w.written))
	}
	// Not due yet: Dialpad isn't asked again.
	asked := r.tr.asked
	r.now = t0.Add(time.Minute)
	r.cycle(t)
	if r.tr.asked != asked {
		t.Error("asked again before RetryDelay")
	}
	// a1 has fallen out of the query window but is still pending; its
	// transcript arrives.
	r.tr.text["1001"] = "Just checking in."
	r.now = t0.Add(6 * time.Minute)
	r.cycle(t)
	if r.state.st.Calls["a1"].Status != Done || len(r.w.written) != 2 || r.w.written[1].Summary.Classification != "Other" {
		t.Errorf("a1 %+v", r.state.st.Calls["a1"])
	}
}

func TestNoTranscriptGivesUpAfterWait(t *testing.T) {
	r := newRig()
	r.calls.calls = []Call{call("a1", "1001", t0)}
	r.cycle(t)
	r.now = t0.Add(time.Hour)
	r.cycle(t)
	if cs := r.state.st.Calls["a1"]; cs.Status != Unavailable || len(r.w.written) != 0 {
		t.Errorf("a1 %+v", cs)
	}
	// Forgotten after Keep.
	r.now = t0.Add(26 * time.Hour)
	r.calls.calls = nil
	r.cycle(t)
	if _, ok := r.state.st.Calls["a1"]; ok {
		t.Error("finished call kept past Keep")
	}
}

func TestTransientErrorsDontCount(t *testing.T) {
	r := newRig()
	r.calls.calls = []Call{call("a1", "1001", t0), call("a2", "1002", t0.Add(time.Second))}
	r.tr.err["1001"] = &dialpad.Error{Status: 429, Retryable: true}
	if err := r.p.Cycle(context.Background()); err == nil {
		t.Fatal("want the cycle to report the error")
	}
	if cs := r.state.st.Calls["a1"]; cs.Status != Pending || cs.Attempts != 0 || r.tr.asked != 1 {
		t.Errorf("a1 %+v, asked %d (should stop after a transient error)", cs, r.tr.asked)
	}
	if r.p.Health().LastError != "call log a1: transcript: dialpad 429" || r.p.Health().Pending != 2 {
		t.Errorf("health %+v", r.p.Health())
	}
}

func TestRepeatedFailuresGiveUp(t *testing.T) {
	r := newRig()
	r.calls.calls = []Call{call("a1", "1001", t0)}
	r.tr.err["1001"] = &dialpad.Error{Status: 400}
	r.cycle(t)
	r.now = t0.Add(10 * time.Minute)
	r.cycle(t)
	if cs := r.state.st.Calls["a1"]; cs.Status != Failed || cs.Attempts != 2 {
		t.Errorf("a1 %+v", cs)
	}
}

func TestSummaryValidation(t *testing.T) {
	for _, s := range []Summary{
		{Text: "", Classification: "Other"},
		{Text: "x", Classification: "Gossip"},
		{Text: strings.Repeat("x", MaxSummaryChars+1), Classification: "Other"},
		{Text: "x", Classification: "Clinical", Relevant: true},
		{Text: "x", Classification: "Other", Excerpts: []string{"Jo: hi"}},
		{Text: "x", Classification: "Clinical", Relevant: true, Excerpts: []string{"Jo: hi\n\nMary: hello"}},
		{Text: "x", Classification: "Clinical", Relevant: true, Excerpts: []string{" "}},
		{Text: "x", Classification: "Clinical", Relevant: true, Excerpts: []string{strings.Repeat("x", MaxExcerptChars+1)}},
	} {
		if err := s.Validate(); !errors.Is(err, ErrBadSummary) {
			t.Errorf("%q/%s: %v", s.Text[:min(len(s.Text), 5)], s.Classification, err)
		}
	}
	if err := (Summary{Text: "ok", Classification: "Other"}).Validate(); err != nil {
		t.Error(err)
	}
	if err := (Summary{Text: "ok", Classification: "Clinical", Relevant: true, Excerpts: []string{"Jo: hi\nMary: hello"}}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestCheckExcerpts(t *testing.T) {
	tr := dialpad.Transcript{Lines: []dialpad.Line{{Speaker: "Jo", Text: "Did you fall?"}, {Speaker: "Mary", Text: "Yes, on Tuesday."}}}
	ok := Summary{Excerpts: []string{"Jo: Did you fall?\nMary:  Yes, on Tuesday.", "Yes, on"}}
	if err := ok.CheckExcerpts(tr); err != nil {
		t.Error(err)
	}
	bad := Summary{Excerpts: []string{"Mary: Yes, on Wednesday."}}
	if err := bad.CheckExcerpts(tr); !errors.Is(err, ErrBadSummary) {
		t.Errorf("paraphrase accepted: %v", err)
	}
}

// stubSummariser returns a fixed summary.
type stubSummariser struct{ s Summary }

func (f stubSummariser) Summarise(context.Context, Input) (Summary, error) { return f.s, nil }
func (stubSummariser) Model() string                                       { return "stub" }
func (stubSummariser) PromptVersion() string                               { return "stub-1" }

func TestExcerptNotInTranscriptIsntWritten(t *testing.T) {
	r := newRig()
	r.p.Summariser = stubSummariser{Summary{Text: "x", Classification: "Clinical", Relevant: true,
		Excerpts: []string{"Jo: something never said"}}}
	r.calls.calls = []Call{call("a1", "1", t0)}
	r.tr.text["1"] = "She fell."
	r.cycle(t)
	if len(r.w.written) != 0 {
		t.Errorf("wrote %d results", len(r.w.written))
	}
	if cs := r.state.st.Calls["a1"]; cs.Status != Pending || cs.Attempts != 1 {
		t.Errorf("state %+v", cs)
	}
}

func TestDummyClassifies(t *testing.T) {
	for text, want := range map[string]string{
		"Jo: She fell in the garden.":           "Clinical",
		"Jo: I want to complain about the bus.": "Feedback",
		"Jo: Can we reschedule Tuesday?":        "Scheduling",
		"Jo: Lovely weather.":                   "Other",
		"Jo: Falling behind on paperwork.":      "Other", // whole words only
	} {
		speaker, said, _ := strings.Cut(text, ": ")
		tr := dialpad.Transcript{Lines: []dialpad.Line{{Speaker: speaker, Text: said}}}
		s, _ := Dummy{}.Summarise(context.Background(), Input{Call: Call{Seconds: 90}, Transcript: tr})
		if s.Classification != want || s.Validate() != nil || s.CheckExcerpts(tr) != nil || strings.Contains(s.Text, "Jo") {
			t.Errorf("%q: %+v", text, s)
		}
		if s.Relevant != (want != "Other") {
			t.Errorf("%q: relevant %v", text, s.Relevant)
		}
	}
}

type staticTokens struct{}

func (staticTokens) AccessToken() string                     { return "t" }
func (staticTokens) Refresh(context.Context) (string, error) { return "t", nil }

func TestCallsSince(t *testing.T) {
	var soql string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		soql = r.URL.Query().Get("q")
		w.Write([]byte(`{"done":true,"records":[{"Id":"a1","SystemModstamp":"2026-12-14T01:02:03.000+0000",
		  "Dialpad__CallId__c":"1001","Dialpad__ParentObjectId__c":"001A","Dialpad__Linked_Task_ID__c":"00TA",
		  "OwnerId":"005A","Dialpad__Time_of_Call__c":"2026-12-14T00:50:00.000+0000","Dialpad__CallDurationInSeconds__c":125}]}`))
	}))
	defer srv.Close()
	s := &SalesforceCalls{Client: &salesforce.Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: staticTokens{}}}
	got, err := s.CallsSince(context.Background(), t0.Add(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"WHERE SystemModstamp > 2026-12-14T01:00:00Z", "NOT Dialpad__Subject__c LIKE '%Missed%'",
		"Dialpad__CallDurationInSeconds__c >= 60", "Call_Summarised_At__c = null", "ORDER BY SystemModstamp, Id"} {
		if !strings.Contains(soql, want) {
			t.Errorf("soql lacks %q:\n%s", want, soql)
		}
	}
	want := Call{LogID: "a1", CallID: "1001", ParentID: "001A", TaskID: "00TA", OwnerID: "005A",
		TimeOfCall: time.Date(2026, 12, 14, 0, 50, 0, 0, time.UTC), Seconds: 125, Modstamp: time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)}
	if len(got) != 1 || !got[0].Modstamp.Equal(want.Modstamp) || !got[0].TimeOfCall.Equal(want.TimeOfCall) ||
		got[0].CallID != want.CallID || got[0].TaskID != want.TaskID || got[0].Seconds != 125 {
		t.Errorf("got %+v", got)
	}
}
