// Package dialpad gets call transcripts from Dialpad's API
// (GET /api/v2/transcripts/{call_id}, bearer API key, 1200 a minute).
//
// The API key reaches every recorded call: it lives only in Baby Shark's
// Fly secrets and is never logged. Transcripts are health information:
// never log them.
//
// Dialpad doesn't document what the endpoint returns before a transcript is
// ready, or for a call that was never transcribed. A 404, or a transcript
// with no spoken lines, is taken as "not available yet" (ErrNoTranscript);
// the caller keeps asking for a while and then gives up. Check this against
// real calls.
package dialpad

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ErrNoTranscript means Dialpad has no transcript for the call, or none yet.
var ErrNoTranscript = errors.New("dialpad: no transcript")

// Error is a failure reported by Dialpad. It carries the status only:
// response bodies can quote the transcript.
type Error struct {
	Status    int
	Retryable bool
}

func (e *Error) Error() string { return fmt.Sprintf("dialpad %d", e.Status) }

// Transient reports whether a retry may work, so the failure shouldn't count
// against the call (safeerr.Transient checks for this method). Problems with
// our key (401, 403) are retried too: they aren't the call's fault, and
// giving up on the call would keep it from Octopus.
func (e *Error) Transient() bool { return e.Retryable }

func retryable(status int) bool {
	switch status {
	case 401, 403, 408, 409, 429:
		return true
	}
	return status >= 500
}

// Line is one spoken line of a transcript.
type Line struct {
	Speaker string // participant's name as Dialpad has it
	// Staff is true for a Dialpad user (one of our staff: the line has a
	// user_id), false for anyone else (a contact_id, or neither).
	Staff bool
	Text  string
}

// Transcript is a call's spoken lines in order. Health information: never
// log it.
type Transcript struct {
	Lines []Line
}

// Text renders the transcript as one "Speaker: words" line per spoken line.
func (t Transcript) Text() string {
	var b strings.Builder
	for i, l := range t.Lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if l.Speaker != "" {
			b.WriteString(l.Speaker)
			b.WriteString(": ")
		}
		b.WriteString(l.Text)
	}
	return b.String()
}

// Client calls Dialpad's API.
type Client struct {
	HTTP    *http.Client
	BaseURL string // default https://dialpad.com
	APIKey  string // never logged
}

const maxResponseBytes = 16 << 20

// Transcript gets a call's transcript. callID is Dialpad's numeric call ID
// (Dialpad__CallId__c on the call log).
func (c *Client) Transcript(ctx context.Context, callID string) (Transcript, error) {
	if !numeric(callID) {
		return Transcript{}, errors.New("dialpad: call ID isn't numeric")
	}
	base := c.BaseURL
	if base == "" {
		base = "https://dialpad.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/v2/transcripts/"+callID, nil)
	if err != nil {
		return Transcript{}, errors.New("dialpad: bad base URL")
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Transcript{}, ctx.Err()
		}
		return Transcript{}, &Error{Retryable: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Transcript{}, ErrNoTranscript
	}
	if resp.StatusCode != http.StatusOK {
		return Transcript{}, &Error{Status: resp.StatusCode, Retryable: retryable(resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		if ctx.Err() != nil {
			return Transcript{}, ctx.Err()
		}
		return Transcript{}, &Error{Status: resp.StatusCode, Retryable: true}
	}
	var body struct {
		Lines []struct {
			Content *string         `json:"content"`
			Name    *string         `json:"name"`
			Type    *string         `json:"type"`
			UserID  json.RawMessage `json:"user_id"` // a string in practice; a number in Dialpad's examples
		} `json:"lines"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		// json's message can quote the body.
		return Transcript{}, errors.New("dialpad: transcript isn't the JSON expected")
	}
	var t Transcript
	for _, l := range body.Lines {
		// Moments (Dialpad AI's highlights) and questions aren't what was said.
		if l.Type == nil || *l.Type != "transcript" || l.Content == nil {
			continue
		}
		text := strings.Join(strings.Fields(*l.Content), " ")
		if text == "" {
			continue
		}
		var speaker string
		if l.Name != nil {
			speaker = strings.Join(strings.Fields(*l.Name), " ")
		}
		id := strings.Trim(string(l.UserID), `"`)
		staff := id != "" && id != "null"
		t.Lines = append(t.Lines, Line{Speaker: speaker, Staff: staff, Text: text})
	}
	if len(t.Lines) == 0 {
		return Transcript{}, ErrNoTranscript
	}
	return t, nil
}

func numeric(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
