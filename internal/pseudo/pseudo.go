// Package pseudo swaps people's names and identifying numbers for tokens
// before text goes to a model, and maps the model's output back.
//
// Names come from Salesforce (the client and the note's author), so mostly
// only names Octopus knows about are replaced. The exception is someone who
// shares the client's surname ("her daughter Susan Whitaker"): they get a
// [FAMILY_n] token, so they aren't mistaken for the client. Other family,
// contacts, nicknames, "Mum" and misspellings get through, as does a
// relative's first name on its own ("Susan said..."). The privacy officer has accepted this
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
	Client  Role = "CLIENT"
	Family  Role = "FAMILY"
	Staff   Role = "STAFF"
	Contact Role = "CONTACT" // named in a record's own fields: a carer, contact person, GP
)

// Person is someone whose name is replaced. Names are the forms to look for
// (see Names); the first is used when the model mentions the person but no
// form of their name appears in the text. Note optionally says who they are
// ("the client's GP", "the client's daughter"), for the prompt to explain
// their token without their name (see Notes).
type Person struct {
	Role  Role
	Names []string
	Note  string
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

// FullNameForms returns the forms of a name held in one field, such as an
// assessment's "Primary Contact Name": the name as written, first name and
// last name. Titles ("Dr Anita Patel"), anything in brackets ("Susan
// Whitaker (daughter)") and anything after " - " ("Anita Patel - 12 High
// St", as a formula field gives it) are left out, so "Dr" or a street never
// becomes a name form.
func FullNameForms(full string) []string {
	if i := strings.Index(full, " - "); i >= 0 {
		full = full[:i]
	}
	if i := strings.IndexAny(full, "(["); i >= 0 {
		full = full[:i]
	}
	words := strings.Fields(strings.NewReplacer(",", " ", ";", " ", "/", " ").Replace(full))
	for len(words) > 0 && notFirstNames[strings.ToLower(strings.TrimSuffix(words[0], "."))] {
		words = words[1:]
	}
	switch len(words) {
	case 0:
		return nil
	case 1:
		return Names(words[0], "")
	}
	return Names(strings.Join(words[:len(words)-1], " "), words[len(words)-1])
}

// Pseudonymiser holds the tokens for one note: the same person gets the same
// token in every text it pseudonymises (the note and its client context).
// It holds health information: never log it.
type Pseudonymiser struct {
	names    []namePattern
	surnames []surnamePattern
	family   int               // FAMILY tokens issued so far
	relative map[string]string // a relative's name (lower case, single spaces) -> token
	fallback map[string]string // token -> the person's first name form
	seen     map[string]string // token -> the first original text it replaced
	ids      map[string]string // original identifier -> token
	address  map[string]string // an address (lower case, single spaces) -> token
	notes    map[string]string // token -> who the person is
}

type namePattern struct {
	token  string
	re     *regexp.Regexp
	single bool // a one-word form: must start with a capital in the text
}

// surnamePattern finds a capitalised word just before a client's surname:
// the client under a title or middle name, or a relative.
type surnamePattern struct {
	token string         // the client's token
	re    *regexp.Regexp // group 1 is the word before the surname
	own   []string       // the client's one-word name forms, lower case
}

// New assigns tokens: [CLIENT] for the first client ([CLIENT_2] and on for
// any more), [FAMILY_1], [STAFF_1] and so on in order. A form shared by two
// people goes to the first of them.
func New(people []Person) *Pseudonymiser {
	p := &Pseudonymiser{fallback: map[string]string{}, seen: map[string]string{}, ids: map[string]string{},
		relative: map[string]string{}, address: map[string]string{}, notes: map[string]string{}}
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
		if person.Note != "" {
			p.notes[token] = person.Note
		}
		if person.Role == Client {
			p.addSurname(token, person.Names)
		}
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
	p.family = count[Family]
	return p
}

// addSurname watches for the client's surname: the last word of their full
// name, when they have one and it's also one of their name forms.
func (p *Pseudonymiser) addSurname(token string, names []string) {
	full := strings.Fields(names[0])
	if len(full) < 2 {
		return
	}
	surname := full[len(full)-1]
	var own []string
	hasSurname := false
	for _, n := range names {
		if strings.Contains(n, " ") {
			continue
		}
		if strings.EqualFold(n, surname) {
			hasSurname = true
		} else {
			own = append(own, strings.ToLower(n))
		}
	}
	if !hasSurname {
		return
	}
	p.surnames = append(p.surnames, surnamePattern{
		token: token,
		re:    regexp.MustCompile(`(\p{Lu}[\p{L}'’-]*)\s+(?i:` + regexp.QuoteMeta(surname) + `)`),
		own:   own,
	})
}

// notFirstNames are capitalised words that can come before a surname
// without being someone's first name: titles, and words that start a
// sentence in a note ("Visited Whitaker at home"). "Mrs Whitaker" is the
// client. A word missing from here gives the client a FAMILY token for that
// mention, which keeps the name hidden but misleads the model, so add to it
// when testing turns one up.
var notFirstNames = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`
		mr mrs ms miss mx dr sir dame madam mister master prof professor nurse sister father fr
		the a an this that these those dear old young poor
		and but or so then also later today yesterday tonight tomorrow this morning afternoon evening
		with for to from by at about after before when while if
		called visited saw met phoned rang rung told asked helped took gave spoke checked reminded
		contacted emailed texted messaged supported assisted found left drove collected dropped
		picked took showered dressed fed bathed transferred escorted accompanied
		client participant customer resident patient`) {
		notFirstNames[w] = true
	}
}

