// Package notes describes the session notes Octopus reads
// (maica_cc__Participant_Note__c) and turns their rich text into plain text.
package notes

import (
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Object is the session note object's API name.
const Object = "maica_cc__Participant_Note__c"

// Note is a session note with the context Octopus needs. Text is health
// information: never log it.
type Note struct {
	ID           string
	Name         string    // auto number, e.g. PN-000123
	ClientID     string    // the client's Person Account (via the note's Contact)
	AuthorID     string    // CreatedById, a User
	AuthorStaff  string    // the author's active Staff__c record (Staff__c.User__c = AuthorID), if exactly one
	Date         string    // yyyy-mm-dd: the appointment date, else the created date in the org's time zone
	LastModified time.Time // the version Octopus read
	Text         string    // plain text of maica_cc__Notes__c

	// Names to pseudonymise (health information too: never log them).
	ClientFirstName, ClientLastName string // the note's Contact
	AuthorFirstName, AuthorLastName string // CreatedBy
}

// Cursor is a position in (LastModifiedDate, Id) order. Notes at or before it
// have been processed.
type Cursor struct {
	LastModified time.Time `json:"lastModified"`
	ID           string    `json:"id"`
}

// After reports whether n comes after the cursor.
func (c Cursor) After(n Note) bool {
	if !n.LastModified.Equal(c.LastModified) {
		return n.LastModified.After(c.LastModified)
	}
	return n.ID > c.ID
}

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
