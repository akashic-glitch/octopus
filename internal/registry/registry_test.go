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
	if reg["CREATE_RISK"].Mode != registry.ModeLive || reg["CLINICAL_EVENT"].Mode != registry.ModeShadow {
		t.Errorf("modes: CREATE_RISK %s, CLINICAL_EVENT %s", reg["CREATE_RISK"].Mode, reg["CLINICAL_EVENT"].Mode)
	}
	ce := reg["CLINICAL_EVENT"]
	if ce.TargetObject != "Clinicial_Indicator__c" || ce.Specs["reportedBy"].Name != "Reported_By_Internal__c" {
		t.Errorf("CLINICAL_EVENT %+v", ce)
	}
}
