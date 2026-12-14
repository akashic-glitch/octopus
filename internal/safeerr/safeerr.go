// Package safeerr describes errors for logs without any record content, and
// says whether a retry may work. Octopus and Baby Shark both use it.
package safeerr

import (
	"context"
	"errors"
	"fmt"
	"net"

	"octopus/internal/salesforce"
)

// Transient reports whether err is likely to clear up by itself: network
// errors, timeouts, Salesforce limits and server errors, sign-in failures.
// Errors that know (a model provider's, Dialpad's) say so themselves with a
// Transient method.
func Transient(err error) bool {
	var t interface{ Transient() bool }
	if errors.As(err, &t) {
		return t.Transient()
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

// Describe describes err for logs: Salesforce errors are reduced to status
// and code, because their messages can echo field values.
func Describe(err error) string {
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
	// Other errors are our own; they're built without record content.
	return err.Error()
}
