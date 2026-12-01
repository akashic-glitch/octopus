package salesforce

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// SaveError is one error on one record in an sObject Collections call.
type SaveError struct {
	StatusCode string   `json:"statusCode"`
	Message    string   `json:"message"`
	Fields     []string `json:"fields"`
}

// SaveResult is the outcome for one record in an sObject Collections call,
// in the same order as the records sent.
type SaveResult struct {
	ID      string      `json:"id"`
	Success bool        `json:"success"`
	Created bool        `json:"created"`
	Errors  []SaveError `json:"errors"`
}

// Record is a record body for sObject Collections. It must include
// "attributes": {"type": "<SObject>"}; NewRecord does that.
type Record map[string]any

// NewRecord returns a Record of the given type.
func NewRecord(sobject string) Record {
	return Record{"attributes": map[string]string{"type": sobject}}
}

// collectionMax is the most records an sObject Collections call accepts.
const collectionMax = 200

// UpsertCollection upserts records matched on externalIDField. Each record
// must carry the external id value. With allOrNone false, each record
// succeeds or fails on its own.
func (c *Client) UpsertCollection(ctx context.Context, sobject, externalIDField string, allOrNone bool, recs []Record) ([]SaveResult, error) {
	path := "/composite/sobjects/" + url.PathEscape(sobject) + "/" + url.PathEscape(externalIDField)
	return c.collection(ctx, http.MethodPatch, path, allOrNone, recs)
}

// UpdateCollection updates records by "id".
func (c *Client) UpdateCollection(ctx context.Context, allOrNone bool, recs []Record) ([]SaveResult, error) {
	return c.collection(ctx, http.MethodPatch, "/composite/sobjects", allOrNone, recs)
}

func (c *Client) collection(ctx context.Context, method, path string, allOrNone bool, recs []Record) ([]SaveResult, error) {
	var all []SaveResult
	for start := 0; start < len(recs); start += collectionMax {
		chunk := recs[start:min(start+collectionMax, len(recs))]
		var out []SaveResult
		body := map[string]any{"allOrNone": allOrNone, "records": chunk}
		if err := c.Do(ctx, method, path, body, &out); err != nil {
			return all, err
		}
		if len(out) != len(chunk) {
			return all, fmt.Errorf("salesforce collections: %d results for %d records", len(out), len(chunk))
		}
		all = append(all, out...)
	}
	return all, nil
}

// PicklistValue is one picklist entry from a describe.
type PicklistValue struct {
	Value  string `json:"value"`
	Active bool   `json:"active"`
}

// FieldDescribe is the part of a field describe Octopus uses.
type FieldDescribe struct {
	Name           string          `json:"name"`
	Label          string          `json:"label"`
	Type           string          `json:"type"` // string, textarea, picklist, multipicklist, date, boolean, reference, …
	Length         int             `json:"length"`
	Custom         bool            `json:"custom"`
	Calculated     bool            `json:"calculated"`    // a formula field
	HTMLFormatted  bool            `json:"htmlFormatted"` // rich text
	PicklistValues []PicklistValue `json:"picklistValues"`
}

// ObjectDescribe is the part of an object describe Octopus uses. It lists
// only the fields the running user can see.
type ObjectDescribe struct {
	Name   string          `json:"name"`
	Fields []FieldDescribe `json:"fields"`
}

// Describe fetches an object's field metadata.
func (c *Client) Describe(ctx context.Context, sobject string) (ObjectDescribe, error) {
	var d ObjectDescribe
	err := c.Do(ctx, http.MethodGet, "/sobjects/"+url.PathEscape(sobject)+"/describe", nil, &d)
	return d, err
}
