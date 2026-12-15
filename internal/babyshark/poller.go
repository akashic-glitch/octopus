package babyshark

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"octopus/internal/babyshark/dialpad"
	"octopus/internal/safeerr"
)

// Status is where a call is in Baby Shark's handling.
type Status string

const (
	// Pending: waiting for its transcript, or to be retried.
	Pending Status = "pending"
	// Done: summarised and written.
	Done Status = "done"
	// Unavailable: Dialpad had no transcript within TranscriptWait.
	Unavailable Status = "unavailable"
	// Failed: gave up after MaxAttempts non-transient errors.
	Failed Status = "failed"
)

// CallState is one call's progress. It holds ids and times only.
type CallState struct {
	Call      Call      `json:"call"`
	Status    Status    `json:"status"`
	FirstSeen time.Time `json:"firstSeen"`
	NextTry   time.Time `json:"nextTry,omitzero"`
	Attempts  int       `json:"attempts,omitempty"` // non-transient failures
	Finished  time.Time `json:"finished,omitzero"`  // when it left Pending
}

// State is everything the poller persists: how far it has read, and the
// calls it's handling or has recently handled.
type State struct {
	// Since is the latest SystemModstamp read. Each cycle reads from
	// Overlap before it, so a log that commits late isn't missed.
	Since time.Time             `json:"since"`
	Calls map[string]*CallState `json:"calls"` // by call log Id
}

// StateStore persists State (checkpoint.File[State] in production).
type StateStore interface {
	Load() (State, bool, error)
	Save(State) error
}

// Poller finds new call logs and handles each: transcript, summary, write.
// Waiting for a transcript is separate from reading call logs: a call
// waiting for its transcript doesn't hold back Since, and isn't dropped
// when it falls out of the query window.
type Poller struct {
	Calls       Calls
	Transcripts Transcripts
	Summariser  Summariser
	// Clients finds the client's name for the summariser; nil leaves it
	// empty (the dummy doesn't need it).
	Clients  Clients
	Writer   Writer
	State    StateStore
	Interval time.Duration
	// Overlap is how far before Since each cycle reads again.
	Overlap time.Duration
	// StartFrom is where to begin when there's no saved state.
	StartFrom time.Time
	// RetryDelay is how long to wait before asking again for a transcript
	// that isn't ready, or retrying after an error.
	RetryDelay time.Duration
	// TranscriptWait is how long after first seeing a call to keep asking
	// for its transcript before marking it Unavailable.
	TranscriptWait time.Duration
	// MaxAttempts is how many non-transient errors a call gets before it's
	// marked Failed. Transient errors (network, limits, our credentials)
	// never count.
	MaxAttempts int
	// Keep is how long finished calls are remembered, so a call log read
	// again isn't handled again. A call forgotten and read again is
	// summarised again, which replaces Baby Shark's own output only.
	Keep time.Duration
	Log  *slog.Logger
	Now  func() time.Time

	mu          sync.Mutex
	lastSuccess time.Time
	lastError   string
	since       time.Time
	pending     int
}

// Counts summarises a cycle, for logs.
type Counts struct {
	Read, New, Done, NotReady, Unavailable, Failed, Errors int
	ByClass                                                map[string]int
}

