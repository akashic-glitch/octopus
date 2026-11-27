// Package modeltest has a fake model client for tests.
package modeltest

import (
	"context"
	"encoding/json"

	"octopus/internal/model"
)

// Fake is a model.Client that records requests and answers with Respond.
type Fake struct {
	Respond  func(model.Request) (model.Response, error)
	Requests []model.Request
}

var _ model.Client = (*Fake)(nil)

func (f *Fake) Model() string { return "fake" }

func (f *Fake) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	f.Requests = append(f.Requests, req)
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	return f.Respond(req)
}

// Returns answers every request with the given output, marshalled to JSON.
func Returns(output any) func(model.Request) (model.Response, error) {
	return func(model.Request) (model.Response, error) {
		b, err := json.Marshal(output)
		return model.Response{Output: b}, err
	}
}

// Fails answers every request with err.
func Fails(err error) func(model.Request) (model.Response, error) {
	return func(model.Request) (model.Response, error) { return model.Response{}, err }
}
