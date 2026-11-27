// Package pipeline turns new session notes into Suggestion__c records:
// poll, suggest, validate, upsert, supersede.
package pipeline

import (
	"context"
	"time"

	"octopus/internal/notes"
	"octopus/internal/registry"
)

// Suggestion__c.Status__c values Octopus sets.
const (
	StatusPending    = "Pending"
	StatusShadow     = "Shadow"
	StatusSuperseded = "Superseded"
)

// Suggestion is a Suggestion__c record to write.
type Suggestion struct {
	Key           string // Idempotency_Key__c
	Status        string
	ActionType    string
	ClientID      string
	AssignedTo    string
	SourceObject  string
	SourceID      string
	SourceVersion time.Time
	TargetID      string
	Payload       map[string]any
	Evidence      string
	Rationale     string
	Confidence    float64
	RunID         string
	Model         string
	PromptVersion string
}

// Existing is a Suggestion__c already in Salesforce for a source record.
// Evidence and Payload are health information: compare them, never log them.
type Existing struct {
	ID            string
	Key           string
	ActionType    string
	TargetID      string
	Status        string
	SourceVersion time.Time
	Evidence      string // Evidence_Quote__c
	Payload       string // Proposed_Payload__c, as stored (JSON)
}

// ContextRecord is one of the client's existing records, summarised for a
// suggester. Summary is health information: never log it.
type ContextRecord struct {
	ID      string
	Object  string
	Summary string
}

// Store is everything the pipeline reads from and writes to Salesforce.
type Store interface {
	// NotesAfter returns up to limit notes after the cursor and modified no
	// later than until, in (LastModifiedDate, Id) order.
	NotesAfter(ctx context.Context, after notes.Cursor, until time.Time, limit int) ([]notes.Note, error)
	// Registry loads the action types Octopus may propose. Problems describe
	// misconfigured entries (metadata only, safe to log).
	Registry(ctx context.Context) (reg registry.Registry, problems []string, err error)
	// StaffByUser maps each User Id to its active Staff__c record. Users with
	// no active Staff record, or more than one, are left out.
	StaffByUser(ctx context.Context, userIDs []string) (map[string]string, error)
	// ClientContext returns the client's current records a suggester should
	// know about (open risks, goals not yet achieved), newest first.
	ClientContext(ctx context.Context, clientID string) ([]ContextRecord, error)
	// Suggestions returns the suggestions already made for a source record.
	Suggestions(ctx context.Context, sourceID string) ([]Existing, error)
	// Upsert writes suggestions, matched on Idempotency_Key__c, all or none:
	// if any is rejected, none is written.
	Upsert(ctx context.Context, s []Suggestion) error
	// Supersede sets the given suggestions to Superseded, each on its own
	// (one rejected by the trigger guard doesn't stop the others).
	Supersede(ctx context.Context, ids []string) error
}