// findRelatives gives a FAMILY token to each "First Surname" in text where
// the surname is the client's and First isn't the client's own name, a
// title, or a middle name (a word right after the client's first name).
func (p *Pseudonymiser) findRelatives(text string) {
	for _, sp := range p.surnames {
		for _, m := range sp.re.FindAllStringSubmatchIndex(text, -1) {
			if !wordBoundary(text, m[0], m[1]) {
				continue
			}
			first := strings.ToLower(text[m[2]:m[3]])
			if notFirstNames[first] || slices.Contains(sp.own, first) || slices.Contains(sp.own, wordBefore(text, m[0])) {
				continue
			}
			full := strings.Join(strings.Fields(text[m[0]:m[1]]), " ")
			key := strings.ToLower(full)
			if _, ok := p.relative[key]; ok || p.knownFullName(full) {
				continue
			}
			p.family++
			token := fmt.Sprintf("[%s_%d]", Family, p.family)
			p.relative[key] = token
			p.fallback[token] = full
			words := strings.Fields(full)
			for i, w := range words {
				words[i] = regexp.QuoteMeta(w)
			}
			p.names = append(p.names, namePattern{token: token, re: regexp.MustCompile(`(?i)` + strings.Join(words, `\s+`))})
		}
	}
}

// knownFullName reports whether name is already the full name of someone
// with a token (a family member Octopus was told about, say).
func (p *Pseudonymiser) knownFullName(name string) bool {
	for _, n := range p.names {
		if loc := n.re.FindStringIndex(name); !n.single && loc != nil && loc[0] == 0 && loc[1] == len(name) {
			return true
		}
	}
	return false
}

// wordBefore returns the word just before pos (after skipping spaces),
// lower case, or "" if there isn't one.
func wordBefore(text string, pos int) string {
	before := strings.TrimRightFunc(text[:pos], unicode.IsSpace)
	if len(before) == len(text[:pos]) {
		return "" // no space: pos isn't the start of a separate word
	}
	i := strings.LastIndexFunc(before, func(r rune) bool { return !isWord(r) })
	return strings.ToLower(before[i+1:])
}

// Notes returns who each person with a Note is, by token, for the prompt to
// explain. It says nothing about anyone's name.
func (p *Pseudonymiser) Notes() map[string]string {
	out := make(map[string]string, len(p.notes))
	for t, n := range p.notes {
		out[t] = n
	}
	return out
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
	tokenRE  = regexp.MustCompile(`\[(?:CLIENT|FAMILY|STAFF|CONTACT|ID|ADDRESS)(?:_\d+)?\]`)
)

