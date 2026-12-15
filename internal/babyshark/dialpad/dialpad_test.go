package dialpad

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"octopus/internal/safeerr"
)

func serve(t *testing.T, status int, body string, seen *http.Request) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			*seen = *r.Clone(context.Background())
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Client{HTTP: srv.Client(), BaseURL: srv.URL, APIKey: "key"}
}

func TestTranscript(t *testing.T) {
	var req http.Request
	c := serve(t, 200, `{"call_id":"1001","lines":[
	  {"content":"Hello,  this is\nJo.","name":"Jo Bloggs","time":"2018-05-08T21:33:19.300000","type":"transcript","user_id":1},
	  {"content":"Fall mentioned","name":"","type":"moment"},
	  {"content":"Hi Jo.","name":"Mary Smith","type":"transcript","contact_id":"ag5","user_id":null},
	  {"content":"  ","name":"Mary Smith","type":"transcript"},
	  {"content":null,"type":"transcript"}]}`, &req)
	tr, err := c.Transcript(context.Background(), "1001")
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.Path != "/api/v2/transcripts/1001" || req.Header.Get("Authorization") != "Bearer key" {
		t.Errorf("request %s %v", req.URL.Path, req.Header)
	}
	if want := "Jo Bloggs: Hello, this is Jo.\nMary Smith: Hi Jo."; tr.Text() != want {
		t.Errorf("text %q", tr.Text())
	}
	if !tr.Lines[0].Staff || tr.Lines[1].Staff {
		t.Errorf("staff flags %v %v: want a user_id to mark staff", tr.Lines[0].Staff, tr.Lines[1].Staff)
	}
}

func TestNoTranscript(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{404, `{"error":"not found"}`},
		{200, `{"call_id":"1001","lines":null}`},
		{200, `{"call_id":"1001","lines":[{"content":"Fall mentioned","type":"moment"}]}`},
	} {
		_, err := serve(t, tc.status, tc.body, nil).Transcript(context.Background(), "1001")
		if !errors.Is(err, ErrNoTranscript) {
			t.Errorf("%d %s: %v", tc.status, tc.body, err)
		}
	}
}

func TestErrors(t *testing.T) {
	for status, transient := range map[int]bool{429: true, 503: true, 401: true, 400: false} {
		_, err := serve(t, status, `{"error":"Mary Smith said"}`, nil).Transcript(context.Background(), "1001")
		var de *Error
		if !errors.As(err, &de) || safeerr.Transient(err) != transient || strings.Contains(safeerr.Describe(err), "Mary") {
			t.Errorf("%d: %v transient=%v", status, err, safeerr.Transient(err))
		}
	}
	_, err := serve(t, 200, `{"lines":[{"content":"Mary Smith`, nil).Transcript(context.Background(), "1001")
	if err == nil || strings.Contains(err.Error(), "Mary") || safeerr.Transient(err) {
		t.Errorf("bad JSON: %v", err)
	}
	if _, err := (&Client{}).Transcript(context.Background(), "../call/1"); err == nil {
		t.Error("accepted a call ID that isn't numeric")
	}
}
