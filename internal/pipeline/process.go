package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf16"

	"octopus/internal/pseudo"
	"octopus/internal/registry"
	"octopus/internal/source"
	"octopus/internal/suggest"
	"octopus/internal/text"
)

// octopusOwned fills registry.OwnedKeys from the source record; anything a
// suggester puts there is replaced.
var octopusOwned = map[string]func(source.Record) any{
	"dateAdded":    noteDate,  // CREATE_RISK
	"dateReported": noteDate,  // CLINICAL_EVENT
	"assessedBy":   noteStaff, // CREATE_RISK
	"reportedBy":   noteStaff, // CLINICAL_EVENT
	"addedBy":      noteStaff, // for Goals__c.Added_By__c
	// CREATE_INCIDENT: the author reported it. The event's own date is the
	// model's to give (dateOfEvent), from the record's date.
	"reportingStaff": noteStaff,
}

func noteDate(n source.Record) any { return blankToNil(n.Date) }

// noteStaff is the author's Staff__c record. Left blank when there isn't
// exactly one, for the practitioner to fill in on review.
func noteStaff(n source.Record) any { return blankToNil(n.AuthorStaff) }

func blankToNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

const rationaleMax = 255

// Processor handles one note at a time.
type Processor struct {
	Store     Store
	Suggester suggest.Suggester
	// AllowLive lets types with Mode Live be written as Pending. While false,
	// every suggestion is written as Shadow whatever the registry says.
	AllowLive bool
	// ClientContext loads the client's existing records for the suggester
	// (a model needs them to propose updates and spot repeats; the rules
	// don't use them).
	ClientContext bool
	Log           *slog.Logger
}

// Counts summarises one note's run. It goes in logs, so it holds no content.
type Counts struct {
	Proposed, Dropped, Written, AlreadyThere, Superseded int
	Skipped                                              string // reason the note was skipped, if it was
}

// maxPerNote caps the suggestions written for one note version. It's far
// above anything sensible, and keeps the write in one all-or-none request.
const maxPerNote = 50

