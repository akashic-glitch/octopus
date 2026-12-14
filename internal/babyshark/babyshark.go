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
	"time"

	"octopus/internal/babyshark/dialpad"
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

// Input is what a summariser sees. Transcript is health information.
type Input struct {
	Call       Call
	Transcript string // "Speaker: words", one spoken line per line
}

// Summary is a summariser's output. Text is health information.
type Summary struct {
	Text           string
	Classification string // one of Classifications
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
