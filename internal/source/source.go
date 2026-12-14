// Package source describes the practitioner records Octopus reads (session
// notes and assessments) and the Record each becomes.
package source

import (
	"strings"
	"time"
)

// Spec is one kind of source record.
type Spec struct {
	Object string // API name
	Kind   string // what the prompt calls it, e.g. "session note"
	// Form records are rendered as "Label: value" fields separated by blank
	// lines; evidence must come from within one field.
	Form bool
}

var (
	Notes          = Spec{Object: "maica_cc__Participant_Note__c", Kind: "session note"}
	AHAssessments  = Spec{Object: "Assessment__c", Kind: "allied health assessment", Form: true}
	SAHAssessments = Spec{Object: "HCP_Assessment__c", Kind: "Support at Home assessment", Form: true}
	All            = []Spec{Notes, AHAssessments, SAHAssessments}
)

// aliases are short names for the SOURCES setting and the preview command.
var aliases = map[string]Spec{"notes": Notes, "ah": AHAssessments, "sah": SAHAssessments}

// Lookup finds a Spec by alias (notes, ah, sah) or object API name.
func Lookup(name string) (Spec, bool) {
	name = strings.TrimSpace(name)
	if s, ok := aliases[strings.ToLower(name)]; ok {
		return s, true
	}
	for _, s := range All {
		if strings.EqualFold(s.Object, name) {
			return s, true
		}
	}
	return Spec{}, false
}

// Record is a source record with the context Octopus needs. Text is health
// information: never log it.
type Record struct {
	Spec
	ID          string
	Name        string // auto number or record name
	Status      string // an assessment's Status__c; empty for notes
	ClientID    string // the client's Person Account
	AuthorID    string // the practitioner: a User
	AuthorStaff string // the author's active Staff__c record (Staff__c.User__c = AuthorID), if exactly one
	Date        string // yyyy-mm-dd: the appointment or assessment date, else when it was created or completed
	// Version is the record's place in its source's poll order:
	// LastModifiedDate for notes, Completed_At__c for assessments. One
	// version is sent to a suggester once.
	Version time.Time
	// LastModified is the record's LastModifiedDate when read. It's written
	// as Source_Version__c, for Salesforce's "source has changed" check.
	LastModified time.Time
	Text         string // plain text: the note, or the form's fields
	// Previous is the date (yyyy-mm-dd) of the client's latest earlier
	// record of the same object that isn't a Draft: set for an assessment
	// that's a reassessment, empty for a first assessment and for notes.
	Previous string

	// Names to pseudonymise (health information too: never log them).
	ClientFirstName, ClientLastName string
	AuthorFirstName, AuthorLastName string
	Others                          []string // full names from the record's own fields (contacts, GP)
}

// Cursor is a position in (Version, Id) order. Records at or before it have
// been processed.
type Cursor struct {
	Version time.Time `json:"version"`
	ID      string    `json:"id"`
}

// After reports whether r comes after the cursor.
func (c Cursor) After(r Record) bool {
	if !r.Version.Equal(c.Version) {
		return r.Version.After(c.Version)
	}
	return r.ID > c.ID
}