// Process suggests, validates and writes suggestions for one note version.
//
// A version is handled once: if Salesforce already has suggestions for it
// (say Octopus stopped before saving its checkpoint), the suggester isn't
// asked again, since a model could answer differently the second time.
// Suggestions for a version are written all or none, so a version is either
// done or not started. Nothing already written is ever overwritten.
func (p *Processor) Process(ctx context.Context, n source.Record, reg registry.Registry) (Counts, error) {
	var c Counts
	reg = reg.For(n.Object, n.Previous != "") // the types this record may have
	switch {
	case strings.TrimSpace(n.Text) == "":
		c.Skipped = "empty"
		return c, nil
	case n.ClientID == "":
		c.Skipped = "no client"
		return c, nil
	case len(reg) == 0:
		c.Skipped = "no action types enabled"
		return c, nil
	}

	existing, err := p.Store.Suggestions(ctx, n.ID)
	if err != nil {
		return c, fmt.Errorf("load existing suggestions: %w", err)
	}
	version := n.Version.UTC().Format(versionLayout)
	runID := RunID(n.ID, version)
	var current []match
	for _, e := range existing {
		if e.RunID == runID {
			current = append(current, existingMatch(e))
		}
	}
	if len(current) > 0 {
		c.AlreadyThere = len(current)
		return c, p.supersede(ctx, n, existing, current, &c)
	}

	// The suggester sees names and identifiers as tokens. Its proposals are
	// mapped back to the real text before they're validated.
	ps := pseudo.New(notePeople(n))
	doc := ps.Apply(n.Text)
	in := suggest.Input{Text: doc.Text, Types: reg, Kind: n.Kind, Form: n.Form, Previous: n.Previous, Date: n.Date}
	targets := map[string]ContextRecord{}
	docs := []*pseudo.Doc{doc}
	if p.ClientContext {
		recs, err := p.Store.ClientContext(ctx, n.ClientID)
		if err != nil {
			if Transient(err) {
				return c, fmt.Errorf("load client context: %w", err)
			}
			// Suggesting without context risks a duplicate; not suggesting
			// risks missing something. Duplicates are the safer failure.
			p.Log.Warn("client context unavailable; suggesting without it", "note_id", n.ID, "error", SafeError(err))
		}
		for i, r := range recs {
			handle := fmt.Sprintf("R%d", i+1)
			d := ps.Apply(r.Summary)
			in.Context = append(in.Context, suggest.Record{Handle: handle, Object: r.Object, Summary: d.Text})
			targets[handle] = r
			docs = append(docs, d)
		}
	}
	proposals, err := p.Suggester.Suggest(ctx, in)
	if err != nil {
		return c, fmt.Errorf("suggest: %w", err)
	}
	c.Proposed = len(proposals)

	var valid []Suggestion
	var matches []match
	seen := map[match]bool{}
	ordinal := map[string]int{} // per type and target
	for _, prop := range proposals {
		var s Suggestion
		restored, problems := restore(prop, reg, targets, ps, docs)
		if len(problems) == 0 {
			s, problems = p.build(n, restored, reg, runID)
		}
		var m match
		if len(problems) == 0 {
			m = suggestionMatch(s)
			switch {
			case seen[m]:
				problems = []string{"duplicate of another proposal"}
			case len(valid) == maxPerNote:
				problems = []string{"too many proposals for one note"}
			}
		}
		if len(problems) > 0 {
			c.Dropped++
			p.Log.Info("proposal dropped", "note_id", n.ID, "action_type", prop.ActionType, "problems", problems)
			continue
		}
		seen[m] = true
		slot := s.ActionType + "|" + s.TargetID
		s.Key = IdempotencyKey(n.ID, version, s.ActionType, s.TargetID, ordinal[slot])
		ordinal[slot]++
		valid = append(valid, s)
		matches = append(matches, m)
	}
	if len(valid) == 0 {
		return c, nil
	}
	if err := p.Store.Upsert(ctx, valid); err != nil {
		return c, fmt.Errorf("upsert suggestions: %w", err)
	}
	c.Written = len(valid)
	return c, p.supersede(ctx, n, existing, matches, &c)
}

// notePeople are the people whose names are swapped for tokens: the client
// is [CLIENT], the author [STAFF_1], and people named in the record's own
// fields (an assessment's contacts and GP) [CONTACT_1] and on.
func notePeople(n source.Record) []pseudo.Person {
	people := []pseudo.Person{
		{Role: pseudo.Client, Names: pseudo.Names(n.ClientFirstName, n.ClientLastName)},
		{Role: pseudo.Staff, Names: pseudo.Names(n.AuthorFirstName, n.AuthorLastName)},
	}
	for _, o := range n.Others {
		people = append(people, pseudo.Person{Role: pseudo.Contact, Names: pseudo.FullNameForms(o)})
	}
	return people
}

// restore maps a proposal written against the pseudonymised text back to
// the real one. The evidence is cut from the original note (docs[0]) at the
// place the quote was found, so it's verbatim by construction. A target
// handle becomes the record's Id, if it's one Octopus handed out and of the
// type's object. Payload text and the rationale get their names back; a
// token Octopus never issued drops the proposal. Problems name keys only.
func restore(prop suggest.Proposal, reg registry.Registry, targets map[string]ContextRecord,
	ps *pseudo.Pseudonymiser, docs []*pseudo.Doc) (suggest.Proposal, []string) {
	var problems []string
	out := prop
	if h := strings.TrimSpace(prop.TargetID); h != "" {
		rec, ok := targets[h]
		switch {
		case !ok:
			problems = append(problems, "target is not one of the client's records")
		case reg[prop.ActionType] != nil && rec.Object != reg[prop.ActionType].TargetObject:
			problems = append(problems, "target is a different kind of record")
		default:
			out.TargetID = rec.ID
		}
	}
	ev, ok := docs[0].Locate(prop.Evidence)
	if !ok {
		problems = append(problems, "evidence not found verbatim in the note")
	}
	out.Evidence = ev
	var err error
	if out.Rationale, err = ps.Restore(prop.Rationale); err != nil {
		problems = append(problems, "rationale has an unknown token")
	}
	out.Payload = make(map[string]any, len(prop.Payload))
	keys := make([]string, 0, len(prop.Payload))
	for k := range prop.Payload {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := prop.Payload[k]
		if str, isString := v.(string); isString {
			if v, err = ps.Restore(str, docs...); err != nil {
				problems = append(problems, fmt.Sprintf("%q has an unknown token", k))
			}
		}
		out.Payload[k] = v
	}
	return out, problems
}

