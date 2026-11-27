package salesforce

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeTokens struct {
	token     string
	refreshed int
}

func (f *fakeTokens) AccessToken() string { return f.token }
func (f *fakeTokens) Refresh(context.Context) (string, error) {
	f.refreshed++
	f.token = "fresh"
	return f.token, nil
}

func TestQueryRefreshesAndPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fresh" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`[{"errorCode":"INVALID_SESSION_ID","message":"expired"}]`))
			return
		}
		switch r.URL.Path {
		case "/services/data/v64.0/query":
			if got := r.URL.Query().Get("q"); got != "SELECT Id FROM Account" {
				t.Errorf("q = %q", got)
			}
			w.Write([]byte(`{"done":false,"nextRecordsUrl":"/services/data/v64.0/query/01g-2000","records":[{"Id":"a"}]}`))
		case "/services/data/v64.0/query/01g-2000":
			w.Write([]byte(`{"done":true,"records":[{"Id":"b"}]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	tokens := &fakeTokens{token: "stale"}
	c := &Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: tokens}
	recs, err := Query[struct{ Id string }](context.Background(), c, "SELECT Id FROM Account")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Id != "a" || recs[1].Id != "b" {
		t.Errorf("records = %+v", recs)
	}
	if tokens.refreshed != 1 {
		t.Errorf("refreshed %d times, want 1", tokens.refreshed)
	}
}

func TestAPIErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`[{"errorCode":"UNABLE_TO_LOCK_ROW","message":"locked"}]`))
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: &fakeTokens{token: "fresh"}}
	err := c.Do(context.Background(), http.MethodPatch, "/sobjects/Account/x", map[string]any{}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "UNABLE_TO_LOCK_ROW" || ae.Status != 400 {
		t.Fatalf("err = %v", err)
	}
	if !IsTransient(err) {
		t.Error("locked row should be transient")
	}
	if IsTransient(&APIError{Status: 404, Code: "NOT_FOUND"}) {
		t.Error("not found should not be transient")
	}
}

func TestQuote(t *testing.T) {
	if got := Quote(`O'Brien \ x`); got != `'O\'Brien \\ x'` {
		t.Errorf("Quote = %s", got)
	}
	if got := QuoteLike(`50%_a'`); got != `'%50\%\_a\'%'` {
		t.Errorf("QuoteLike = %s", got)
	}
}
