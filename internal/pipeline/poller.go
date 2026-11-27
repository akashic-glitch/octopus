package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"octopus/internal/notes"
	"octopus/internal/registry"
)

// Checkpoints persists the poller's cursor.
type Checkpoints interface {
	Load() (notes.Cursor, bool, error)
	Save(notes.Cursor) error
}

// Poller finds new and changed notes and runs each through the Processor.
type Poller struct {
	Store       Store
	Processor   *Processor
	Checkpoints Checkpoints
	Interval    time.Duration
	// Settle leaves the newest notes for the next cycle, so a note whose
	// transaction commits a little after its LastModifiedDate isn't skipped.
	Settle time.Duration
	// StartFrom is where to begin when there's no saved checkpoint.
	StartFrom time.Time
	BatchSize int
	// MaxAttempts is how many times a note is retried after non-transient
	// errors before it's skipped (and logged) so it can't block the queue.
	MaxAttempts int
	Log         *slog.Logger
	Now         func() time.Time

	attempts map[string]int // note id + version → failures

	mu          sync.Mutex
	lastSuccess time.Time
	lastError   string
	cursor      notes.Cursor
}

// Run polls until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) error {
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	for {
		if err := p.Cycle(ctx); err != nil && ctx.Err() == nil {
			p.Log.Error("poll cycle failed", "error", SafeError(err))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Cycle processes every settled note after the checkpoint. It stops at the
// first note that fails (without moving the checkpoint past it), so the next
// cycle retries from there.
func (p *Poller) Cycle(ctx context.Context) error {
	err := p.cycle(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.lastError = SafeError(err)
	} else {
		p.lastSuccess, p.lastError = p.now(), ""
	}
	return err
}

func (p *Poller) cycle(ctx context.Context) error {
	if p.attempts == nil {
		p.attempts = map[string]int{}
	}
	cursor, ok, err := p.Checkpoints.Load()
	if err != nil {
		return fmt.Errorf("load checkpoint: %w", err)
	}
	if !ok {
		cursor = notes.Cursor{LastModified: p.StartFrom.UTC().Truncate(time.Second)}
		if err := p.Checkpoints.Save(cursor); err != nil {
			return fmt.Errorf("save checkpoint: %w", err)
		}
		p.Log.Info("no checkpoint; starting", "from", cursor.LastModified)
	}
	p.setCursor(cursor)
	until := p.now().Add(-p.Settle).UTC().Truncate(time.Second)

	var totals Counts
	notesSeen := 0
	defer func() {
		if notesSeen > 0 {
			p.Log.Info("poll cycle", "notes", notesSeen, "proposed", totals.Proposed, "dropped", totals.Dropped,
				"written", totals.Written, "already_there", totals.AlreadyThere, "superseded", totals.Superseded)
		}
	}()

	var reg registry.Registry // loaded once per cycle, when there's work

	for {
		batch, err := p.Store.NotesAfter(ctx, cursor, until, p.BatchSize)
		if err != nil {
			return fmt.Errorf("fetch notes: %w", err)
		}
		if len(batch) == 0 {
			return nil
		}
		if reg == nil {
			r, problems, err := p.Store.Registry(ctx)
			if err != nil {
				return fmt.Errorf("load registry: %w", err)
			}
			for _, pr := range problems {
				p.Log.Warn("registry problem", "problem", pr)
			}
			reg = r
			if reg == nil {
				reg = registry.Registry{}
			}
		}
		if err := p.addStaff(ctx, batch); err != nil {
			return fmt.Errorf("look up staff: %w", err)
		}
		for _, n := range batch {
			if !cursor.After(n) {
				continue // already processed (guards against an overlapping query)
			}
			notesSeen++
			c, err := p.Processor.Process(ctx, n, reg)
			if err != nil {
				if !p.giveUp(n, err) {
					return fmt.Errorf("note %s: %w", n.ID, err)
				}
			} else {
				delete(p.attempts, attemptKey(n))
				addCounts(&totals, c)
				if c.Skipped != "" {
					p.Log.Debug("note skipped", "note_id", n.ID, "reason", c.Skipped)
				}
			}
			cursor = notes.Cursor{LastModified: n.LastModified, ID: n.ID}
			if err := p.Checkpoints.Save(cursor); err != nil {
				return fmt.Errorf("save checkpoint: %w", err)
			}
			p.setCursor(cursor)
		}
		if len(batch) < p.BatchSize {
			return nil
		}
	}
}

// addStaff sets each note's AuthorStaff, with one query per batch.
func (p *Poller) addStaff(ctx context.Context, batch []notes.Note) error {
	var users []string
	seen := map[string]bool{}
	for _, n := range batch {
		if n.AuthorID != "" && !seen[n.AuthorID] {
			seen[n.AuthorID] = true
			users = append(users, n.AuthorID)
		}
	}
	if len(users) == 0 {
		return nil
	}
	staff, err := p.Store.StaffByUser(ctx, users)
	if err != nil {
		return err
	}
	for i := range batch {
		batch[i].AuthorStaff = staff[batch[i].AuthorID]
	}
	return nil
}

// giveUp records a failure and reports whether to skip the note now.
// Transient errors (network, limits, server errors, auth) never use up
// attempts: they aren't the note's fault, and the note will be retried.
func (p *Poller) giveUp(n notes.Note, err error) bool {
	if Transient(err) {
		return false
	}
	k := attemptKey(n)
	p.attempts[k]++
	if p.attempts[k] < p.MaxAttempts {
		return false
	}
	delete(p.attempts, k)
	p.Log.Error("note skipped after repeated failures", "note_id", n.ID, "attempts", p.MaxAttempts, "error", SafeError(err))
	return true
}

func attemptKey(n notes.Note) string { return n.ID + "|" + n.LastModified.String() }

func addCounts(t *Counts, c Counts) {
	t.Proposed += c.Proposed
	t.Dropped += c.Dropped
	t.Written += c.Written
	t.AlreadyThere += c.AlreadyThere
	t.Superseded += c.Superseded
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Poller) setCursor(c notes.Cursor) {
	p.mu.Lock()
	p.cursor = c
	p.mu.Unlock()
}

// Health is the poller's state for the health endpoint.
type Health struct {
	LastSuccess time.Time    `json:"lastSuccess"`
	LastError   string       `json:"lastError,omitempty"`
	Checkpoint  notes.Cursor `json:"checkpoint"`
}

func (p *Poller) Health() Health {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Health{LastSuccess: p.lastSuccess, LastError: p.lastError, Checkpoint: p.cursor}
}
