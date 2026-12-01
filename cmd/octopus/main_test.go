package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"octopus/internal/pipeline"
)

func TestHealth(t *testing.T) {
	p := pipeline.Pollers{&pipeline.Poller{}, &pipeline.Poller{}}
	get := func(started time.Time) int {
		rec := httptest.NewRecorder()
		healthHandler(p, time.Minute, started).ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
		return rec.Code
	}
	if code := get(time.Now()); code != http.StatusOK {
		t.Errorf("during start-up: %d", code)
	}
	if code := get(time.Now().Add(-time.Hour)); code != http.StatusServiceUnavailable {
		t.Errorf("no successful poll for an hour: %d", code)
	}
}