// match is what makes two suggestions "the same suggestion" for
// superseding: type, target and evidence (whitespace aside), plus the
// payload for telling apart suggestions that share all three.
type match struct {
	group   string // type|target|evidence
	payload string // canonical JSON
}

func suggestionMatch(s Suggestion) match {
	return match{matchGroup(s.ActionType, s.TargetID, s.Evidence), canonicalJSON(s.Payload)}
}

func existingMatch(e Existing) match {
	var payload map[string]any
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return match{matchGroup(e.ActionType, e.TargetID, e.Evidence), "unreadable:" + e.ID}
	}
	return match{matchGroup(e.ActionType, e.TargetID, e.Evidence), canonicalJSON(payload)}
}

func matchGroup(actionType, targetID, evidence string) string {
	return actionType + "|" + targetID + "|" + strings.Join(strings.Fields(evidence), " ")
}

func canonicalJSON(m map[string]any) string {
	b, _ := json.Marshal(m) // map keys are sorted
	return string(b)
}

// supersede marks open suggestions from earlier versions of the note as
// Superseded, but only those this version proposes again: same type, same
// target, same evidence. Where one old and one new suggestion share those,
// the new one replaces the old (its wording may differ). Where several
// share them, only exact payload matches are paired, one to one, because
// guessing which is which could hide a suggestion.
//
// Anything not proposed again stays open for a person to decide, even if the
// sentence it quoted has gone: Octopus never decides a suggestion no longer
// applies. The cost is the occasional duplicate, which a person dismisses.
func (p *Processor) supersede(ctx context.Context, n source.Record, existing []Existing, current []match, c *Counts) error {
	newBy := map[string][]match{}
	for _, m := range current {
		newBy[m.group] = append(newBy[m.group], m)
	}
	oldBy := map[string][]Existing{}
	var groups []string
	for _, e := range existing {
		open := e.Status == StatusPending || e.Status == StatusShadow
		if !open || !e.SourceVersion.Before(n.LastModified) {
			continue
		}
		g := existingMatch(e).group
		if len(oldBy[g]) == 0 {
			groups = append(groups, g)
		}
		oldBy[g] = append(oldBy[g], e)
	}
	var stale []string
	for _, g := range groups {
		olds, news := oldBy[g], newBy[g]
		if len(news) == 0 {
			continue
		}
		if len(olds) == 1 && len(news) == 1 {
			stale = append(stale, olds[0].ID)
			continue
		}
		used := make([]bool, len(news))
		for _, o := range olds {
			om := existingMatch(o)
			for i, nm := range news {
				if !used[i] && nm.payload == om.payload {
					used[i] = true
					stale = append(stale, o.ID)
					break
				}
			}
		}
	}
	if len(stale) == 0 {
		return nil
	}
	if err := p.Store.Supersede(ctx, stale); err != nil {
		return fmt.Errorf("supersede: %w", err)
	}
	c.Superseded = len(stale)
	return nil
}

