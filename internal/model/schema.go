package model

import (
	"slices"
	"strconv"

	"octopus/internal/registry"
	"octopus/internal/suggest"
)

// offered returns the action types the model can be asked about, in key
// order. A type is left out if the model couldn't fill it: a required field
// it can't be asked for (a lookup, or a picklist with no active values), or
// an Update type with none of its records in the client context.
func offered(types registry.Registry, records []suggest.Record) []*registry.ActionType {
	var out []*registry.ActionType
	for _, k := range sortedKeys(types) {
		t := types[k]
		ok := true
		for _, key := range t.Keys() {
			if t.FieldMap.Fields[key].Required && !t.IsUpdate() && !registry.IsOwned(key) && fieldSchema(t, key) == nil {
				ok = false
			}
		}
		if t.IsUpdate() && !slices.ContainsFunc(records, func(r suggest.Record) bool { return r.Object == t.TargetObject }) {
			ok = false
		}
		if ok {
			out = append(out, t)
		}
	}
	return out
}

// Schema is the JSON Schema for the model's output: a list of suggestions,
// each one of the offered types. A payload is a list of field/value pairs,
// the field one of the type's keys and the value text; the menu in the
// system prompt says what each field takes, and the pipeline validates
// every value against the registry before anything is written.
//
// A payload isn't an object with a property per field because Anthropic's
// structured output compiles the schema into a grammar with size limits:
// at most 24 optional and 16 nullable fields, and a grammar too large with
// more than about 45 payload fields in all (six of the seven types fitted;
// all seven didn't). Pairs keep the grammar small however many types and
// fields there are, and let the model give only the fields it has, in any
// order. The cost is that picklist values aren't enforced by the schema.
//
// It sticks to keywords structured-output modes commonly support (type,
// properties, required, additionalProperties, enum, items, anyOf).
func Schema(types []*registry.ActionType) map[string]any {
	variants := make([]any, 0, len(types))
	for _, t := range types {
		variants = append(variants, typeSchema(t))
	}
	items := map[string]any{"anyOf": variants}
	if len(variants) == 1 {
		items = variants[0].(map[string]any)
	}
	return object(map[string]any{
		"suggestions": map[string]any{"type": "array", "items": items},
	}, []string{"suggestions"})
}

func typeSchema(t *registry.ActionType) map[string]any {
	var fields []any
	for _, key := range askable(t) {
		fields = append(fields, key)
	}
	pair := object(map[string]any{
		"field": map[string]any{"type": "string", "enum": fields},
		"value": map[string]any{"type": "string"},
	}, []string{"field", "value"})
	props := map[string]any{
		"actionType": map[string]any{"type": "string", "enum": []any{t.Key}},
		"evidence": map[string]any{"type": "string",
			"description": "The words in the note that support this, copied exactly: one continuous passage."},
		"rationale": map[string]any{"type": "string",
			"description": "One short, plain sentence for the practitioner (at most 255 characters)."},
		"confidence": map[string]any{"type": "number",
			"description": "0 to 1: how likely a practitioner is to accept this suggestion."},
		"payload": map[string]any{"type": "array", "items": pair,
			"description": "The fields the record tells you about, each once, as field/value pairs."},
	}
	req := []string{"actionType", "evidence", "rationale", "confidence", "payload"}
	if t.IsUpdate() {
		props["target"] = map[string]any{"type": "string",
			"description": "The handle of the existing " + t.TargetObject + " record to update, e.g. R1."}
		req = append(req, "target")
	}
	return object(props, req)
}

// askable is the type's payload keys the model is asked for, in key order:
// not those Octopus fills, nor those it can't give (see fieldSchema).
func askable(t *registry.ActionType) []string {
	var out []string
	for _, key := range t.Keys() {
		if !registry.IsOwned(key) && fieldSchema(t, key) != nil {
			out = append(out, key)
		}
	}
	return out
}

// fieldSchema describes one payload key for the prompt's menu, or is nil if
// the model can't be asked for it (a lookup, or a picklist with no values).
func fieldSchema(t *registry.ActionType, key string) map[string]any {
	spec := t.Specs[key]
	switch spec.Type {
	case "picklist", "multipicklist":
		vals := t.AllowedValues(key)
		if len(vals) == 0 {
			return nil
		}
		enum := make([]any, len(vals))
		for i, v := range vals {
			enum[i] = v
		}
		if spec.Type == "multipicklist" {
			return map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": enum},
				"description": "One or more of the listed values."}
		}
		return map[string]any{"type": "string", "enum": enum}
	case "boolean":
		return map[string]any{"type": "boolean"}
	case "date":
		return map[string]any{"type": "string", "description": "A date, YYYY-MM-DD."}
	case "datetime":
		return map[string]any{"type": "string", "description": "A date and time, RFC 3339."}
	case "int":
		return map[string]any{"type": "integer"}
	case "double", "currency", "percent":
		return map[string]any{"type": "number"}
	case "reference", "id":
		return nil // the model never sees record Ids
	default:
		fs := map[string]any{"type": "string"}
		if spec.Length > 0 {
			fs["description"] = "Plain text, at most " + strconv.Itoa(spec.Length) + " characters."
		}
		return fs
	}
}

func object(props map[string]any, required []string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func sortedKeys(types registry.Registry) []string {
	keys := make([]string, 0, len(types))
	for k := range types {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
