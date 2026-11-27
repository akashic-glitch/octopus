package registry

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

// ValidatePayload checks a payload against the type's field map and the
// target fields, mirroring SuggestionService.buildRecord: unknown keys,
// missing required fields (on Create), inactive picklist values, over-length
// text and badly formed values are all rejected. Blank values are dropped.
//
// It returns the cleaned payload, or the reasons it was rejected. Reasons
// name payload keys only, never values, so they're safe to log.
func (t *ActionType) ValidatePayload(payload map[string]any) (map[string]any, []string) {
	var problems []string
	clean := map[string]any{}

	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, ok := t.FieldMap.Fields[k]; !ok {
			problems = append(problems, fmt.Sprintf("unexpected field %q", k))
		}
	}
	for _, k := range t.Keys() {
		cfg := t.FieldMap.Fields[k]
		raw, present := payload[k]
		if !present || isBlank(raw) {
			if cfg.Required && !t.IsUpdate() {
				problems = append(problems, fmt.Sprintf("%q is required", k))
			}
			continue
		}
		v, ok := Coerce(t.Specs[k], raw)
		if !ok {
			problems = append(problems, fmt.Sprintf("%q has an invalid value", k))
			continue
		}
		clean[k] = v
	}
	if len(problems) > 0 {
		return nil, problems
	}
	return clean, nil
}

func isBlank(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) == ""
}

// apexLen is a string's length as Apex counts it (UTF-16 code units).
func apexLen(s string) int { return len(utf16.Encode([]rune(s))) }

func isDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

func isDateTime(s string) bool {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000-0700"} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9]{15}([a-zA-Z0-9]{3})?$`)

func isID(s string) bool { return idPattern.MatchString(s) }
