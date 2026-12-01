package model

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"octopus/internal/registry"
	"octopus/internal/suggest"
)

// ErrBadOutput is returned when the model's output isn't the JSON the schema
// asked for. It's not transient (a retry counts against the note), and it
// says nothing about the output itself, which is health information.
var ErrBadOutput = errors.New("model output doesn't match the schema")

// Suggester asks a model for proposals. It implements suggest.Suggester.
type Suggester struct {
	Client    Client
	Timeout   time.Duration // per call; default 90s
	MaxTokens int           // default 16384 (reasoning models count their thinking in it)
}

var _ suggest.Suggester = (*Suggester)(nil)

// DefaultMaxTokens caps the model's output. The answer itself is a few
// hundred tokens, but reasoning models count their thinking towards it,
// and 4096 ran out on a short note.
const DefaultMaxTokens = 16384

func (s *Suggester) Model() string         { return s.Client.Model() }
func (s *Suggester) PromptVersion() string { return PromptVersion }

// Suggest builds the request from the registry and the pseudonymised input,
// calls the model, and turns its output into proposals. Proposals are not
// checked here (the pipeline does that), except that multi-select arrays are
// joined into Salesforce's "a;b" form.
func (s *Suggester) Suggest(ctx context.Context, in suggest.Input) ([]suggest.Proposal, error) {
	types := offered(in.Types, in.Context)
	if len(types) == 0 {
		return nil, nil
	}
	timeout, maxTokens := s.Timeout, s.MaxTokens
	if timeout == 0 {
		timeout = 90 * time.Second
	}
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := s.Client.Complete(ctx, Request{
		System:    SystemPrompt(types),
		User:      UserMessage(in),
		Schema:    Schema(types),
		MaxTokens: maxTokens,
	})
	if err != nil {
		return nil, err
	}
	return parse(resp.Output, in.Types)
}

type output struct {
	Suggestions []struct {
		ActionType string         `json:"actionType"`
		Target     string         `json:"target"`
		Evidence   string         `json:"evidence"`
		Rationale  string         `json:"rationale"`
		Confidence float64        `json:"confidence"`
		Payload    map[string]any `json:"payload"`
	} `json:"suggestions"`
}

func parse(raw []byte, types registry.Registry) ([]suggest.Proposal, error) {
	var out output
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, ErrBadOutput // json's message can quote the output
	}
	props := make([]suggest.Proposal, 0, len(out.Suggestions))
	for _, o := range out.Suggestions {
		payload := make(map[string]any, len(o.Payload))
		for k, v := range o.Payload {
			if v, ok := payloadValue(types[o.ActionType], k, v); ok {
				payload[k] = v
			}
		}
		props = append(props, suggest.Proposal{
			ActionType: o.ActionType,
			TargetID:   o.Target,
			Payload:    payload,
			Evidence:   o.Evidence,
			Rationale:  o.Rationale,
			Confidence: o.Confidence,
		})
	}
	return props, nil
}

// payloadValue turns a field from the model's output into a payload value,
// or reports false for an empty one (the model had nothing for it: see
// Schema). A checkbox or number asked for as text is turned back.
func payloadValue(t *registry.ActionType, key string, v any) (any, bool) {
	switch x := v.(type) {
	case nil:
		return nil, false
	case string:
		if strings.TrimSpace(x) == "" {
			return nil, false
		}
		if t != nil {
			switch t.Specs[key].Type {
			case "boolean":
				if b, err := strconv.ParseBool(x); err == nil {
					return b, true
				}
			case "int", "double", "currency", "percent":
				if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
					return f, true
				}
			}
		}
	case []any:
		if len(x) == 0 {
			return nil, false
		}
	}
	return joinMulti(t, key, v), true // anything else is for validation to judge
}

// joinMulti turns a multi-select array into "a;b". Anything else is left
// as it is for validation to judge.
func joinMulti(t *registry.ActionType, key string, v any) any {
	arr, ok := v.([]any)
	if !ok || t == nil || t.Specs[key].Type != "multipicklist" {
		return v
	}
	parts := make([]string, 0, len(arr))
	for _, x := range arr {
		s, ok := x.(string)
		if !ok {
			return v
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ";")
}
