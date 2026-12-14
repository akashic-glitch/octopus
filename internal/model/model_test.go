package model

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"octopus/internal/llm"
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

// payloadFields is the field names a type's payload pairs can name.
func payloadFields(t *testing.T, variant map[string]any) []string {
	t.Helper()
	pair := props(t, variant, "payload")["items"].(map[string]any)
	if !slices.Equal(pair["required"].([]string), []string{"field", "value"}) || pair["additionalProperties"] != false {
		t.Errorf("pair schema %v", pair)
	}
	var out []string
	for _, f := range props(t, pair, "field")["enum"].([]any) {
		out = append(out, f.(string))
	}
	return out
}

func TestSchemaFromSourceRegistry(t *testing.T) {
	types := sourceTypes()
	var keys []string
	for _, t := range types {
		keys = append(keys, t.Key)
	}
	if !slices.Equal(keys, []string{"CLINICAL_EVENT", "CREATE_COMPLAINT", "CREATE_GOAL", "CREATE_INCIDENT", "CREATE_RISK"}) {
		t.Fatalf("offered %v", keys)
	}
	schema := Schema(types)
	if _, err := json.Marshal(schema); err != nil {
		t.Fatal(err)
	}
	variants := props(t, schema, "suggestions")["items"].(map[string]any)["anyOf"].([]any)
	byKey := map[string][]string{}
	for _, v := range variants {
		v := v.(map[string]any)
		key := props(t, v, "actionType")["enum"].([]any)[0].(string)
		byKey[key] = payloadFields(t, v)
		if v["additionalProperties"] != false {
			t.Errorf("%s allows extra properties", key)
		}
	}
	want := map[string]string{
		"CLINICAL_EVENT":   "category,detail",
		"CREATE_INCIDENT":  "dateOfEvent,description,eventsPrior,followUpRequired,immediateAction,incidentType,involvedIndividuals,location,results,summary,witnesses",
		"CREATE_COMPLAINT": "dateOfEvent,description,eventsPrior,followUpRequired,immediateAction,involvedIndividuals,relationship,summary",
		"CREATE_RISK":      "category,controlMeasures,details,impact,impactedActivity,probability,reviewDate,sensitive,whoIsAtRisk",
	}
	for k, w := range want { // never the fields Octopus fills
		if got := strings.Join(byKey[k], ","); got != w {
			t.Errorf("%s fields %s", k, got)
		}
	}
}

