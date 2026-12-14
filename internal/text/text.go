// Package text turns Salesforce rich text into plain text and checks that
// quotes appear verbatim in it. Octopus checks evidence quotes with it, and
// Baby Shark uses it on Dialpad's rich-text fields. Text passed in is health
// information: never log it.
package text

import (
	"strings"

	"golang.org/x/net/html"
)

var blockTags = map[string]bool{
	"p": true, "div": true, "br": true, "li": true, "ul": true, "ol": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"tr": true, "table": true, "blockquote": true, "pre": true,
}

// PlainText converts Salesforce rich text (HTML) into plain text, with one
// line per block and runs of spaces collapsed. Evidence quotes are checked
// against this text, so it must stay deterministic.
func PlainText(rich string) string {
	var b strings.Builder
	z := html.NewTokenizer(strings.NewReader(rich))
	skip := 0 // inside <script> or <style>
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return normalise(b.String())
		case html.TextToken:
			if skip == 0 {
				b.Write(z.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if tag == "script" || tag == "style" {
				if tt == html.StartTagToken {
					skip++
				} else if tt == html.EndTagToken && skip > 0 {
					skip--
				}
			}
			if blockTags[tag] {
				b.WriteByte('\n')
			}
		}
	}
}

// normalise collapses spaces within lines, trims lines and drops blank ones.
func normalise(s string) string {
	s = strings.ReplaceAll(s, " ", " ")
	var lines []string
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// ContainsVerbatim reports whether quote appears in text, ignoring
// differences in whitespace only.
func ContainsVerbatim(text, quote string) bool {
	q := strings.Join(strings.Fields(quote), " ")
	if q == "" {
		return false
	}
	return strings.Contains(strings.Join(strings.Fields(text), " "), q)
}

// WithinOneField reports whether quote appears in a form's text without
// crossing from one field into the next (fields are separated by a blank
// line), ignoring differences in whitespace.
func WithinOneField(text, quote string) bool {
	for field := range strings.SplitSeq(text, "\n\n") {
		if ContainsVerbatim(field, quote) {
			return true
		}
	}
	return false
}
