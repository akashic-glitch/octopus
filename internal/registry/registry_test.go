package registry_test

import (
	"slices"
	"strings"
	"testing"

	"octopus/internal/registry"
	"octopus/internal/registry/registrytest"
	"octopus/internal/salesforce"
)

func valid() map[string]any {
	return map[string]any{
		"details":   "Found on the floor of the bathroom.",
		"category":  "Falls",
		"dateAdded": "2026-11-26",
	}
}

func TestValidatePayload(t *testing.T) {
	risk := registrytest.Registry(registry.ModeShadow)["CREATE_RISK"]
	// Mark one real category inactive, to check inactive values are rejected.
	spec := risk.Specs["category"]
	spec.PicklistValues = slices.Clone(spec.PicklistValues)
	for i := range spec.PicklistValues {
		if spec.PicklistValues[i].Value == "Cognition" {
			spec.PicklistValues[i].Active = false
		}
	}
	risk.Specs["category"] = spec
	tests := []struct {
		name   string
		change func(map[string]any)
		want   string // substring of a problem; "" means valid
	}{
		{"valid", func(map[string]any) {}, ""},
		{"multi-select", func(p map[string]any) { p["category"] = "Falls;Mobility" }, ""},
		{"boolean as string", func(p map[string]any) { p["sensitive"] = "TRUE" }, ""},
		{"blank optional dropped", func(p map[string]any) { p["impact"] = "  " }, ""},
		{"unknown key", func(p map[string]any) { p["OwnerId"] = "005000000000001" }, `unexpected field "OwnerId"`},
		{"missing required", func(p map[string]any) { delete(p, "category") }, `"category" is required`},
		{"blank required", func(p map[string]any) { p["details"] = " " }, `"details" is required`},
		{"inactive picklist", func(p map[string]any) { p["category"] = "Cognition" }, `"category" has an invalid value`},
		{"picklist", func(p map[string]any) { p["probability"] = "Likely" }, ""},
		{"bad picklist", func(p map[string]any) { p["impact"] = "Medium" }, `"impact" has an invalid value`},
		{"label not API value", func(p map[string]any) { p["category"] = "falls" }, `"category" has an invalid value`},
		{"bad multi-select", func(p map[string]any) { p["category"] = "Falls;Visitor" }, `"category"`},
		{"too long", func(p map[string]any) { p["whoIsAtRisk"] = strings.Repeat("x", 101) }, `"whoIsAtRisk" has an invalid value`},
		{"bad date", func(p map[string]any) { p["reviewDate"] = "26/11/2026" }, `"reviewDate"`},
		{"bad boolean", func(p map[string]any) { p["sensitive"] = "yes" }, `"sensitive"`},
		{"bad id", func(p map[string]any) { p["assessedBy"] = "Dr Smith" }, `"assessedBy"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := valid()
			tc.change(p)
			clean, problems := risk.ValidatePayload(p)
			joined := strings.Join(problems, "; ")
			if tc.want == "" {
				if len(problems) > 0 {
					t.Fatalf("problems: %s", joined)
				}
				if _, ok := clean["impact"]; ok {
					t.Error("blank value should be dropped")
				}
				return
			}
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("problems %q, want %q", joined, tc.want)
			}
			if strings.Contains(joined, "Dr Smith") || strings.Contains(joined, "26/11") {
				t.Error("problems must not include values")
			}
		})
	}
}

func TestUpdateDoesNotRequireFields(t *testing.T) {
	row := registrytest.RiskRow(registry.ModeLive)
	row.DeveloperName, row.Operation__c = "UPDATE_RISK", "Update"
	reg, _ := registry.Build([]registry.Row{row}, map[string]salesforce.ObjectDescribe{"Risk__c": registrytest.RiskDescribe()})
	if _, problems := reg["UPDATE_RISK"].ValidatePayload(map[string]any{"impact": "Major"}); len(problems) > 0 {
		t.Fatal(problems)
	}
}

func TestBuild(t *testing.T) {
	d := map[string]salesforce.ObjectDescribe{"Risk__c": registrytest.RiskDescribe()}

	off := registrytest.RiskRow(registry.ModeOff)
	off.DeveloperName = "OFF_TYPE"

	badJSON := registrytest.RiskRow(registry.ModeShadow)
	badJSON.DeveloperName, badJSON.Field_Map__c = "BAD_JSON", "{"

	hidden := registrytest.RiskRow(registry.ModeShadow)
	hidden.DeveloperName = "HIDDEN_FIELD"
	hidden.Field_Map__c = `{"fields":{"secret":{"field":"Secret__c"}}}`

	badDefault := registrytest.RiskRow(registry.ModeShadow)
	badDefault.DeveloperName = "BAD_DEFAULT"
	badDefault.Field_Map__c = strings.Replace(registrytest.RiskRow("").Field_Map__c, `"Current"`, `"Open"`, 1)

	noDescribe := registrytest.RiskRow(registry.ModeLive)
	noDescribe.DeveloperName, noDescribe.Target_Object__c = "NO_DESCRIBE", "Goal"

	reg, problems := registry.Build([]registry.Row{registrytest.RiskRow(registry.ModeLive), off, badJSON, hidden, badDefault, noDescribe}, d)

	var keys []string
	for k := range reg {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"BAD_DEFAULT", "CREATE_RISK"}) {
		t.Errorf("loaded %v", keys)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{
		"BAD_JSON: field map is not valid JSON",
		"HIDDEN_FIELD: field Risk__c.Secret__c not found",
		"BAD_DEFAULT: default for Risk__c.Risk_Status__c is not a valid value",
		"NO_DESCRIBE: no describe for Goal",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing problem %q in:\n%s", want, joined)
		}
	}
	if got := reg["CREATE_RISK"].AllowedValues("category"); !slices.Contains(got, "Falls") || !slices.Contains(got, "Mobility") {
		t.Errorf("allowed values = %v", got)
	}
}

// The registry entries in source must match the real objects. This fails if
// a field map names a field that doesn't exist, or a default isn't valid.
func TestSourceRegistryMatchesObjects(t *testing.T) {
	reg := registrytest.Registry("") // panics on any problem
	// Every type in source is Shadow (2026-12-15): a deploy sets an org's
	// modes to these, and production starts in Shadow.
	for key, at := range reg {
		if at.Mode != registry.ModeShadow {
			t.Errorf("%s is %s in source, want Shadow", key, at.Mode)
		}
	}
	ce := reg["CLINICAL_EVENT"]
	if ce.TargetObject != "Clinicial_Indicator__c" || ce.Specs["reportedBy"].Name != "Reported_By_Internal__c" {
		t.Errorf("CLINICAL_EVENT %+v", ce)
	}
}

func TestSourcesFromRegistry(t *testing.T) {
	reg := registrytest.Registry(registry.ModeShadow)
	if len(reg) != 8 {
		t.Fatalf("loaded %d types", len(reg))
	}
	notes := reg.For("maica_cc__Participant_Note__c", false)
	ah := reg.For("Assessment__c", false)
	if _, ok := notes["CLINICAL_EVENT"]; !ok {
		t.Error("CLINICAL_EVENT not offered for session notes")
	}
	if _, ok := ah["CLINICAL_EVENT"]; ok {
		t.Error("CLINICAL_EVENT offered for a first assessment")
	}
	for _, k := range []string{"CLINICAL_EVENT", "CREATE_INCIDENT", "CREATE_COMPLAINT"} {
		if _, ok := notes[k]; !ok {
			t.Errorf("%s not offered for session notes", k)
		}
		if _, ok := ah[k]; ok {
			t.Errorf("%s offered for a first assessment", k)
		}
		for _, obj := range []string{"Assessment__c", "HCP_Assessment__c"} {
			if _, ok := reg.For(obj, true)[k]; !ok {
				t.Errorf("%s not offered for a reassessment (%s)", k, obj)
			}
		}
	}
	for _, k := range []string{"CREATE_RISK", "UPDATE_RISK", "CREATE_GOAL", "UPDATE_GOAL", "UPDATE_PROFILE"} {
		if _, ok := ah[k]; !ok {
			t.Errorf("%s not offered for assessments", k)
		}
		if _, ok := reg.For("HCP_Assessment__c", false)[k]; !ok {
			t.Errorf("%s not offered for SAH assessments", k)
		}
	}
	profile := reg["UPDATE_PROFILE"]
	if !profile.IsUpdate() || profile.TargetObject != "Account" || profile.Specs["workerNotes"].Name != "Support_Considerations__c" ||
		profile.Specs["allergies"].Length != 255 {
		t.Errorf("UPDATE_PROFILE %+v", profile)
	}
	goal := reg["CREATE_GOAL"]
	if !registry.IsOwned("addedBy") || goal.FieldMap.Fields["addedBy"].Field != "Added_By__c" || goal.FieldMap.Defaults["Status__c"] != "Working Towards" {
		t.Errorf("CREATE_GOAL %+v", goal.FieldMap)
	}
}

// CREATE_INCIDENT offers every incident type but Complaint, and validation
// holds the model to that.
func TestIncidentValues(t *testing.T) {
	inc := registrytest.Registry("")["CREATE_INCIDENT"]
	got := inc.AllowedValues("incidentType")
	if slices.Contains(got, "Complaint") || !slices.Contains(got, "Near Miss") || len(got) != 7 {
		t.Errorf("incident types %v", got)
	}
	p := map[string]any{"incidentType": "Complaint", "summary": "Neighbour dispute", "description": "Says the neighbour shouted at her."}
	if _, errs := inc.ValidatePayload(p); len(errs) == 0 {
		t.Error("Complaint accepted")
	}
	p["incidentType"] = "Other"
	if _, errs := inc.ValidatePayload(p); len(errs) != 0 {
		t.Errorf("errors %v", errs)
	}
	if !registry.IsOwned("reportingStaff") || inc.FieldMap.Defaults["Event_Type__c"] != "Incident" {
		t.Errorf("CREATE_INCIDENT %+v", inc.FieldMap)
	}
	// A complaint's types are set by default, not by the model.
	c := registrytest.Registry("")["CREATE_COMPLAINT"]
	if c.TargetObject != inc.TargetObject || c.FieldMap.Defaults["Event_Type__c"] != "Complaint" ||
		c.FieldMap.Defaults["Incident_Type__c"] != "Complaint" || c.FieldMap.Fields["incidentType"].Field != "" {
		t.Errorf("CREATE_COMPLAINT %+v", c.FieldMap)
	}

	// A listed value the field doesn't have is a warning, not a failure.
	row := registrytest.Row("CREATE_INCIDENT", registry.ModeShadow)
	row.Field_Map__c = strings.Replace(row.Field_Map__c, `"Near Miss"`, `"Near Mis"`, 1)
	_, problems := registry.Build([]registry.Row{row}, registrytest.Describes())
	if len(problems) != 1 || !strings.Contains(problems[0], `incidentType value "Near Mis"`) {
		t.Errorf("problems %v", problems)
	}
}

// A bad value in an optional field is cleared; in a required one it's left
// for validation to reject.
func TestClearInvalid(t *testing.T) {
	reg := registrytest.Registry("")
	risk := reg["CREATE_RISK"]
	p := map[string]any{"details": "Fell.", "category": "Tumbles", "impact": "Dire", "reviewDate": "next week", "probability": ""}
	if got := risk.ClearInvalid(p); !slices.Equal(got, []string{"impact", "reviewDate"}) {
		t.Errorf("cleared %v", got)
	}
	if _, ok := p["impact"]; ok || p["category"] != "Tumbles" {
		t.Errorf("payload %v", p)
	}
	if _, problems := risk.ValidatePayload(p); len(problems) != 2 { // category invalid, dateAdded missing
		t.Errorf("problems %v", problems)
	}
	upd := reg["UPDATE_RISK"]
	p = map[string]any{"category": "Tumbles", "details": "More falls."}
	if got := upd.ClearInvalid(p); !slices.Equal(got, []string{"category"}) {
		t.Errorf("update cleared %v", got)
	}
}

func TestSourcesQualifier(t *testing.T) {
	src := "maica_cc__Participant_Note__c, Assessment__c : Reassessment, HCP_Assessment__c:later"
	reg, problems := registry.Build([]registry.Row{{DeveloperName: "X", Target_Object__c: "Risk__c", Operation__c: "Create",
		Mode__c: registry.ModeShadow, Sources__c: &src, Field_Map__c: `{"fields":{"details":{"field":"Risk_Details__c"}}}`}},
		map[string]salesforce.ObjectDescribe{"Risk__c": {Name: "Risk__c", Fields: []salesforce.FieldDescribe{
			{Name: "Risk_Details__c", Type: "textarea", Length: 1000}}}})
	x := reg["X"]
	if x == nil {
		t.Fatalf("not loaded: %v", problems)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "HCP_Assessment__c:later") {
		t.Errorf("problems %v", problems)
	}
	for _, c := range []struct {
		object       string
		reassessment bool
		want         bool
	}{
		{"maica_cc__Participant_Note__c", false, true},
		{"Assessment__c", false, false},
		{"Assessment__c", true, true},
		{"HCP_Assessment__c", true, false}, // unknown qualifier: not offered at all
	} {
		if got := x.AppliesTo(c.object, c.reassessment); got != c.want {
			t.Errorf("AppliesTo(%s, %v) = %v", c.object, c.reassessment, got)
		}
	}
}
