package model

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"octopus/internal/registry"
	"octopus/internal/registry/registrytest"
	"octopus/internal/salesforce"
	"octopus/internal/suggest"
)

func sourceTypes() []*registry.ActionType {
	return offered(registrytest.Registry(registry.ModeShadow), nil)
}

func props(t *testing.T, schema map[string]any, path ...string) map[string]any {
	t.Helper()
	cur := schema
	for _, p := range path {
		next, ok := cur["properties"].(map[string]any)[p].(map[string]any)
		if !ok {
			t.Fatalf("no %q in schema at %v", p, path)
		}
		cur = next
	}
	return cur
}

func TestSchemaFromSourceRegistry(t *testing.T) {
	types := sourceTypes()
	if len(types) != 3 || types[0].Key != "CLINICAL_EVENT" || types[1].Key != "CREATE_GOAL" || types[2].Key != "CREATE_RISK" {
		t.Fatalf("offered %v", types)
	}
	schema := Schema(types)
	if _, err := json.Marshal(schema); err != nil {
		t.Fatal(err)
	}
	variants := props(t, schema, "suggestions")["items"].(map[string]any)["anyOf"].([]any)
	byKey := map[string]map[string]any{}
	for _, v := range variants {
		v := v.(map[string]any)
		key := props(t, v, "actionType")["enum"].([]any)[0].(string)
		byKey[key] = props(t, v, "payload")
		if v["additionalProperties"] != false {
			t.Errorf("%s allows extra properties", key)
		}
	}

	risk := byKey["CREATE_RISK"]
	fields := risk["properties"].(map[string]any)
	for _, owned := range []string{"dateAdded", "assessedBy"} {
		if _, ok := fields[owned]; ok {
			t.Errorf("risk schema asks the model for %s", owned)
		}
	}
	// Every field is required (Anthropic limits optional ones); a field
	// that's optional in the registry can be empty, a required one can't.
	if len(risk["required"].([]string)) != len(fields) {
		t.Errorf("risk required %v", risk["required"])
	}
	cat := fields["category"].(map[string]any)
	if cat["type"] != "array" || !slices.Contains(cat["items"].(map[string]any)["enum"].([]any), any("Falls")) {
		t.Errorf("risk category %v", cat)
	}
	if enum, _ := fields["impact"].(map[string]any)["enum"].([]any); !slices.Contains(enum, any("")) {
		t.Errorf("optional picklist can't be empty: %v", fields["impact"])
	}
	if sens := fields["sensitive"].(map[string]any); sens["type"] != "string" || !slices.Equal(sens["enum"].([]any), []any{"true", "false", ""}) {
		t.Errorf("optional checkbox %v", sens)
	}

	event := byKey["CLINICAL_EVENT"]["properties"].(map[string]any)
	if _, ok := event["reportedBy"]; ok {
		t.Error("event schema asks for reportedBy")
	}
	if !slices.Contains(event["category"].(map[string]any)["enum"].([]any), any("Fall")) {
		t.Errorf("event category %v", event["category"])
	}
}

// Anything that matches the schema, once parsed and given Octopus's own
// fields, passes the registry's validation: the schema and the validator
// agree. Each field gets the first allowed value (or a simple one).
func TestSchemaAgreesWithValidation(t *testing.T) {
	for _, typ := range sourceTypes() {
		payload := map[string]any{}
		for key, f := range props(t, typeSchema(typ), "payload")["properties"].(map[string]any) {
			f := f.(map[string]any)
			switch f["type"] {
			case "array":
				payload[key] = []any{f["items"].(map[string]any)["enum"].([]any)[0]}
			case "boolean":
				payload[key] = true
			case "integer", "number":
				payload[key] = 1.0
			default:
				if enum, ok := f["enum"].([]any); ok {
					payload[key] = enum[0]
				} else if strings.Contains(f["description"].(string), "YYYY-MM-DD") {
					payload[key] = "2026-11-26"
				} else {
					payload[key] = "text"
				}
			}
		}
		out, _ := json.Marshal(map[string]any{"suggestions": []any{map[string]any{
			"actionType": typ.Key, "evidence": "e", "rationale": "r", "confidence": 0.5, "payload": payload}}})
		got, err := parse(out, registry.Registry{typ.Key: typ})
		if err != nil {
			t.Fatal(err)
		}
		p := got[0].Payload
		for _, k := range typ.Keys() {
			if registry.IsOwned(k) && strings.HasPrefix(k, "date") {
				p[k] = "2026-11-26"
			}
		}
		if _, problems := typ.ValidatePayload(p); len(problems) > 0 {
			t.Errorf("%s: schema-valid payload fails validation: %v", typ.Key, problems)
		}
	}
}

