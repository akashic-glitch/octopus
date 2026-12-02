// Package registry holds the Suggestion_Action_Type__mdt entries Octopus may
// propose, with the target fields' describe metadata, and validates proposed
// payloads the same way SuggestionService.apply does in Salesforce.
package registry

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"octopus/internal/salesforce"
)

// Modes in Suggestion_Action_Type__mdt.Mode__c.
const (
	ModeOff    = "Off"
	ModeShadow = "Shadow"
	ModeLive   = "Live"
)

// FieldConfig is one entry in a field map's "fields".
type FieldConfig struct {
	Field    string `json:"field"`
	Required bool   `json:"required"`
	// Values, for a picklist, limits the type to some of the field's
	// values (CREATE_INCIDENT leaves out Incident_Type__c's "Complaint").
	// Empty: every active value. Octopus only: Salesforce's apply accepts
	// any active value, so a practitioner can still choose another.
	Values []string `json:"values"`
}

// FieldMap is the parsed Field_Map__c JSON.
type FieldMap struct {
	Fields      map[string]FieldConfig `json:"fields"`
	ClientField string                 `json:"clientField"`
	SourceField string                 `json:"sourceField"`
	OwnerQueue  string                 `json:"ownerQueue"`
	Defaults    map[string]any         `json:"defaults"`
}

// ActionType is one registry entry, joined with its target fields' describe.
type ActionType struct {
	Key                 string // DeveloperName, e.g. CREATE_RISK
	Label               string
	TargetObject        string
	Operation           string // Create or Update
	Mode                string
	ConfidenceThreshold float64
	// Sources are the source objects the type may be proposed for (from
	// Sources__c). Empty: every source.
	Sources  []Source
	FieldMap FieldMap
	// Specs maps payload key → the target field's describe. Every key in
	// FieldMap.Fields has a spec, or the type isn't loaded (see Build).
	Specs map[string]salesforce.FieldDescribe
}

// OwnedKeys are payload keys Octopus fills itself from the source record
// (its date, and its author's Staff__c record), in any type whose field map
// has them. A suggester's value for them is ignored, and a model isn't asked
// for them.
var OwnedKeys = []string{"dateAdded", "dateReported", "assessedBy", "reportedBy", "addedBy", "reportingStaff"}

// IsOwned reports whether Octopus fills key itself (see OwnedKeys).
func IsOwned(key string) bool { return slices.Contains(OwnedKeys, key) }

func (t *ActionType) IsUpdate() bool { return t.Operation == "Update" }

// Source is one entry of Sources__c: a source object's API name, with
// ":reassessment" after it when the type may be proposed only for a
// reassessment (a client's assessment after their first).
type Source struct {
	Object       string
	Reassessment bool
}

// reassessmentSuffix marks a Sources__c entry as reassessments only.
const reassessmentSuffix = ":reassessment"

// AppliesTo reports whether the type may be proposed for a record of the
// given source object; reassessment says whether the record is an
// assessment after the client's first.
func (t *ActionType) AppliesTo(object string, reassessment bool) bool {
	return len(t.Sources) == 0 || slices.ContainsFunc(t.Sources, func(s Source) bool {
		return strings.EqualFold(s.Object, object) && (reassessment || !s.Reassessment)
	})
}

// For returns the types that may be proposed for a record of the given
// source object (see AppliesTo).
func (r Registry) For(object string, reassessment bool) Registry {
	out := Registry{}
	for k, t := range r {
		if t.AppliesTo(object, reassessment) {
			out[k] = t
		}
	}
	return out
}

