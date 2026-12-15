package babyshark

import (
	"context"
	"errors"
	"net/url"
	"time"

	"octopus/internal/salesforce"
)

// Baby Shark's own fields on Dialpad__Call_Log__c: the only fields it
// writes. A person's fields, the Task and Dialpad's own fields are never
// touched (see "Where Baby Shark writes" in CLAUDE.md).
const (
	fieldSummary       = "Call_Summary__c"
	fieldClass         = "Call_Classification__c"
	fieldModel         = "Call_Summary_Model__c"
	fieldPromptVersion = "Call_Summary_Prompt_Version__c"
	fieldSummarisedAt  = "Call_Summarised_At__c" // set means done; the call query skips such logs
	fieldRelevant      = "Call_Relevant__c"      // Octopus reads only relevant calls
	fieldExcerpts      = "Call_Excerpts__c"      // what Octopus reads, and checks evidence against
)

// Field lengths in Salesforce: model and prompt version are ours, so an
// over-long one is a bug, not something to cut short.
const (
	maxModelChars         = 255
	maxPromptVersionChars = 64
)

// SalesforceWriter writes a result to its call log's Baby Shark fields with
// one update. Writing the same call again replaces those fields and nothing
// else.
type SalesforceWriter struct {
	Client *salesforce.Client
	Now    func() time.Time
}

var _ Writer = (*SalesforceWriter)(nil)

func (w *SalesforceWriter) Write(ctx context.Context, r Result) error {
	if err := r.Summary.Validate(); err != nil {
		return err
	}
	switch {
	case r.Call.LogID == "":
		return errors.New("write: no call log id")
	case r.Model == "" || len([]rune(r.Model)) > maxModelChars:
		return errors.New("write: model name empty or too long")
	case len([]rune(r.PromptVersion)) > maxPromptVersionChars:
		return errors.New("write: prompt version too long")
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	var excerpts any // null clears an earlier run's excerpts
	if t := r.Summary.ExcerptText(); t != "" {
		excerpts = t
	}
	body := map[string]any{
		fieldRelevant:      r.Summary.Relevant,
		fieldExcerpts:      excerpts,
		fieldSummary:       r.Summary.Text,
		fieldClass:         r.Summary.Classification,
		fieldModel:         r.Model,
		fieldPromptVersion: r.PromptVersion,
		fieldSummarisedAt:  now().UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	// A failure comes back as a salesforce.APIError, which safeerr reduces
	// to status and code for logs: its message could echo the summary.
	return w.Client.Do(ctx, "PATCH", "/sobjects/Dialpad__Call_Log__c/"+url.PathEscape(r.Call.LogID), body, nil)
}
