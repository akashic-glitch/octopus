// Package model is Octopus's suggester that asks a language model, through
// an llm.Client.
//
// What the model sees is built from the registry (see Schema and
// SystemPrompt), so it can only choose from the menu of action types and
// their active picklist values. Its output is untrusted: the pipeline maps
// it back from tokens and validates it before anything is written.
package model

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"octopus/internal/llm"
	"octopus/internal/registry"
	"octopus/internal/suggest"
)

// ErrBadOutput is llm.ErrBadOutput: the model's output isn't the JSON the
// schema asked for.
var ErrBadOutput = llm.ErrBadOutput

// Suggester asks a model for proposals. It implements suggest.Suggester.
type Suggester struct {
	Client    llm.Client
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
	resp, err := s.Client.Complete(ctx, llm.Request{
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
		ActionType string  `json:"actionType"`
		Target     string  `json:"target"`
		Evidence   string  `json:"evidence"`
		Rationale  string  `json:"rationale"`
		Confidence float64 `json:"confidence"`
		Payload    []struct {
			Field string `json:"field"`
			Value string `json:"value"`
		} `json:"payload"`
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
		for _, f := range o.Payload {
			v, ok := payloadValue(types[o.ActionType], f.Field, f.Value)
			if !ok {
				continue
			}
			if prev, seen := payload[f.Field]; seen && prev != v {
				// Two values for one field: the key below isn't in the
				// field map, so validation drops the proposal.
				payload[f.Field+" (given twice)"] = true
				continue
			}
			payload[f.Field] = v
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

// payloadValue turns a value from the model's output into a payload value,
// or reports false for an empty one. Every value is text: a checkbox or
// number is turned back, and multi-select values ("a; b") are joined with
// ";" as Salesforce stores them. Anything else is for validation to judge.
func payloadValue(t *registry.ActionType, key, v string) (any, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, false
	}
	if t == nil {
		return v, true
	}
	switch t.Specs[key].Type {
	case "boolean":
		if b, err := strconv.ParseBool(v); err == nil {
			return b, true
		}
	case "int", "double", "currency", "percent":
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f, true
		}
	case "multipicklist":
		var parts []string
		for _, p := range strings.Split(v, ";") {
			if p = strings.TrimSpace(p); p != "" {
				parts = append(parts, p)
			}
		}
		return strings.Join(parts, ";"), true
	}
	return v, true
}
