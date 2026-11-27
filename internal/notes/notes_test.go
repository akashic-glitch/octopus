package notes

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
	c := Cursor{LastModified: t0, ID: "a05"}
	for _, tc := range []struct {
		n    Note
		want bool
	}{
		{Note{ID: "a01", LastModified: t0.Add(time.Second)}, true},
		{Note{ID: "a09", LastModified: t0.Add(-time.Second)}, false},
		{Note{ID: "a06", LastModified: t0}, true},
		{Note{ID: "a05", LastModified: t0}, false},
		{Note{ID: "a04", LastModified: t0}, false},
	} {
		if got := c.After(tc.n); got != tc.want {
			t.Errorf("After(%+v) = %v", tc.n, got)
		}
	}
}
