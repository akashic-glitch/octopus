// Package pseudo swaps people's names and identifying numbers for tokens
// before text goes to a model, and maps the model's output back.
//
// Names come from Salesforce (the client and the note's author), so only
// names Octopus knows about are replaced: family, other contacts, nicknames,
// "Mum" and misspellings get through. The privacy officer has accepted this
// for now (see CLAUDE.md). This is a second layer of protection, not the
// main one (that's the provider's zero retention and Australian region).
//
// Evidence is mapped back by position, not by putting names back into the
// model's quote: Locate finds the quote in the pseudonymised text and returns
// the same stretch of the original, so it always appears verbatim in the note.
package pseudo

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Role is how a person relates to the client. It names their token.
type Role string

const (
	Client Role = "CLIENT"
	Family Role = "FAMILY"
	Staff  Role = "STAFF"
)

// Person is someone whose name is replaced. Names are the forms to look for
// (see Names); the first is used when the model mentions the person but no
// form of their name appears in the text.
type Person struct {
	Role  Role
	Names []string
}

// Names returns the forms of a name to replace: full name, first name, last
// name. Forms shorter than two letters are left out.
func Names(first, last string) []string {
	first, last = strings.TrimSpace(first), strings.TrimSpace(last)
	var out []string
	for _, n := range []string{strings.TrimSpace(first + " " + last), first, last} {
		if utf8.RuneCountInString(n) >= 2 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// Pseudonymiser holds the tokens for one note: the same person gets the same
// token in every text it pseudonymises (the note and its client context).
// It holds health information: never log it.
type Pseudonymiser struct {
	names    []namePattern
	fallback map[string]string // token -> the person's first name form
	seen     map[string]string // token -> the first original text it replaced
	ids      map[string]string // original identifier -> token
}

type namePattern struct {
	token  string
	re     *regexp.Regexp
	single bool // a one-word form: must start with a capital in the text
}

// New assigns tokens: [CLIENT] for the first client ([CLIENT_2] and on for
// any more), [FAMILY_1], [STAFF_1] and so on in order. A form shared by two
// people goes to the first of them.
func New(people []Person) *Pseudonymiser {
	p := &Pseudonymiser{fallback: map[string]string{}, seen: map[string]string{}, ids: map[string]string{}}
	count := map[Role]int{}
	for _, person := range people {
		if len(person.Names) == 0 {
			continue
		}
		count[person.Role]++
		token := fmt.Sprintf("[%s_%d]", person.Role, count[person.Role])
		if person.Role == Client && count[Client] == 1 {
			token = "[CLIENT]"
		}
		p.fallback[token] = person.Names[0]
		for _, n := range person.Names {
			words := strings.Fields(n)
			if len(words) == 0 {
				continue
			}
			for i, w := range words {
				words[i] = regexp.QuoteMeta(w)
			}
			p.names = append(p.names, namePattern{
				token:  token,
				re:     regexp.MustCompile(`(?i)` + strings.Join(words, `\s+`)),
				single: len(words) == 1,
			})
		}
	}
	return p
}

// Tokens returns the tokens given to people, for the prompt to explain.
func (p *Pseudonymiser) Tokens() []string {
	out := make([]string, 0, len(p.fallback))
	for t := range p.fallback {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

var (
	emailRE  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	numberRE = regexp.MustCompile(`\+?\d[\d -]*\d`)                                    // phone, Medicare, NDIS numbers: kept if 8+ digits
	dateRE   = regexp.MustCompile(`^(\d{1,2}[- ]\d{1,2}[- ]\d{4}|\d{4}-\d{2}-\d{2})$`) // dates aren't identifiers
	tokenRE  = regexp.MustCompile(`\[(?:CLIENT|FAMILY|STAFF|ID)(?:_\d+)?\]`)
)

// Doc is one pseudonymised text.
type Doc struct {
	Original string
	Text     string // what the model sees
	spans    []span
}

// span is one replacement: Original[oStart:oEnd] became Text[pStart:pEnd].
type span struct {
	oStart, oEnd, pStart, pEnd int
	token                      string
}

// Apply pseudonymises text. Longer matches win over shorter ones that
// overlap them, so "Mary Smith" is one token, not two.
func (p *Pseudonymiser) Apply(text string) *Doc {
	type hit struct {
		start, end int
		token      string
	}
	var hits []hit
	for _, n := range p.names {
		for _, loc := range n.re.FindAllStringIndex(text, -1) {
			if !wordBoundary(text, loc[0], loc[1]) {
				continue
			}
			if r, _ := utf8.DecodeRuneInString(text[loc[0]:]); n.single && !unicode.IsUpper(r) {
				continue // "will", "may", "rose": ordinary words, not the name
			}
			hits = append(hits, hit{loc[0], loc[1], n.token})
		}
	}
	for _, loc := range emailRE.FindAllStringIndex(text, -1) {
		hits = append(hits, hit{loc[0], loc[1], ""})
	}
	for _, loc := range numberRE.FindAllStringIndex(text, -1) {
		m := text[loc[0]:loc[1]]
		if digits(m) >= 8 && !dateRE.MatchString(m) && wordBoundary(text, loc[0], loc[1]) {
			hits = append(hits, hit{loc[0], loc[1], ""})
		}
	}
	// Text already shaped like a token would be read back as a person:
	// replace it too, with a token that restores to itself.
	for _, loc := range tokenRE.FindAllStringIndex(text, -1) {
		hits = append(hits, hit{loc[0], loc[1], ""})
	}
	slices.SortFunc(hits, func(a, b hit) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return (b.end - b.start) - (a.end - a.start)
	})

	d := &Doc{Original: text}
	var b strings.Builder
	last := 0
	for _, h := range hits {
		if h.start < last {
			continue // overlaps a longer or earlier match
		}
		orig := text[h.start:h.end]
		token := h.token
		if token == "" {
			token = p.idToken(orig)
		}
		if _, ok := p.seen[token]; !ok {
			p.seen[token] = orig
		}
		b.WriteString(text[last:h.start])
		pStart := b.Len()
		b.WriteString(token)
		d.spans = append(d.spans, span{h.start, h.end, pStart, b.Len(), token})
		last = h.end
	}
	b.WriteString(text[last:])
	d.Text = b.String()
	return d
}

func (p *Pseudonymiser) idToken(orig string) string {
	if t, ok := p.ids[orig]; ok {
		return t
	}
	t := fmt.Sprintf("[ID_%d]", len(p.ids)+1)
	p.ids[orig] = t
	return t
}

// Locate finds quote in the pseudonymised text (runs of whitespace match any
// whitespace) and returns the same stretch of the original text. A match that
// starts or ends inside a token takes in the whole of the name it replaced.
func (d *Doc) Locate(quote string) (string, bool) {
	start, end, ok := find(d.Text, quote)
	if !ok {
		return "", false
	}
	return d.Original[d.toOriginal(start, false):d.toOriginal(end, true)], true
}

func (d *Doc) toOriginal(pos int, isEnd bool) int {
	delta := 0
	for _, s := range d.spans {
		if pos <= s.pStart {
			break
		}
		if pos < s.pEnd {
			if isEnd {
				return s.oEnd
			}
			return s.oStart
		}
		delta = s.oEnd - s.pEnd
	}
	return pos + delta
}

// Restore turns model-written text back into real names. Text that appears
// in one of docs (as the rules' payloads do, and model payloads sometimes
// do) is returned exactly as the original has it. Otherwise each token is
// replaced with the name it stood for. A token Octopus never issued is an
// error: the proposal can't be trusted.
func (p *Pseudonymiser) Restore(s string, docs ...*Doc) (string, error) {
	for _, d := range docs {
		if orig, ok := d.Locate(s); ok {
			return orig, nil
		}
	}
	var bad error
	out := tokenRE.ReplaceAllStringFunc(s, func(tok string) string {
		if orig, ok := p.seen[tok]; ok {
			return orig
		}
		if name, ok := p.fallback[tok]; ok {
			return name
		}
		bad = fmt.Errorf("unknown token %s", tok)
		return tok
	})
	if bad != nil {
		return "", bad
	}
	if m := looseTokenRE.FindString(out); m != "" {
		return "", fmt.Errorf("unknown token %s", m)
	}
	return out, nil
}

// looseTokenRE catches tokens the model made up in a slightly different
// shape, such as [CLIENT_1] or [PERSON_2], which would otherwise reach a
// practitioner as written.
var looseTokenRE = regexp.MustCompile(`\[[A-Z]+(?:_\d+)?\]`)

// find is strings.Index where any run of whitespace in quote matches any run
// of whitespace in text.
func find(text, quote string) (start, end int, ok bool) {
	words := strings.Fields(quote)
	if len(words) == 0 {
		return 0, 0, false
	}
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	loc := regexp.MustCompile(strings.Join(words, `\s+`)).FindStringIndex(text)
	if loc == nil {
		return 0, 0, false
	}
	return loc[0], loc[1], true
}

func wordBoundary(text string, start, end int) bool {
	if r, _ := utf8.DecodeLastRuneInString(text[:start]); start > 0 && isWord(r) {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(text[end:]); end < len(text) && isWord(r) {
		return false
	}
	return true
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func digits(s string) int {
	n := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}
