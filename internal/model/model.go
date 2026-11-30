// Package model is the suggester that asks a language model. It's provider
// neutral: a Client sends one request and returns JSON matching the schema.
// OpenRouter (openrouter.go) is wired in until a model hosted in Australia
// is chosen. The modeltest package has a fake for tests.
//
// What the model sees is built from the registry (see Schema and
// SystemPrompt), so it can only choose from the menu of action types and
// their active picklist values. Its output is untrusted: the pipeline maps
// it back from tokens and validates it before anything is written.
package model

import (
	"context"
	"fmt"
)

// Request is one call to the model. System and User hold health
// information (pseudonymised): never log them.
type Request struct {
	System    string
	User      string
	Schema    map[string]any // JSON Schema the output must match
	MaxTokens int
}

// Response is the model's output: JSON matching the request's schema.
// Output is health information: never log it.
type Response struct {
	Output                    []byte
	InputTokens, OutputTokens int
}

// Client sends requests to one model at one provider.
type Client interface {
	Complete(ctx context.Context, req Request) (Response, error)
	// Model names the model, as recorded on each suggestion (Model__c).
	Model() string
}

// Error is a failure reported by the provider. It carries the status and a
// short kind only: provider messages can quote the request.
type Error struct {
	Status    int    // HTTP status, if any
	Kind      string // e.g. rate_limit, overloaded, invalid_request
	Retryable bool   // rate limits, overload, server errors, timeouts
}

func (e *Error) Error() string { return fmt.Sprintf("model %d %s", e.Status, e.Kind) }

// Transient reports whether a retry may work, so the failure shouldn't count
// against the note (pipeline.Transient checks for this method).
func (e *Error) Transient() bool { return e.Retryable }

// RetryableStatus reports whether an HTTP status from a provider is worth
// retrying: rate limits, timeouts, overload and server errors.
func RetryableStatus(status int) bool {
	return status == 408 || status == 409 || status == 429 || status >= 500
}
