package babyshark

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"octopus/internal/babyshark/dialpad"
)

// Dummy is a rules-based stand-in for the model summariser, so the
// pipeline works end to end before a model is involved. Its "summary" says
// only how long the call and transcript were; it classifies by keywords,
// calls anything but Other relevant, and takes the first line of a relevant
// call as its excerpt.
type Dummy struct{}

var _ Summariser = Dummy{}

func (Dummy) Model() string         { return "dummy" }
func (Dummy) PromptVersion() string { return "dummy-1" }

// dummyRules are checked in order; the first with a matching word wins.
var dummyRules = []struct {
	class string
	words []string
}{
	{"Clinical", []string{"fall", "fell", "fallen", "hospital", "pain", "medication", "medications", "doctor", "gp", "wound", "ambulance"}},
	{"Feedback", []string{"complain", "complaint", "unhappy", "disappointed", "thank", "thanks"}},
	{"Scheduling", []string{"appointment", "reschedule", "cancel", "booking", "book", "roster", "tomorrow", "visit"}},
}

func (Dummy) Summarise(_ context.Context, in Input) (Summary, error) {
	lines := len(in.Transcript.Lines)
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(in.Transcript.Text()), func(r rune) bool {
		return !(r >= 'a' && r <= 'z')
	}) {
		words[w] = true
	}
	class := "Other"
rules:
	for _, r := range dummyRules {
		for _, w := range r.words {
			if words[w] {
				class = r.class
				break rules
			}
		}
	}
	s := Summary{
		Text:           fmt.Sprintf("Dummy summary for testing, not a real summary: a %d-minute call, %d transcript lines.", (in.Call.Seconds+30)/60, lines),
		Classification: class,
		Relevant:       class != "Other",
	}
	if s.Relevant && lines > 0 {
		first := dialpad.Transcript{Lines: in.Transcript.Lines[:1]}
		s.Excerpts = []string{first.Text()}
	}
	return s, nil
}

// DryRun is a Writer that writes nothing and logs ids only (WRITER=dry-run),
// for trying Baby Shark against an org without changing it.
type DryRun struct {
	Log *slog.Logger
}

var _ Writer = DryRun{}

func (d DryRun) Write(_ context.Context, r Result) error {
	d.Log.Info("dry run: would write summary", "call_log_id", r.Call.LogID, "task_id", r.Call.TaskID,
		"summary_chars", len([]rune(r.Summary.Text)), "relevant", r.Summary.Relevant,
		"excerpts", len(r.Summary.Excerpts), "model", r.Model)
	return nil
}
