package suggest

import (
	"context"
	"slices"
	"testing"

	"octopus/internal/registry"
	"octopus/internal/registry/registrytest"
)

func TestSentences(t *testing.T) {
	got := Sentences("Visited Mum. She fell!  Is she ok?\nYes\n\nno injuries")
	want := []string{"Visited Mum.", "She fell!", "Is she ok?", "Yes", "no injuries"}
	if !slices.Equal(got, want) {
		t.Errorf("Sentences = %q", got)
	}
}

func TestRules(t *testing.T) {
	r := DefaultRules()
	reg := registrytest.Registry(registry.ModeShadow)
	props, _ := r.Suggest(context.Background(), Input{Text: "Lunch was good. Found on the floor by staff. She fell again later. " +
		"Taken to hospital by ambulance.", Types: reg})
	if len(props) != 3 {
		t.Fatalf("proposals %+v", props)
	}
	p := props[0]
	if p.ActionType != "CREATE_RISK" || p.Evidence != "Found on the floor by staff." ||
		p.Payload["category"] != "Falls" || p.Payload["details"] != p.Evidence || p.Rationale == "" {
		t.Errorf("risk proposal %+v", p)
	}
	// One clinical event per rule: the first fall sentence, and the ambulance.
	p = props[1]
	if p.ActionType != "CLINICAL_EVENT" || p.Payload["category"] != "Fall" || p.Payload["detail"] != "Found on the floor by staff." {
		t.Errorf("fall event %+v", p)
	}
	p = props[2]
	if p.ActionType != "CLINICAL_EVENT" || p.Payload["category"] != "Unplanned Hospital Admission" ||
		p.Evidence != "Taken to hospital by ambulance." {
		t.Errorf("hospital event %+v", p)
	}

	for text, want := range map[string]string{
		"He was admitted to the hospital overnight.": "Unplanned Hospital Admission",
		"Called an ambulance at 3pm.":                "Unplanned Hospital Admission",
		"She choked on her toast.":                   "Dysphagia/Choking Event",
	} {
		props, _ := r.Suggest(context.Background(), Input{Text: text, Types: reg})
		if len(props) != 1 || props[0].ActionType != "CLINICAL_EVENT" || props[0].Payload["category"] != want {
			t.Errorf("%q: %+v", text, props)
		}
	}

	if props, _ := r.Suggest(context.Background(), Input{Text: "Enjoyed the waterfall walk.", Types: reg}); len(props) != 0 {
		t.Errorf("waterfall matched: %+v", props)
	}
	if props, _ := r.Suggest(context.Background(), Input{Text: "She fell.", Types: registry.Registry{}}); len(props) != 0 {
		t.Error("proposed a type that isn't enabled")
	}
}
