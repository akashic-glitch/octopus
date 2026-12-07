// Package registrytest loads the real registry entries (from the Salesforce
// source in salesforce/force-app) and real target-object describes (saved
// from the dev sandbox in testdata/) for tests. If a field map stops matching
// its object, tests that use this package fail.
//
// To refresh a describe:
//
//	sf sobject describe --sobject Risk__c --target-org AppsDev --json
//
// then keep name, type, length and picklistValues (value, active) of custom
// fields, as the existing files do.
package registrytest

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"octopus/internal/registry"
	"octopus/internal/salesforce"
)

func here() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}

// Row loads a registry entry from salesforce/force-app/.../customMetadata,
// with its Mode replaced by mode (empty keeps the source's mode).
func Row(key, mode string) registry.Row {
	path := filepath.Join(here(), "..", "..", "..", "salesforce", "force-app", "main", "default",
		"customMetadata", "Suggestion_Action_Type."+key+".md-meta.xml")
	raw, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	var md struct {
		Label  string `xml:"label"`
		Values []struct {
			Field string `xml:"field"`
			Value struct {
				Nil  string `xml:"http://www.w3.org/2001/XMLSchema-instance nil,attr"`
				Text string `xml:",chardata"`
			} `xml:"value"`
		} `xml:"values"`
	}
	if err := xml.Unmarshal(raw, &md); err != nil {
		panic(err)
	}
	r := registry.Row{DeveloperName: key, MasterLabel: md.Label}
	for _, v := range md.Values {
		if v.Value.Nil == "true" {
			continue
		}
		switch v.Field {
		case "Target_Object__c":
			r.Target_Object__c = v.Value.Text
		case "Operation__c":
			r.Operation__c = v.Value.Text
		case "Field_Map__c":
			r.Field_Map__c = v.Value.Text
		case "Mode__c":
			r.Mode__c = v.Value.Text
		case "Sources__c":
			src := v.Value.Text
			r.Sources__c = &src
		case "Confidence_Threshold__c":
			f, err := strconv.ParseFloat(v.Value.Text, 64)
			if err != nil {
				panic(err)
			}
			r.Confidence_Threshold__c = &f
		}
	}
	if mode != "" {
		r.Mode__c = mode
	}
	return r
}

// Describe loads a saved describe from testdata.
func Describe(object string) salesforce.ObjectDescribe {
	raw, err := os.ReadFile(filepath.Join(here(), "testdata", object+".describe.json"))
	if err != nil {
		panic(err)
	}
	var d salesforce.ObjectDescribe
	if err := json.Unmarshal(raw, &d); err != nil {
		panic(err)
	}
	return d
}

// Describes returns every saved describe, keyed by object.
func Describes() map[string]salesforce.ObjectDescribe {
	return map[string]salesforce.ObjectDescribe{
		"Risk__c":                 Describe("Risk__c"),
		"Clinicial_Indicator__c":  Describe("Clinicial_Indicator__c"),
		"Goals__c":                Describe("Goals__c"),
		"Incidents_Complaints__c": Describe("Incidents_Complaints__c"),
		"Account":                 Describe("Account"),
	}
}

// RiskRow is the CREATE_RISK entry in the given mode.
func RiskRow(mode string) registry.Row { return Row("CREATE_RISK", mode) }

// RiskDescribe is Risk__c's describe.
func RiskDescribe() salesforce.ObjectDescribe { return Describe("Risk__c") }

// Registry returns CREATE_RISK, UPDATE_RISK, CREATE_GOAL, UPDATE_GOAL,
// CLINICAL_EVENT, CREATE_INCIDENT, CREATE_COMPLAINT and UPDATE_PROFILE, all
// in the given mode. It panics if any entry doesn't
// match its object.
func Registry(mode string) registry.Registry {
	reg, problems := registry.Build([]registry.Row{Row("CREATE_RISK", mode), Row("UPDATE_RISK", mode),
		Row("CREATE_GOAL", mode), Row("UPDATE_GOAL", mode), Row("CLINICAL_EVENT", mode), Row("CREATE_INCIDENT", mode), Row("CREATE_COMPLAINT", mode), Row("UPDATE_PROFILE", mode)}, Describes())
	if len(problems) > 0 {
		panic(problems)
	}
	return reg
}
