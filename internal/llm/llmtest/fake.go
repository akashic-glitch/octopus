// Package llmtest has a fake model client for tests.
package llmtest

import (
	"context"
	"encoding/json"

	"octopus/internal/llm"
)

// Fake is a llm.Client that records requests and answers with Respond.
type Fake struct {
	Respond  func(llm.Request) (llm.Response, error)
	Requests []llm.Request
}

var _ llm.Client = (*Fake)(nil)

func (f *Fake) Model() string { return "fake" }

func (f *Fake) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	f.Requests = append(f.Requests, req)
	if err := ctx.Err(); err != nil {
		return llm.Response{}, err
	}
	return f.Respond(req)
}

// Returns answers every request with the given output, marshalled to JSON.
func Returns(output any) func(llm.Request) (llm.Response, error) {
	return func(llm.Request) (llm.Response, error) {
		b, err := json.Marshal(output)
		return llm.Response{Output: b}, err
	}
}

// Fails answers every request with err.
func Fails(err error) func(llm.Request) (llm.Response, error) {
	return func(llm.Request) (llm.Response, error) { return llm.Response{}, err }
}