// Every field named in the schema, given a value of the kind the menu asks
// for, passes the registry's validation once parsed: the schema, the menu
// and the validator agree. Each field gets the first allowed value (or a
// simple one).
func TestSchemaAgreesWithValidation(t *testing.T) {
	for _, typ := range sourceTypes() {
		var payload []any
		for _, key := range payloadFields(t, typeSchema(typ)) {
			v := "text"
			switch typ.Specs[key].Type {
			case "picklist", "multipicklist":
				v = typ.AllowedValues(key)[0]
			case "boolean":
				v = "true"
			case "int", "double", "currency", "percent":
				v = "1"
			case "date":
				v = "2026-11-26"
			}
			payload = append(payload, map[string]any{"field": key, "value": v})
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
	if got := keys(offered(reg, nil)); !slices.Equal(got, []string{"CLINICAL_EVENT", "CREATE_COMPLAINT", "CREATE_GOAL", "CREATE_INCIDENT", "CREATE_RISK"}) {
		t.Errorf("offered %v", got)
	}
	recs := []suggest.Record{{Handle: "R1", Object: "Risk__c", Summary: "Category: Falls"}}
	if got := keys(offered(reg, recs)); !slices.Equal(got, []string{"CLINICAL_EVENT", "CREATE_COMPLAINT", "CREATE_GOAL", "CREATE_INCIDENT", "CREATE_RISK", "UPDATE_RISK"}) {
		t.Errorf("offered with a risk %v", got)
	}
	s := typeSchema(&upd)
	if !slices.Contains(s["required"].([]string), "target") || len(payloadFields(t, s)) == 0 {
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
		"CREATE_INCIDENT: New incident (create an Incidents_Complaints__c record)\n  An incident is an event of concern",
		"  Every fall is an incident. Several falls reported in one record are one incident",
		"CREATE_COMPLAINT: New complaint (create an Incidents_Complaints__c record)\n  A complaint is someone",
		"dateOfEvent is the date the complaint was made",
		"  relationship: one of: Client | Family | Friend | Other Carer | Support Worker\n",
		"  incidentType (required): one of: Fall | Injury | Emergency | Damage | Medical Event | Near Miss | Other\n",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q:\n%s", want, sys)
		}
	}
	if strings.Contains(SystemPrompt(sourceTypes()[:1]), "An incident is") {
		t.Error("incident guidance given without incidents on the menu")
	}
	for _, owned := range []string{"dateAdded", "assessedBy", "reportedBy", "dateReported", "reportingStaff"} {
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
	user = UserMessage(suggest.Input{Text: "Recent Falls Details: Fell.", Kind: "allied health assessment", Form: true, Previous: "2026-08-14", Date: "2026-11-30"})
	if !strings.Contains(user, "The allied health assessment is dated 2026-11-30.\nThis is a reassessment. The client's previous allied health assessment is dated 2026-08-14.\n\nThe allied health assessment:\n<record>") {
		t.Errorf("reassessment message:\n%s", user)
	}
}

type fakeClient struct {
	out  string
	err  error
	reqs []llm.Request
}

func (f *fakeClient) Model() string { return "fake-model" }
func (f *fakeClient) Complete(_ context.Context, r llm.Request) (llm.Response, error) {
	f.reqs = append(f.reqs, r)
	return llm.Response{Output: []byte(f.out)}, f.err
}

func TestSuggester(t *testing.T) {
	reg := registrytest.Registry(registry.ModeShadow)
	c := &fakeClient{out: `{"suggestions":[{"actionType":"CREATE_RISK","evidence":"[CLIENT] fell.","rationale":"A fall.",
		"confidence":0.8,"payload":[{"field":"category","value":"Falls; Mobility"},{"field":"details","value":"[CLIENT] fell."}]}]}`}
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

	c.err = &llm.Error{Status: 529, Kind: "overloaded", Retryable: llm.RetryableStatus(529)}
	_, err = s.Suggest(context.Background(), suggest.Input{Text: "x", Types: reg})
	var me *llm.Error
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
	fields := map[string]bool{}
	for _, f := range payloadFields(t, upd) {
		fields[f] = true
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

// Values are text: empty ones are dropped, a checkbox or number is turned
// back, multi-select values are joined as Salesforce stores them, and two
// different values for one field make the proposal invalid.
func TestParsePairs(t *testing.T) {
	reg := registrytest.Registry(registry.ModeShadow)
	out := `{"suggestions":[{"actionType":"CREATE_RISK","evidence":"e","rationale":"r","confidence":0.5,"payload":[
	  {"field":"details","value":"Fell."},{"field":"category","value":" Falls ;Mobility; "},{"field":"whoIsAtRisk","value":""},
	  {"field":"sensitive","value":"true"},{"field":"impactedActivity","value":"  "}]},
	  {"actionType":"CREATE_GOAL","evidence":"e","rationale":"r","confidence":0.5,"payload":[
	  {"field":"goal","value":"Walk."},{"field":"reablement","value":"false"},{"field":"goal","value":"Walk."}]},
	  {"actionType":"CLINICAL_EVENT","evidence":"e","rationale":"r","confidence":0.5,"payload":[
	  {"field":"category","value":"Fall"},{"field":"category","value":"Hospital Admission"},{"field":"detail","value":"x"}]}]}`
	got, err := parse([]byte(out), reg)
	if err != nil {
		t.Fatal(err)
	}
	risk, goal, event := got[0].Payload, got[1].Payload, got[2].Payload
	if len(risk) != 3 || risk["details"] != "Fell." || risk["category"] != "Falls;Mobility" || risk["sensitive"] != true {
		t.Errorf("risk payload %v", risk)
	}
	if len(goal) != 2 || goal["reablement"] != false { // the same value twice is fine
		t.Errorf("goal payload %v", goal)
	}
	if _, problems := reg["CLINICAL_EVENT"].ValidatePayload(event); !slices.ContainsFunc(problems, func(p string) bool {
		return strings.Contains(p, "category (given twice)")
	}) {
		t.Errorf("two categories accepted: %v %v", event, problems)
	}
}