func TestOffered(t *testing.T) {
	reg := registrytest.Registry(registry.ModeShadow)

	upd := *reg["CREATE_RISK"]
	upd.Key, upd.Operation = "UPDATE_RISK", "Update"
	reg["UPDATE_RISK"] = &upd

	lookup := *reg["CREATE_RISK"]
	lookup.Key = "NEEDS_LOOKUP"
	lookup.FieldMap.Fields = map[string]registry.FieldConfig{"who": {Field: "Assessed_By_External__c", Required: true}}
	lookup.Specs = map[string]salesforce.FieldDescribe{"who": {Name: "Assessed_By_External__c", Type: "reference"}}
	reg["NEEDS_LOOKUP"] = &lookup

	keys := func(ts []*registry.ActionType) []string {
		var out []string
		for _, t := range ts {
			out = append(out, t.Key)
		}
		return out
	}
	// No risks on file: nothing to update. A required lookup can't be asked for.
	if got := keys(offered(reg, nil)); !slices.Equal(got, []string{"CLINICAL_EVENT", "CREATE_GOAL", "CREATE_RISK"}) {
		t.Errorf("offered %v", got)
	}
	recs := []suggest.Record{{Handle: "R1", Object: "Risk__c", Summary: "Category: Falls"}}
	if got := keys(offered(reg, recs)); !slices.Equal(got, []string{"CLINICAL_EVENT", "CREATE_GOAL", "CREATE_RISK", "UPDATE_RISK"}) {
		t.Errorf("offered with a risk %v", got)
	}
	s := typeSchema(&upd)
	pl := props(t, s, "payload")
	if !slices.Contains(s["required"].([]string), "target") || len(pl["required"].([]string)) != len(pl["properties"].(map[string]any)) {
		t.Errorf("update schema %v", s)
	}
}

func TestPrompts(t *testing.T) {
	sys := SystemPrompt(sourceTypes())
	for _, want := range []string{
		"CREATE_RISK: New Risk (create a Risk__c record)",
		"  category (required): one or more of: ",
		"CLINICAL_EVENT: New clinical event (create a Clinicial_Indicator__c record)",
		"Fall | ",
		"[CLIENT] is the client",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q:\n%s", want, sys)
		}
	}
	for _, owned := range []string{"dateAdded", "assessedBy", "reportedBy", "dateReported"} {
		if strings.Contains(sys, owned) {
			t.Errorf("system prompt mentions %s", owned)
		}
	}

	user := UserMessage(suggest.Input{Text: "[CLIENT] fell.", Kind: "session note", Context: []suggest.Record{
		{Handle: "R1", Object: "Risk__c", Summary: "Category: Falls;\n\n  Status: Current"}}})
	if !strings.Contains(user, "R1 (Risk__c):\n  Category: Falls;\n  Status: Current\n</records>") ||
		!strings.HasSuffix(user, "The session note:\n<record>\n[CLIENT] fell.\n</record>") {
		t.Errorf("user message:\n%s", user)
	}
	if strings.Contains(user, "reassessment") {
		t.Error("a note called a reassessment")
	}
	user = UserMessage(suggest.Input{Text: "Recent Falls Details: Fell.", Kind: "allied health assessment", Form: true, Previous: "2026-08-14"})
	if !strings.Contains(user, "This is a reassessment. The client's previous allied health assessment is dated 2026-08-14.\n\nThe allied health assessment:\n<record>") {
		t.Errorf("reassessment message:\n%s", user)
	}
}

type fakeClient struct {
	out  string
	err  error
	reqs []Request
}

func (f *fakeClient) Model() string { return "fake-model" }
func (f *fakeClient) Complete(_ context.Context, r Request) (Response, error) {
	f.reqs = append(f.reqs, r)
	return Response{Output: []byte(f.out)}, f.err
}

