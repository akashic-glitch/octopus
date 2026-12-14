package source

import (
	"testing"
	"time"
)

func TestCursorAfter(t *testing.T) {
	t0 := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)
	c := Cursor{Version: t0, ID: "a05"}
	for _, tc := range []struct {
		n    Record
		want bool
	}{
		{Record{ID: "a01", Version: t0.Add(time.Second)}, true},
		{Record{ID: "a09", Version: t0.Add(-time.Second)}, false},
		{Record{ID: "a06", Version: t0}, true},
		{Record{ID: "a05", Version: t0}, false},
		{Record{ID: "a04", Version: t0}, false},
	} {
		if got := c.After(tc.n); got != tc.want {
			t.Errorf("After(%+v) = %v", tc.n, got)
		}
	}
}

func TestLookup(t *testing.T) {
	for name, want := range map[string]string{"notes": "maica_cc__Participant_Note__c", " AH ": "Assessment__c",
		"hcp_assessment__c": "HCP_Assessment__c"} {
		if s, ok := Lookup(name); !ok || s.Object != want {
			t.Errorf("Lookup(%q) = %+v %v", name, s, ok)
		}
	}
	if _, ok := Lookup("Account"); ok {
		t.Error("Lookup(Account) found something")
	}
}