// Run polls until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) error {
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	for {
		if err := p.Cycle(ctx); err != nil && ctx.Err() == nil {
			p.Log.Error("poll cycle failed", "error", safeerr.Describe(err))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Cycle reads new call logs, then handles every pending call that's due.
func (p *Poller) Cycle(ctx context.Context) error {
	err := p.cycle(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.lastError = safeerr.Describe(err)
	} else {
		p.lastSuccess, p.lastError = p.now(), ""
	}
	return err
}

func (p *Poller) cycle(ctx context.Context) error {
	st, ok, err := p.State.Load()
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}
	if !ok {
		st.Since = p.StartFrom.UTC().Truncate(time.Second)
		p.Log.Info("no saved state; starting", "from", st.Since)
	}
	if st.Calls == nil {
		st.Calls = map[string]*CallState{}
	}
	c := Counts{ByClass: map[string]int{}}
	defer func() { p.report(st, c) }()

	// 1. Read call logs and note the new ones as pending.
	calls, err := p.Calls.CallsSince(ctx, st.Since.Add(-p.Overlap))
	if err != nil {
		return fmt.Errorf("read call logs: %w", err)
	}
	now := p.now()
	for _, call := range calls {
		c.Read++
		if call.Modstamp.After(st.Since) {
			st.Since = call.Modstamp
		}
		if cs, ok := st.Calls[call.LogID]; ok {
			if cs.Status == Pending {
				cs.Call = call // the latest ids (Dialpad may fill some in late)
			}
			continue
		}
		st.Calls[call.LogID] = &CallState{Call: call, Status: Pending, FirstSeen: now}
		c.New++
	}
	if err := p.State.Save(st); err != nil {
		return fmt.Errorf("save state: %w", err)
	}

	// 2. Handle pending calls that are due, oldest first.
	var due []*CallState
	for _, cs := range st.Calls {
		if cs.Status == Pending && !cs.NextTry.After(now) {
			due = append(due, cs)
		}
	}
	slices.SortFunc(due, func(a, b *CallState) int {
		if d := a.FirstSeen.Compare(b.FirstSeen); d != 0 {
			return d
		}
		return strings.Compare(a.Call.LogID, b.Call.LogID)
	})
	var stop error
	for _, cs := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		class, err := p.handle(ctx, cs)
		now := p.now()
		switch {
		case err == nil && cs.Status == Done:
			c.Done++
			c.ByClass[class]++
		case err == nil && cs.Status == Unavailable:
			c.Unavailable++
			p.Log.Warn("no transcript; gave up waiting", "call_log_id", cs.Call.LogID, "waited", p.TranscriptWait.String())
		case err == nil:
			c.NotReady++
		case errors.Is(err, context.Canceled) && ctx.Err() != nil:
			return err
		case safeerr.Transient(err):
			// Not the call's fault (network, limits, credentials): try
			// again next cycle, and stop this one, as the next call would
			// most likely fail the same way.
			c.Errors++
			cs.NextTry = now.Add(p.RetryDelay)
			stop = fmt.Errorf("call log %s: %w", cs.Call.LogID, err)
		default:
			c.Errors++
			cs.Attempts++
			if cs.Attempts >= p.MaxAttempts {
				cs.Status, cs.Finished = Failed, now
				c.Failed++
				p.Log.Error("call skipped after repeated failures", "call_log_id", cs.Call.LogID,
					"attempts", cs.Attempts, "error", safeerr.Describe(err))
			} else {
				cs.NextTry = now.Add(p.RetryDelay)
				p.Log.Warn("call failed; will retry", "call_log_id", cs.Call.LogID,
					"attempts", cs.Attempts, "error", safeerr.Describe(err))
			}
		}
		if err := p.State.Save(st); err != nil {
			return fmt.Errorf("save state: %w", err)
		}
		if stop != nil {
			return stop
		}
	}

	// 3. Forget finished calls after Keep.
	for id, cs := range st.Calls {
		if cs.Status != Pending && now.Sub(cs.Finished) > p.Keep {
			delete(st.Calls, id)
		}
	}
	return p.State.Save(st)
}

// handle moves one pending call on: Done when written, Unavailable when
// Dialpad has had no transcript for TranscriptWait, otherwise still Pending
// with a NextTry. It returns the classification of a call it finished.
func (p *Poller) handle(ctx context.Context, cs *CallState) (string, error) {
	tr, err := p.Transcripts.Transcript(ctx, cs.Call.CallID)
	if errors.Is(err, dialpad.ErrNoTranscript) {
		now := p.now()
		if now.Sub(cs.FirstSeen) >= p.TranscriptWait {
			cs.Status, cs.Finished = Unavailable, now
		} else {
			cs.NextTry = now.Add(p.RetryDelay)
		}
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("transcript: %w", err)
	}
	in := Input{Call: cs.Call, Transcript: tr}
	if p.Clients != nil && cs.Call.ParentID != "" {
		if in.Client, err = p.Clients.ClientName(ctx, cs.Call.ParentID); err != nil {
			return "", fmt.Errorf("client name: %w", err)
		}
	}
	sum, err := p.Summariser.Summarise(ctx, in)
	if err != nil {
		return "", fmt.Errorf("summarise: %w", err)
	}
	if err := sum.Validate(); err != nil {
		return "", err
	}
	if err := sum.CheckExcerpts(tr); err != nil {
		return "", err
	}
	if err := p.Writer.Write(ctx, Result{Call: cs.Call, Summary: sum,
		Model: p.Summariser.Model(), PromptVersion: p.Summariser.PromptVersion()}); err != nil {
		return "", fmt.Errorf("write: %w", err)
	}
	cs.Status, cs.Finished = Done, p.now()
	return sum.Classification, nil
}

func (p *Poller) report(st State, c Counts) {
	pending := 0
	for _, cs := range st.Calls {
		if cs.Status == Pending {
			pending++
		}
	}
	p.mu.Lock()
	p.since, p.pending = st.Since, pending
	p.mu.Unlock()
	if c.New+c.Done+c.Unavailable+c.Failed+c.Errors > 0 {
		p.Log.Info("poll cycle", "read", c.Read, "new", c.New, "done", c.Done, "not_ready", c.NotReady,
			"unavailable", c.Unavailable, "failed", c.Failed, "errors", c.Errors, "pending", pending, "by_class", c.ByClass)
	}
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Health is the poller's state for the health endpoint.
type Health struct {
	LastSuccess time.Time `json:"lastSuccess"`
	LastError   string    `json:"lastError,omitempty"`
	Since       time.Time `json:"since"`
	Pending     int       `json:"pending"`
}

func (p *Poller) Health() Health {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Health{LastSuccess: p.lastSuccess, LastError: p.lastError, Since: p.since, Pending: p.pending}
}
