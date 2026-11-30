package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"octopus/internal/salesforce"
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
	var ae *salesforce.APIError
	if errors.As(err, &ae) {
		return salesforce.IsTransient(ae)
	}
	var oe *salesforce.OAuthError
	var ne net.Error
	return errors.As(err, &oe) || errors.As(err, &ne) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// SafeError describes err for logs without any record content: API errors
// are reduced to status and code, because their messages can echo values.
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	var ae *salesforce.APIError
	if errors.As(err, &ae) {
		return fmt.Sprintf("salesforce %d %s", ae.Status, ae.Code)
	}
	var oe *salesforce.OAuthError
	if errors.As(err, &oe) {
		return fmt.Sprintf("salesforce oauth %d %s", oe.Status, oe.Code)
	}
	var we *WriteError
	if errors.As(err, &we) {
		return we.Error()
	}
	var ne net.Error
	if errors.As(err, &ne) {
		if ne.Timeout() {
			return "network timeout"
		}
		return "network error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline exceeded"
	}
	// Other errors are Octopus's own; they're built without record content.
	return err.Error()
}