func TestSuggester(t *testing.T) {
	reg := registrytest.Registry(registry.ModeShadow)
	c := &fakeClient{out: `{"suggestions":[{"actionType":"CREATE_RISK","evidence":"[CLIENT] fell.","rationale":"A fall.",
		"confidence":0.8,"payload":{"category":["Falls","Mobility"],"details":"[CLIENT] fell."}}]}`}
	s := &Suggester{Client: c}
	got, err := s.Suggest(context.Background(), suggest.Input{Text: "[CLIENT] fell.", Types: reg})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Payload["category"] != "Falls;Mobility" || got[0].Confidence != 0.8 || got[0].Evidence != "[CLIENT] fell." {
		t.Errorf("proposals %+v", got)
	}
	if s.Model() != "fake-model" || s.PromptVersion() != PromptVersion || c.reqs[0].MaxTokens != DefaultMaxTokens {
		t.Error("model, version or defaults")
	}

	c.out = `{"suggestions":[{"evidence":"Mary Smith fell`
	if _, err := s.Suggest(context.Background(), suggest.Input{Text: "x", Types: reg}); !errors.Is(err, ErrBadOutput) ||
		strings.Contains(err.Error(), "Mary") {
		t.Errorf("bad output: %v", err)
	}

	c.err = &Error{Status: 529, Kind: "overloaded", Retryable: RetryableStatus(529)}
	_, err = s.Suggest(context.Background(), suggest.Input{Text: "x", Types: reg})
	var me *Error
	if !errors.As(err, &me) || !me.Transient() || err.Error() != "model 529 overloaded" {
		t.Errorf("provider error: %v", err)
	}

	// Nothing to offer: no call.
	c.reqs = nil
	if got, err := s.Suggest(context.Background(), suggest.Input{Text: "x", Types: registry.Registry{}}); got != nil || err != nil || len(c.reqs) != 0 {
		t.Error("called the model with no types")
	}
}

// UPDATE_RISK from source: offered only when the client has a risk, needs a
// target, requires no field, and never touches who assessed the risk or
// when it was added.
func TestUpdateRiskFromSource(t *testing.T) {
	reg := registrytest.Registry(registry.ModeShadow)
	if got := offered(reg, nil); slices.ContainsFunc(got, func(t *registry.ActionType) bool { return t.Key == "UPDATE_RISK" }) {
		t.Error("UPDATE_RISK offered with no risks in context")
	}
	types := offered(reg, []suggest.Record{{Handle: "R1", Object: "Risk__c"}})
	var upd map[string]any
	for _, v := range Schema(types)["properties"].(map[string]any)["suggestions"].(map[string]any)["items"].(map[string]any)["anyOf"].([]any) {
		v := v.(map[string]any)
		if props(t, v, "actionType")["enum"].([]any)[0] == "UPDATE_RISK" {
			upd = v
		}
	}
	if upd == nil {
		t.Fatal("UPDATE_RISK not offered with a risk in context")
	}
	if !slices.Contains(upd["required"].([]string), "target") {
		t.Error("update doesn't require a target")
	}
	payload := props(t, upd, "payload")
	fields := payload["properties"].(map[string]any)
	if req := payload["required"].([]string); len(req) != len(fields) {
		t.Errorf("update requires %v", req)
	}
	for k, f := range fields { // all present, but each can be empty
		f := f.(map[string]any)
		if enum, ok := f["enum"].([]any); ok && !slices.Contains(enum, any("")) {
			t.Errorf("update field %s can't be empty", k)
		}
	}
	for _, never := range []string{"dateAdded", "assessedBy", "sensitive"} {
		if _, ok := fields[never]; ok {
			t.Errorf("update can change %s", never)
		}
	}
	if _, ok := fields["controlMeasures"]; !ok {
		t.Error("update can't change control measures")
	}
}

// The model gives every field; empty ones are dropped, and a checkbox or
// number asked for as text is turned back.
func TestParseEmptyFields(t *testing.T) {
	reg := registrytest.Registry(registry.ModeShadow)
	out := `{"suggestions":[{"actionType":"CREATE_RISK","evidence":"e","rationale":"r","confidence":0.5,"payload":{
	  "details":"Fell.","category":["Falls"],"whoIsAtRisk":"","impact":"","sensitive":"true","impactedActivity":"  ","controlMeasures":""}},
	  {"actionType":"CREATE_GOAL","evidence":"e","rationale":"r","confidence":0.5,"payload":{"goal":"Walk.","reablement":"false","relatedTo":[]}}]}`
	got, err := parse([]byte(out), reg)
	if err != nil {
		t.Fatal(err)
	}
	risk, goal := got[0].Payload, got[1].Payload
	if len(risk) != 3 || risk["details"] != "Fell." || risk["category"] != "Falls" || risk["sensitive"] != true {
		t.Errorf("risk payload %v", risk)
	}
	if len(goal) != 2 || goal["reablement"] != false {
		t.Errorf("goal payload %v", goal)
	}
}
