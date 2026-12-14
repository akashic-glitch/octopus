package text

import "testing"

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
