package pipeline

import (
	"errors"
	"fmt"
	"strings"

	"octopus/internal/safeerr"
)

// WriteError is returned when Salesforce rejects some records in a write.
// It carries status codes only: Salesforce error messages can quote field
// values, which may be health information.
type WriteError struct {
	Failed int
	Codes  []string
	// Transient: every failure was worth retrying (e.g. a locked row). It
	// says whether a retry alone may work; either way a write rejection
	// never counts against the note (see Transient).
	Transient bool
}

func (e *WriteError) Error() string {
	return fmt.Sprintf("%d record(s) rejected: %s", e.Failed, strings.Join(e.Codes, ", "))
}

// Transient reports whether err is likely to clear up by itself, so a retry
// shouldn't count against the note.
func Transient(err error) bool {
	// Errors that know, such as a model provider's, say so themselves.
	var t interface{ Transient() bool }
	if errors.As(err, &t) {
		return t.Transient()
	}
	// Proposals are validated before they're written, so a rejection means
	// Octopus's checks or Salesforce's metadata are out of step (a field
	// too short, a permission missing), not that the note is bad. Skipping
	// the note would hide its suggestions, so it's retried until fixed.
	var we *WriteError
	if errors.As(err, &we) {
		return true
	}
	return safeerr.Transient(err)
}

// SafeError describes err for logs without any record content (see
// safeerr.Describe).
func SafeError(err error) string {
	var we *WriteError
	if errors.As(err, &we) {
		return we.Error()
	}
	return safeerr.Describe(err)
}
