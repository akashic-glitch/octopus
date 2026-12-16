// Package babyshark prepares call logs for Octopus: for each new Dialpad call
// log it gets the call's transcript from Dialpad, summarises and classifies
// it, and writes the result back to Salesforce (see "Baby Shark" in
// CLAUDE.md).
//
// Transcripts and summaries are health information: never log them. Logs
// carry record ids and counts only.
package babyshark

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"octopus/internal/babyshark/dialpad"
	"octopus/internal/text"
)

// Call is one Dialpad__Call_Log__c record. It holds ids and times only, so
// it can be kept in the state file.
type Call struct {
	LogID      string    `json:"logId"`    // the call log's Id
	CallID     string    `json:"callId"`   // Dialpad__CallId__c: Dialpad's call ID
	ParentID   string    `json:"parentId"` // Dialpad__ParentObjectId__c: an Account or Contact
	TaskID     string    `json:"taskId"`   // Dialpad__Linked_Task_ID__c: the Task the call is logged under
	OwnerID    string    `json:"ownerId"`
	TimeOfCall time.Time `json:"timeOfCall"`
	Seconds    int       `json:"seconds"` // Dialpad__CallDurationInSeconds__c
	Modstamp   time.Time `json:"modstamp"`
}

// Calls finds call logs worth summarising.
type Calls interface {
	// CallsSince returns the relevant call logs with a SystemModstamp after
	// since, in SystemModstamp order.
	CallsSince(ctx context.Context, since time.Time) ([]Call, error)
}

// Transcripts gets a call's transcript. It returns dialpad.ErrNoTranscript
// when there isn't one (yet).
type Transcripts interface {
	Transcript(ctx context.Context, callID string) (dialpad.Transcript, error)
}

// Name is a person's name from Salesforce. Health information: never log
// it.
type Name struct {
	First, Last string
	Full        string // for a record with no first and last name (a business Account)
}

// IsZero reports whether the name is empty.
func (n Name) IsZero() bool { return n == Name{} }

// Related is someone on the client's record: their GP, a contact, a
// relative. Note says who they are ("the client's GP"), from fixed values
// only (a picklist, a field's meaning), never free text, since it goes to
// the model as written.
type Related struct {
	Name Name
	Note string
}

// CallPeople are the people Salesforce ties to a call, whose names are
// replaced before the transcript goes to a model (tier 1 of the broader
// replacement, CLAUDE.md). Speakers come from the transcript itself.
type CallPeople struct {
	Client  Name      // the call log's parent record
	Owner   Name      // the call log's owner: the staff member whose call it was
	Related []Related // the GP, contacts and relatives on the client's record
}

// People finds the people tied to a call. A parent record it can't find,
// or of another kind, gives no client and no error.
type People interface {
	CallPeople(ctx context.Context, call Call) (CallPeople, error)
}

// Input is what a summariser sees. People and Transcript are health
// information.
type Input struct {
	Call       Call
	People     CallPeople
	Transcript dialpad.Transcript
}

// Summary is a summariser's output, with real names (any tokens a model
// saw are already replaced). Text and Excerpts are health information.
type Summary struct {
	Text           string
	Classification string // one of Classifications
	// Relevant is whether the call bears on the client's care: Octopus reads
	// only relevant calls (decision 2026-12-15 in CLAUDE.md). When in doubt,
	// relevant.
	Relevant bool
	// Excerpts are passages of the transcript that bear on care, each
	// copied word for word ("Speaker: words" lines, as Transcript.Text gives
	// them). A relevant call has at least one; one that isn't has none.
	Excerpts []string
}

// Summariser summarises and classifies a call.
type Summariser interface {
	Summarise(ctx context.Context, in Input) (Summary, error)
	Model() string         // what made the summary, as written with it
	PromptVersion() string // likewise
}

// Classifications is the fixed list a summary's classification comes from:
// the global value set Call_Classification in Salesforce, which must have
// the same values. A placeholder until the real list is agreed.
var Classifications = []string{"Clinical", "Scheduling", "Feedback", "Other"}

// MaxSummaryChars caps a summary: Call_Summary__c holds 32,768.
const MaxSummaryChars = 32000

// MaxExcerptChars caps the excerpts as written (ExcerptText):
// Call_Excerpts__c holds 131,072.
const MaxExcerptChars = 130000

// ErrBadSummary is returned for a summary that's empty, too long or has a
// classification not on the list. It says nothing about the summary itself.
var ErrBadSummary = errors.New("summary failed validation")

// Validate checks a summary before it's written.
func (s Summary) Validate() error {
	switch {
	case s.Text == "":
		return fmt.Errorf("%w: empty", ErrBadSummary)
	case len([]rune(s.Text)) > MaxSummaryChars:
		return fmt.Errorf("%w: too long", ErrBadSummary)
	case !slices.Contains(Classifications, s.Classification):
		return fmt.Errorf("%w: classification not on the list", ErrBadSummary)
	case s.Relevant && len(s.Excerpts) == 0:
		// Octopus would have nothing to read: a hidden call.
		return fmt.Errorf("%w: relevant but no excerpts", ErrBadSummary)
	case !s.Relevant && len(s.Excerpts) > 0:
		return fmt.Errorf("%w: excerpts from a call that isn't relevant", ErrBadSummary)
	case len([]rune(s.ExcerptText())) > MaxExcerptChars:
		return fmt.Errorf("%w: excerpts too long", ErrBadSummary)
	}
	for _, e := range s.Excerpts {
		if strings.TrimSpace(e) == "" || strings.Contains(e, "\n\n") {
			// A blank line separates excerpts in ExcerptText.
			return fmt.Errorf("%w: empty excerpt or one with a blank line", ErrBadSummary)
		}
	}
	return nil
}

// ExcerptText is the excerpts as written to Call_Excerpts__c: one per
// paragraph, a blank line between them.
func (s Summary) ExcerptText() string {
	return strings.Join(s.Excerpts, "\n\n")
}

// CheckExcerpts reports an error if any excerpt isn't in the transcript
// word for word (ignoring whitespace). The poller checks this whatever the
// summariser, so Octopus's evidence check against the excerpts is a check
// against what was said.
func (s Summary) CheckExcerpts(tr dialpad.Transcript) error {
	full := tr.Text()
	for _, e := range s.Excerpts {
		if !text.ContainsVerbatim(full, e) {
			return fmt.Errorf("%w: an excerpt isn't in the transcript", ErrBadSummary)
		}
	}
	return nil
}

// Result is a finished summary for one call, ready to write.
type Result struct {
	Call          Call
	Summary       Summary
	Model         string
	PromptVersion string
}

// Writer writes a result back to Salesforce. Writing the same call again
// replaces Baby Shark's own output and nothing else.
type Writer interface {
	Write(ctx context.Context, r Result) error
}
