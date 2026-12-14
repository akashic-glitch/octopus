// Package llm sends one request to a language model and returns JSON
// matching the request's schema. It's provider neutral: OpenRouter
// (openrouter.go) is wired in until a model hosted in Australia is chosen.
// The llmtest package has a fake for tests. Octopus (internal/model) and
// Baby Shark both use it.
//
// Requests and responses carry health information: never log them.
package llm

import (
	"context"
	"errors"
	"fmt"
)

// ErrBadOutput is returned when the model's output isn't the JSON the schema
// asked for. It's not transient (a retry counts against the record), and it
// says nothing about the output itself, which is health information.
var ErrBadOutput = errors.New("model output doesn't match the schema")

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
// retrying: rate limits, timeouts, overload and server errors, and also
// problems with our account rather than the note: a bad or denied key (401,
// 403), no credit (402), or no model or endpoint matching our settings (404).
// Those don't clear up by themselves, but they mustn't count against the
// note: a skipped note is a hidden suggestion. Octopus keeps retrying the
// same note, and the health check fails, until someone fixes the account.
func RetryableStatus(status int) bool {
	switch status {
	case 401, 402, 403, 404, 408, 409, 429:
		return true
	}
	return status >= 500
}
