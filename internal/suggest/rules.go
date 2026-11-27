package suggest

import (
	"context"
	"regexp"
	"strings"

	"octopus/internal/registry"
)

// Rule proposes one action type when its pattern matches a sentence.
type Rule struct {
	ActionType string
	Pattern    *regexp.Regexp
	Rationale  string
	// Payload builds the proposed payload from the matching sentence.
	Payload func(sentence string, t *registry.ActionType) map[string]any
}

// Rules is a keyword-matching suggester. It's a stand-in for the model: good
// enough to exercise the pipeline, not good enough for practitioners, so its
// suggestions are written in Shadow status (see pipeline).
type Rules struct {
	Rules []Rule
}

var fallPattern = regexp.MustCompile(`(?i)\b(fell|fall|falls|fallen|falling|slipped|tripped|found on the floor)\b`)

// DefaultRules returns the dummy rule set. Each rule proposes at most once
// per note, so a note mentioning a fall and an ambulance gets two clinical
// events (and one risk).
func DefaultRules() *Rules {
	return &Rules{Rules: []Rule{
		{
			ActionType: "CREATE_RISK",
			Pattern:    fallPattern,
			Rationale:  "The note mentions a fall or near fall.",
			Payload: func(sentence string, t *registry.ActionType) map[string]any {
				p := map[string]any{"details": sentence}
				if c := firstContaining(t.AllowedValues("category"), "fall"); c != "" {
					p["category"] = c
				}
				return p
			},
		},
		clinicalEvent(fallPattern, "Fall", "The note mentions a fall."),
		clinicalEvent(regexp.MustCompile(`(?i)\b(admitted to|taken to|transferred to) (the )?(hospital|ED|emergency)\b|\bambulance\b`),
			"Unplanned Hospital Admission", "The note mentions a hospital admission or ambulance."),
		clinicalEvent(regexp.MustCompile(`(?i)\b(choked|choking|coughing while (eating|drinking))\b`),
			"Dysphagia/Choking Event", "The note mentions choking."),
	}}
}

// clinicalEvent proposes CLINICAL_EVENT with a fixed category. If the
// category isn't an active picklist value, validation drops the proposal.
func clinicalEvent(pattern *regexp.Regexp, category, rationale string) Rule {
	return Rule{
		ActionType: "CLINICAL_EVENT",
		Pattern:    pattern,
		Rationale:  rationale,
		Payload: func(sentence string, _ *registry.ActionType) map[string]any {
			return map[string]any{"category": category, "detail": sentence}
		},
	}
}

func (r *Rules) Model() string         { return "rules" }
func (r *Rules) PromptVersion() string { return "rules-3" }

// Suggest proposes at most one action per rule, using the first sentence the
// rule matches.
func (r *Rules) Suggest(_ context.Context, in Input) ([]Proposal, error) {
	var out []Proposal
	sentences := Sentences(in.Text)
	for _, rule := range r.Rules {
		t, ok := in.Types[rule.ActionType]
		if !ok {
			continue
		}
		for _, s := range sentences {
			if rule.Pattern.MatchString(s) {
				out = append(out, Proposal{
					ActionType: rule.ActionType,
					Payload:    rule.Payload(s, t),
					Evidence:   s,
					Rationale:  rule.Rationale,
					Confidence: 0.5,
				})
				break
			}
		}
	}
	return out, nil
}

var sentenceEnd = regexp.MustCompile(`[.!?]+(\s|$)|\n`)

// Sentences splits text into trimmed sentences, each a substring of text.
func Sentences(text string) []string {
	var out []string
	start := 0
	for _, loc := range sentenceEnd.FindAllStringIndex(text, -1) {
		if s := strings.TrimSpace(text[start:loc[1]]); s != "" {
			out = append(out, s)
		}
		start = loc[1]
	}
	if s := strings.TrimSpace(text[start:]); s != "" {
		out = append(out, s)
	}
	return out
}

func firstContaining(values []string, sub string) string {
	for _, v := range values {
		if strings.Contains(strings.ToLower(v), sub) {
			return v
		}
	}
	return ""
}