// Keys returns the payload keys in a stable order.
func (t *ActionType) Keys() []string {
	keys := make([]string, 0, len(t.FieldMap.Fields))
	for k := range t.FieldMap.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// AllowedValues returns the active picklist values for a payload key, or nil
// if the field isn't a picklist.
func (t *ActionType) AllowedValues(key string) []string {
	spec, ok := t.Specs[key]
	if !ok || (spec.Type != "picklist" && spec.Type != "multipicklist") {
		return nil
	}
	var vals []string
	for _, v := range spec.PicklistValues {
		if v.Active {
			vals = append(vals, v.Value)
		}
	}
	return vals
}

// Registry is the set of action types Octopus may propose (Mode Shadow or Live).
type Registry map[string]*ActionType

// Row is a Suggestion_Action_Type__mdt record as queried.
type Row struct {
	DeveloperName           string   `json:"DeveloperName"`
	MasterLabel             string   `json:"MasterLabel"`
	Target_Object__c        string   `json:"Target_Object__c"`
	Operation__c            string   `json:"Operation__c"`
	Field_Map__c            string   `json:"Field_Map__c"`
	Mode__c                 string   `json:"Mode__c"`
	Confidence_Threshold__c *float64 `json:"Confidence_Threshold__c"`
	Sources__c              *string  `json:"Sources__c"`
}

// Query selects the entries Octopus may propose. SOQL, not getInstance, so
// the long-text field map isn't truncated.
const Query = `SELECT DeveloperName, MasterLabel, Target_Object__c, Operation__c, Field_Map__c, Mode__c, Confidence_Threshold__c, Sources__c ` +
	`FROM Suggestion_Action_Type__mdt WHERE Mode__c IN ('Shadow', 'Live')`

// Build joins registry rows with target-object describes. An entry that is
// misconfigured (bad JSON, unknown or invisible field) is left out, and a
// problem is returned for it, so one bad entry doesn't stop the others.
// Problems name only metadata (type keys and field names), so they're safe
// to log.
func Build(rows []Row, describes map[string]salesforce.ObjectDescribe) (Registry, []string) {
	reg := Registry{}
	var problems []string
	for _, r := range rows {
		if r.Mode__c != ModeShadow && r.Mode__c != ModeLive {
			continue
		}
		t, errs, warns := buildOne(r, describes[r.Target_Object__c])
		problems = append(problems, warns...)
		if len(errs) > 0 {
			problems = append(problems, errs...)
			continue
		}
		reg[t.Key] = t
	}
	return reg, problems
}

func buildOne(r Row, d salesforce.ObjectDescribe) (t *ActionType, errs, warns []string) {
	fail := func(format string, args ...any) {
		errs = append(errs, r.DeveloperName+": "+fmt.Sprintf(format, args...))
	}
	t = &ActionType{
		Key:          r.DeveloperName,
		Label:        r.MasterLabel,
		TargetObject: r.Target_Object__c,
		Operation:    r.Operation__c,
		Mode:         r.Mode__c,
		Specs:        map[string]salesforce.FieldDescribe{},
	}
	if r.Confidence_Threshold__c != nil {
		t.ConfidenceThreshold = *r.Confidence_Threshold__c
	}
	if r.Sources__c != nil {
		for _, src := range strings.Split(*r.Sources__c, ",") {
			src = strings.TrimSpace(src)
			object, qualifier, qualified := strings.Cut(src, ":")
			object = strings.TrimSpace(object)
			switch {
			case object == "":
			case !qualified:
				t.Sources = append(t.Sources, Source{Object: object})
			case strings.EqualFold(":"+strings.TrimSpace(qualifier), reassessmentSuffix):
				t.Sources = append(t.Sources, Source{Object: object, Reassessment: true})
			default:
				// Left out, so the type isn't proposed for that source
				// rather than proposed more widely than meant.
				warns = append(warns, fmt.Sprintf("%s: Sources__c entry %q has an unknown qualifier; it's ignored", r.DeveloperName, src))
			}
		}
	}
	if err := json.Unmarshal([]byte(r.Field_Map__c), &t.FieldMap); err != nil {
		fail("field map is not valid JSON")
		return t, errs, warns
	}
	if len(t.FieldMap.Fields) == 0 {
		fail(`field map has no "fields"`)
	}
	if len(d.Fields) == 0 {
		fail("no describe for %s (missing object or no read access)", r.Target_Object__c)
		return t, errs, warns
	}
	byName := map[string]salesforce.FieldDescribe{}
	for _, f := range d.Fields {
		byName[f.Name] = f
	}
	for key, cfg := range t.FieldMap.Fields {
		f, ok := byName[cfg.Field]
		if !ok {
			fail("field %s.%s not found or not readable by the integration user", r.Target_Object__c, cfg.Field)
			continue
		}
		if len(cfg.Values) > 0 {
			var w []string
			f, w = limitValues(f, cfg.Values)
			for _, v := range w {
				warns = append(warns, fmt.Sprintf("%s: %s value %q isn't an active picklist value of %s.%s", r.DeveloperName, key, v, r.Target_Object__c, cfg.Field))
			}
		}
		t.Specs[key] = f
	}
	// Apex sets defaults through the same coercion, which turns an invalid
	// value into null without an error. Warn so the registry gets fixed.
	for name, val := range t.FieldMap.Defaults {
		f, ok := byName[name]
		if !ok {
			warns = append(warns, fmt.Sprintf("%s: default field %s.%s not found", r.DeveloperName, r.Target_Object__c, name))
			continue
		}
		if _, ok := Coerce(f, val); !ok {
			warns = append(warns, fmt.Sprintf("%s: default for %s.%s is not a valid value; Salesforce will leave it blank", r.DeveloperName, r.Target_Object__c, name))
		}
	}
	return t, errs, warns
}

// limitValues returns the field with only the listed picklist values
// active, so the prompt, the schema and validation all offer just those.
// It also returns any listed value that isn't an active value of the field.
func limitValues(f salesforce.FieldDescribe, values []string) (salesforce.FieldDescribe, []string) {
	var missing []string
	for _, v := range values {
		if !slices.Contains(active(f), v) {
			missing = append(missing, v)
		}
	}
	pv := make([]salesforce.PicklistValue, len(f.PicklistValues))
	for i, v := range f.PicklistValues {
		v.Active = v.Active && slices.Contains(values, v.Value)
		pv[i] = v
	}
	f.PicklistValues = pv
	return f, missing
}

// Coerce checks raw against a field's type the way SuggestionService.coerce
// does, and returns the value to store in the payload.
func Coerce(f salesforce.FieldDescribe, raw any) (any, bool) {
	if b, ok := raw.(bool); ok && f.Type == "boolean" {
		return b, true
	}
	text := strings.TrimSpace(fmt.Sprint(raw))
	switch f.Type {
	case "boolean":
		switch strings.ToLower(text) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
		return nil, false
	case "date":
		if isDate(text) {
			return text, true
		}
		return nil, false
	case "datetime":
		if isDateTime(text) {
			return text, true
		}
		return nil, false
	case "int", "double", "currency", "percent":
		if _, ok := raw.(float64); ok {
			return raw, true
		}
		var n json.Number = json.Number(text)
		if _, err := n.Float64(); err != nil {
			return nil, false
		}
		return text, true
	case "reference", "id":
		if isID(text) {
			return text, true
		}
		return nil, false
	case "picklist":
		if slices.Contains(active(f), text) {
			return text, true
		}
		return nil, false
	case "multipicklist":
		vals := active(f)
		for _, v := range strings.Split(text, ";") {
			if !slices.Contains(vals, strings.TrimSpace(v)) {
				return nil, false
			}
		}
		return text, true
	default:
		// Text of every kind. Reject rather than truncate clinical text.
		if f.Length > 0 && apexLen(text) > f.Length {
			return nil, false
		}
		return text, true
	}
}

func active(f salesforce.FieldDescribe) []string {
	var vals []string
	for _, v := range f.PicklistValues {
		if v.Active {
			vals = append(vals, v.Value)
		}
	}
	return vals
}
