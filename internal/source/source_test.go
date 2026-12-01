package source

import (
	"testing"
	"time"
)

func TestPlainText(t *testing.T) {
	rich := `<p>Visited&nbsp;Mum at   home.</p><p>She <b>fell</b> in the<br>bathroom &amp; hurt her wrist.</p>` +
		`<script>alert(1)</script><ul><li>Call GP</li><li></li></ul>`
	want := "Visited Mum at home.\nShe fell in the\nbathroom & hurt her wrist.\nCall GP"
	if got := PlainText(rich); got != want {
		t.Errorf("PlainText =\n%q\nwant\n%q", got, want)
	}
	if got := PlainText(""); got != "" {
		t.Errorf("empty: %q", got)
	}
}

func TestContainsVerbatim(t *testing.T) {
	text := "She fell in the\nbathroom & hurt her wrist."
	for quote, want := range map[string]bool{
		"fell in the bathroom":    true, // line break in the note
		"  hurt  her wrist. ":     true,
		"fell in the kitchen":     false,
		"She Fell":                false, // case matters
		"":                        false,
		"bathroom &amp; hurt her": false,
	} {
		if got := ContainsVerbatim(text, quote); got != want {
			t.Errorf("ContainsVerbatim(%q) = %v", quote, got)
		}
	}
}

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

func TestWithinOneField(t *testing.T) {
	text := "Recent Falls Details: Fell twice\nin the garden.\n\nLives Alone: Yes"
	for quote, want := range map[string]bool{
		"Recent Falls Details: Fell twice in the garden.": true, // line break inside a field
		"in the garden.":                  true,
		"in the garden. Lives Alone: Yes": false, // runs into the next field
		"Lives Alone: Yes":                true,
		"Lives Alone: No":                 false,
	} {
		if got := WithinOneField(text, quote); got != want {
			t.Errorf("WithinOneField(%q) = %v", quote, got)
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