// build validates a proposal and turns it into a Suggestion. Problems name
// fields and rules only, never values.
// The key is set by the caller, which knows the proposal's position.
func (p *Processor) build(n source.Record, prop suggest.Proposal, reg registry.Registry, runID string) (Suggestion, []string) {
	t, ok := reg[prop.ActionType]
	if !ok {
		return Suggestion{}, []string{"action type not enabled"}
	}
	var problems []string
	if t.IsUpdate() && !isID(prop.TargetID) {
		problems = append(problems, "update needs a target record id")
	}
	if !t.IsUpdate() && prop.TargetID != "" {
		problems = append(problems, "create must not have a target record")
	}
	if prop.Confidence < 0 || prop.Confidence > 1 {
		problems = append(problems, "confidence out of range")
	} else if prop.Confidence < t.ConfidenceThreshold {
		problems = append(problems, "below confidence threshold")
	}
	evidence := strings.TrimSpace(prop.Evidence)
	switch {
	case !text.ContainsVerbatim(n.Text, evidence):
		problems = append(problems, "evidence not found verbatim in the source")
	case n.Form && !text.WithinOneField(n.Text, evidence):
		problems = append(problems, "evidence spans more than one field")
	}
	rationale := truncate(strings.TrimSpace(prop.Rationale), rationaleMax)
	if rationale == "" {
		problems = append(problems, "no rationale")
	}

	payload := map[string]any{}
	for k, v := range prop.Payload {
		if !registry.IsOwned(k) {
			payload[k] = v
		}
	}
	for k, fill := range octopusOwned {
		if _, inMap := t.FieldMap.Fields[k]; inMap {
			if v := fill(n); v != nil {
				payload[k] = v
			}
		}
	}
	if cleared := t.ClearInvalid(payload); len(cleared) > 0 {
		p.Log.Info("invalid values cleared", "type", t.Key, "fields", cleared) // keys only, never values
	}
	clean, payloadProblems := t.ValidatePayload(payload)
	problems = append(problems, payloadProblems...)
	if len(problems) > 0 {
		return Suggestion{}, problems
	}

	status := StatusShadow
	if t.Mode == registry.ModeLive && p.AllowLive {
		status = StatusPending
	}
	return Suggestion{
		Status:        status,
		ActionType:    t.Key,
		ClientID:      n.ClientID,
		AssignedTo:    n.AuthorID,
		SourceObject:  n.Object,
		SourceID:      n.ID,
		SourceVersion: n.LastModified,
		TargetID:      prop.TargetID,
		Payload:       clean,
		Evidence:      evidence,
		Rationale:     rationale,
		Confidence:    prop.Confidence,
		RunID:         runID,
		Model:         p.Suggester.Model(),
		PromptVersion: p.Suggester.PromptVersion(),
	}, nil
}

const versionLayout = "2006-01-02T15:04:05.000Z"

// IdempotencyKey is hash(source id + source version + action type + target
// + ordinal), as hex SHA-256 (64 characters). The ordinal numbers the
// suggestions of one type and target within a version (0, 1, ...), so a note
// can have a fall and a hospital admission as two clinical events.
func IdempotencyKey(sourceID, version, actionType, targetID string, ordinal int) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%s|%s|%d", sourceID, version, actionType, targetID, ordinal))
	return hex.EncodeToString(h[:])
}

// RunID identifies one run on one source version, as 18 hex characters
// (Run_Id__c is Text(18)). It's derived from the source id and version, not
// random, so retries of the same version (say, after a partial upsert) share
// one run id.
func RunID(sourceID, version string) string {
	h := sha256.Sum256([]byte("run|" + sourceID + "|" + version))
	return hex.EncodeToString(h[:9])
}

func isID(s string) bool {
	if len(s) != 15 && len(s) != 18 {
		return false
	}
	for _, r := range s {
		if !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9') {
			return false
		}
	}
	return true
}

// truncate shortens s to at most max UTF-16 units (Apex's measure).
func truncate(s string, max int) string {
	if len(utf16.Encode([]rune(s))) <= max {
		return s
	}
	n := 0
	for i, r := range s {
		w := utf16.RuneLen(r)
		if n+w > max-1 {
			return s[:i] + "…"
		}
		n += w
	}
	return s
}
