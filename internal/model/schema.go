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
// each one of the offered types with its own payload. Picklists are enums
// of active values, and multi-select picklists are arrays of them (joined
// with ";" when parsed), so most invalid values can't be produced at all.
//
// It sticks to keywords structured-output modes commonly support (type,
// properties, required, additionalProperties, enum, items, anyOf). Lengths
// and ranges are in descriptions; the pipeline enforces them.
//
// Every payload field is required, and one the model has nothing for is
// empty ("" or []): parse drops those. Optional fields would be simpler,
// but Anthropic's structured output allows at most 24 of them in a schema
// (the five types have about 30), and at most 16 nullable ones, so neither
// optional nor nullable fields scale. A field that isn't text (a checkbox,
// a number) is asked for as text when it's optional, so it can be empty.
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
	payload := map[string]any{}
	var required []string
	for _, key := range t.Keys() {
		if registry.IsOwned(key) {
			continue
		}
		fs := fieldSchema(t, key)
		if fs == nil {
			continue
		}
		if !t.FieldMap.Fields[key].Required || t.IsUpdate() {
			fs = emptiable(fs)
		}
		payload[key] = fs
		required = append(required, key)
	}
	props := map[string]any{
		"actionType": map[string]any{"type": "string", "enum": []any{t.Key}},
		"evidence": map[string]any{"type": "string",
			"description": "The words in the note that support this, copied exactly: one continuous passage."},
		"rationale": map[string]any{"type": "string",
			"description": "One short, plain sentence for the practitioner (at most 255 characters)."},
		"confidence": map[string]any{"type": "number",
			"description": "0 to 1: how likely a practitioner is to accept this suggestion."},
		"payload": object(payload, required),
	}
	req := []string{"actionType", "evidence", "rationale", "confidence", "payload"}
	if t.IsUpdate() {
		props["target"] = map[string]any{"type": "string",
			"description": "The handle of the existing " + t.TargetObject + " record to update, e.g. R1."}
		req = append(req, "target")
	}
	return object(props, req)
}

// fieldSchema is the schema for one payload key, or nil if the model can't
// be asked for it.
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

// emptiable lets a field the model has nothing for be given empty: "" for
// text and single picklists, [] for multi-select. A checkbox or number
// becomes text, "" or its value, which parse turns back.
func emptiable(fs map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range fs {
		out[k] = v
	}
	switch fs["type"] {
	case "string":
		if enum, ok := fs["enum"].([]any); ok {
			out["enum"] = append(slices.Clone(enum), "")
		}
	case "boolean":
		out["type"], out["enum"] = "string", []any{"true", "false", ""}
	case "integer", "number":
		out["type"], out["description"] = "string", "A number, or empty."
	}
	return out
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
