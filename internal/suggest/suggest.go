// Package suggest decides which registry action types a note implies. The
// Suggester interface is what the pipeline calls. The rules-based dummy lets
// the pipeline run end to end before any model is involved.
package suggest

import (
	"context"

	"octopus/internal/registry"
)

// Input is what a suggester sees for one note. It's pseudonymised: people's
// names and identifiers are tokens ([CLIENT] is the client, [STAFF_1] the
// note's author, [FAMILY_n] family, [ID_n] numbers and emails). It's still
// health information.
type Input struct {
	Text string
	// Kind is what the source record is, e.g. "session note" or "allied
	// health assessment". Form records are "Label: value" fields separated
	// by blank lines, and evidence must come from within one field.
	Kind string
	Form bool
	// Previous is the date of the client's previous assessment of the same
	// kind, when the record is a reassessment.
	Previous string
	// Date is the record's own date (yyyy-mm-dd), so a suggester can date
	// an event the record gives as "on Tuesday".
	Date  string
	Types registry.Registry // only the types Octopus may propose (Shadow or Live)
	// Context is the client's existing records, so a suggester can propose
	// updates to them and avoid proposing what's already recorded. Empty
	// unless the pipeline is set to load it.
	Context []Record
}

// Record is one of the client's existing records. It's known by a handle,
// never its Salesforce Id.
type Record struct {
	Handle  string // e.g. R1: what an Update proposal gives as its TargetID
	Object  string // e.g. Risk__c
	Summary string // e.g. "Category: Falls; Status: Current" (pseudonymised)
}

// Proposal is one suggested action, before validation.
type Proposal struct {
	ActionType string
	TargetID   string // only for Update types: a Record handle
	Payload    map[string]any
	Evidence   string // must appear verbatim in Input.Text
	Rationale  string
	Confidence float64
}

// Suggester proposes actions for a note.
type Suggester interface {
	Suggest(ctx context.Context, in Input) ([]Proposal, error)
	// Model and PromptVersion are recorded on each suggestion, so results
	// from different versions can be compared.
	Model() string
	PromptVersion() string
}
