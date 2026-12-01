package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(t *testing.T, status int, body string, seen *map[string]any) *OpenRouter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/responses" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("request %s auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if r.Header.Get("HTTP-Referer") != "" || r.Header.Get("X-OpenRouter-Title") != "" {
			t.Error("sent ranking headers")
		}
		if seen != nil {
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, seen); err != nil {
				t.Error(err)
			}
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &OpenRouter{HTTP: srv.Client(), BaseURL: srv.URL + "/api/v1", APIKey: "key", ModelName: "vendor/model-1"}
}

const okBody = `{"status":"completed","output":[
	{"type":"reasoning","summary":[]},
	{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{\"suggestions\":"},{"type":"output_text","text":"[]}"}]}],
	"usage":{"input_tokens":120,"output_tokens":7},"error":null}`

func TestOpenRouterRequestAndOutput(t *testing.T) {
	var seen map[string]any
	o := serve(t, 200, okBody, &seen)
	o.Providers = []string{"amazon-bedrock"}
	schema := map[string]any{"type": "object"}
	resp, err := o.Complete(context.Background(), Request{System: "sys", User: "note", Schema: schema, MaxTokens: 500})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Output) != `{"suggestions":[]}` || resp.InputTokens != 120 || resp.OutputTokens != 7 {
		t.Errorf("response %+v %s", resp, resp.Output)
	}
	if seen["model"] != "vendor/model-1" || seen["instructions"] != "sys" || seen["store"] != false ||
		seen["max_output_tokens"] != float64(500) {
		t.Errorf("body %v", seen)
	}
	input := seen["input"].([]any)[0].(map[string]any)
	if input["role"] != "user" || input["content"] != "note" {
		t.Errorf("input %v", input)
	}
	format := seen["text"].(map[string]any)["format"].(map[string]any)
	if format["type"] != "json_schema" || format["strict"] != true || format["schema"].(map[string]any)["type"] != "object" {
		t.Errorf("format %v", format)
	}
	p := seen["provider"].(map[string]any)
	if p["zdr"] != true || p["data_collection"] != "deny" || p["require_parameters"] != true ||
		p["only"].([]any)[0] != "amazon-bedrock" {
		t.Errorf("provider %v", p)
	}
	if _, ok := seen["reasoning"]; ok {
		t.Errorf("reasoning sent unasked: %v", seen["reasoning"])
	}
	o.ReasoningEffort = "low"
	if _, err := o.Complete(context.Background(), Request{System: "sys", User: "note", Schema: schema}); err != nil {
		t.Fatal(err)
	}
	if r, _ := seen["reasoning"].(map[string]any); r["effort"] != "low" {
		t.Errorf("reasoning %v", seen["reasoning"])
	}
	if o.Model() != "openrouter:vendor/model-1" {
		t.Errorf("model %q", o.Model())
	}
}

func TestOpenRouterErrors(t *testing.T) {
	const secret = "the note said Mrs Smith fell"
	cases := []struct {
		name      string
		status    int
		body      string
		kind      string
		retryable bool
	}{
		{"rate limit", 429, `{"error":{"code":"rate_limit_exceeded","message":"` + secret + `"}}`, "rate_limit_exceeded", true},
		{"numeric code", 401, `{"error":{"code":401,"message":"` + secret + `"},"error_type":"authentication"}`, "authentication", true},
		{"no credit", 402, `{"error":{"code":402,"message":"` + secret + `"}}`, "http_402", true},
		{"no endpoints", 404, `{"error":{"code":404,"message":"` + secret + `"}}`, "http_404", true},
		{"free-text code", 400, `{"error":{"code":"` + secret + `"}}`, "http_400", false},
		{"not json", 502, `<html>` + secret, "http_502", true},
		{"failed in a 200", 200, `{"status":"failed","error":{"code":"server_error","message":"` + secret + `"}}`, "server_error", true},
		{"incomplete", 200, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`, "incomplete:max_output_tokens", false},
		{"refusal", 200, `{"status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"` + secret + `"}]}]}`, "refusal", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := serve(t, c.status, c.body, nil).Complete(context.Background(), Request{})
			var me *Error
			if !errors.As(err, &me) {
				t.Fatalf("error %v", err)
			}
			if me.Kind != c.kind || me.Retryable != c.retryable || me.Status != c.status {
				t.Errorf("got %+v", me)
			}
			if strings.Contains(err.Error(), "Smith") {
				t.Errorf("error quotes the response: %v", err)
			}
		})
	}
}

func TestOpenRouterEmptyOutput(t *testing.T) {
	_, err := serve(t, 200, `{"status":"completed","output":[]}`, nil).Complete(context.Background(), Request{})
	if !errors.Is(err, ErrBadOutput) {
		t.Errorf("error %v", err)
	}
}