// Street addresses become [ADDRESS_n]. They're found by shape, not looked
// up, so an address Salesforce doesn't hold (a GP practice, a daughter's
// house) is caught too:
//   - a street number (with an optional unit: "unit 4/", "4/", "12A",
//     "12-14"), one to three capitalised words, and a street type in any
//     case: "12 High Street", "4/7 Banksia cres". The street's name must be
//     capitalised: in lower case, "walked 2 blocks down the road" would
//     match;
//   - with no number, one to three capitalised words and a capitalised
//     street type that's rarely anything else: "Banksia Crescent", "Main
//     Road". Leading words that only start a sentence ("Then", "At") are
//     left out.
//
// An address is matched within one line, so a number ending one field of a
// form can't join the next field's label.
//
// Suburbs and towns aren't replaced: they rarely identify anyone alone, and
// matter for visits and travel. Neither are street names said on their own
// ("she lives on Banksia").
var (
	numberedAddressRE = regexp.MustCompile(
		`(?:(?i:unit|apartment|apt|flat|villa|u)\.?[ \t]*\d{1,5}[A-Za-z]?[ \t]*[/,]?[ \t]*|\d{1,5}[A-Za-z]?[ \t]*/[ \t]*)?` +
			`\d{1,5}[A-Za-z]?(?:[ \t]*-[ \t]*\d{1,5}[A-Za-z]?)?[ \t]+` +
			`(?:\p{Lu}[\p{L}'’-]*[ \t]+){1,3}` +
			`(?i:street|st|road|rd|avenue|ave|av|crescent|cres|cr|drive|dr|court|ct|place|pl|lane|ln|parade|pde|close|cl|` +
			`way|terrace|tce|boulevard|blvd|highway|hwy|circuit|cct|grove|gr|square|sq|esplanade|esp|mews|rise|row|walk|loop|glen|promenade)\b`)
	namedStreetRE = regexp.MustCompile(
		`(?:\p{Lu}[\p{L}'’-]*[ \t]+){1,3}(?:Street|Road|Avenue|Crescent|Drive|Parade|Terrace|Boulevard|Highway|Circuit|Esplanade|Promenade)\b`)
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
	p.findRelatives(text)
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
	for _, loc := range numberedAddressRE.FindAllStringIndex(text, -1) {
		if wordBoundary(text, loc[0], loc[1]) {
			hits = append(hits, hit{loc[0], loc[1], addressHit})
		}
	}
	for _, loc := range namedStreetRE.FindAllStringIndex(text, -1) {
		start := skipSentenceWords(text, loc[0], loc[1])
		if start < loc[1] && wordBoundary(text, start, loc[1]) {
			hits = append(hits, hit{start, loc[1], addressHit})
		}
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
		switch token {
		case "":
			token = p.idToken(orig)
		case addressHit:
			token = p.addressToken(orig)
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

// addressHit marks a hit as an address until its token is given.
const addressHit = "address"

func (p *Pseudonymiser) addressToken(orig string) string {
	key := strings.ToLower(strings.Join(strings.Fields(orig), " "))
	if t, ok := p.address[key]; ok {
		return t
	}
	t := fmt.Sprintf("[ADDRESS_%d]", len(p.address)+1)
	p.address[key] = t
	return t
}

// skipSentenceWords moves start past leading words of a match that only
// start a sentence or a phrase ("Then Main Road", "At Banksia Crescent"),
// so they stay in the text. It never moves past the last two words (a name
// and the street type).
func skipSentenceWords(text string, start, end int) int {
	for {
		word, rest, ok := strings.Cut(text[start:end], " ")
		if !ok || !notFirstNames[strings.ToLower(word)] || len(strings.Fields(rest)) < 2 {
			return start
		}
		start = end - len(strings.TrimLeft(rest, " "))
	}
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
