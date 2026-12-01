package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// OpenRouter is a Client for OpenRouter's Responses API, used until a model
// hosted in Australia is chosen. OpenRouter has no Australian region, so
// notes reach it with only pseudonymisation (see internal/pseudo, which is
// partial) and zero retention as protection.
//
// Every request asks for zero data retention, no provider data collection,
// and only providers that support every parameter sent (so structured
// output is enforced, not ignored). Nothing is stored at OpenRouter
// (store: false).
type OpenRouter struct {
	HTTP      *http.Client
	BaseURL   string   // default https://openrouter.ai/api/v1
	APIKey    string   // never logged
	ModelName string   // a pinned slug, e.g. anthropic/claude-sonnet-5.5
	Providers []string // optional: only these providers (provider.only)
	// ReasoningEffort is sent as reasoning.effort (e.g. low, medium, high)
	// when set; otherwise the model's default applies, which for some is
	// long enough to time out.
	ReasoningEffort string
}

var _ Client = (*OpenRouter)(nil)

func (o *OpenRouter) Model() string { return "openrouter:" + o.ModelName }

// maxResponseBytes caps what's read from a response.
const maxResponseBytes = 4 << 20

func (o *OpenRouter) Complete(ctx context.Context, req Request) (Response, error) {
	body, err := json.Marshal(o.body(req))
	if err != nil {
		return Response{}, errors.New("openrouter: can't encode request")
	}
	base := o.BaseURL
	if base == "" {
		base = "https://openrouter.ai/api/v1"
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/responses", bytes.NewReader(body))
	if err != nil {
		return Response{}, errors.New("openrouter: bad base URL")
	}
	hr.Header.Set("Authorization", "Bearer "+o.APIKey)
	hr.Header.Set("Content-Type", "application/json")
	// No HTTP-Referer or X-OpenRouter-Title: they only feed OpenRouter's
	// public rankings, and would name us to a third party.

	hc := o.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(hr)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, &Error{Kind: "transport", Retryable: true}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		if ctx.Err() != nil { // the deadline passed while the model was still answering
			return Response{}, ctx.Err()
		}
		return Response{}, &Error{Status: resp.StatusCode, Kind: "read_body", Retryable: true}
	}
	return parseResponse(resp.StatusCode, raw)
}

func (o *OpenRouter) body(req Request) map[string]any {
	provider := map[string]any{
		"zdr":                true,
		"data_collection":    "deny",
		"require_parameters": true,
	}
	if len(o.Providers) > 0 {
		provider["only"] = o.Providers
	}
	b := map[string]any{
		"model":        o.ModelName,
		"instructions": req.System,
		"input": []any{map[string]any{
			"type": "message", "role": "user", "content": req.User,
		}},
		"text": map[string]any{"format": map[string]any{
			"type": "json_schema", "name": "suggestions", "strict": true, "schema": req.Schema,
		}},
		"store":    false,
		"provider": provider,
	}
	if req.MaxTokens > 0 {
		b["max_output_tokens"] = req.MaxTokens
	}
	if o.ReasoningEffort != "" {
		b["reasoning"] = map[string]any{"effort": o.ReasoningEffort}
	}
	return b
}

type orResponse struct {
	Status string          `json:"status"`
	Error  json.RawMessage `json:"error"`
	// ErrorType is OpenRouter's canonical error type, e.g. "authentication".
	ErrorType         string `json:"error_type"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// parseResponse turns an OpenRouter reply into a Response or an *Error.
// Errors carry the status and a short code only: OpenRouter's and the
// upstream provider's messages can quote the request.
func parseResponse(status int, raw []byte) (Response, error) {
	var r orResponse
	jsonErr := json.Unmarshal(raw, &r)
	if status != http.StatusOK {
		return Response{}, &Error{Status: status, Kind: errorKind(r, status), Retryable: RetryableStatus(status)}
	}
	if jsonErr != nil {
		return Response{}, &Error{Status: status, Kind: "bad_response", Retryable: true}
	}
	// A 200 can still carry a failure from the upstream provider.
	if hasError(r.Error) || r.Status == "failed" {
		return Response{}, &Error{Status: status, Kind: errorKind(r, status), Retryable: true}
	}
	if r.Status == "incomplete" {
		kind := "incomplete"
		if r.IncompleteDetails != nil && safeCode.MatchString(r.IncompleteDetails.Reason) {
			kind += ":" + r.IncompleteDetails.Reason // e.g. max_output_tokens
		}
		return Response{}, &Error{Status: status, Kind: kind}
	}
	var text strings.Builder
	for _, item := range r.Output {
		if item.Type != "message" {
			continue // reasoning and the like
		}
		for _, c := range item.Content {
			switch c.Type {
			case "output_text":
				text.WriteString(c.Text)
			case "refusal":
				return Response{}, &Error{Status: status, Kind: "refusal"}
			}
		}
	}
	if text.Len() == 0 {
		return Response{}, ErrBadOutput
	}
	return Response{
		Output:       []byte(text.String()),
		InputTokens:  r.Usage.InputTokens,
		OutputTokens: r.Usage.OutputTokens,
	}, nil
}

func hasError(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

// safeCode is what an error code must look like to be logged: a short
// identifier, never free text.
var safeCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// errorKind picks a loggable code: error.code if it's a short identifier
// (OpenRouter sends either a string or the HTTP status as a number), else
// error_type, else "http_<status>".
func errorKind(r orResponse, status int) string {
	var e struct {
		Code json.RawMessage `json:"code"`
	}
	if hasError(r.Error) && json.Unmarshal(r.Error, &e) == nil {
		var s string
		if json.Unmarshal(e.Code, &s) == nil && safeCode.MatchString(s) {
			return s
		}
	}
	if safeCode.MatchString(r.ErrorType) {
		return r.ErrorType
	}
	return "http_" + strconv.Itoa(status)
}
