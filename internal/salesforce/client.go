// Package salesforce is a small client for the Salesforce REST API.
//
// client.go is copied from the mobile app's server (vc-server) so the two
// stay alike; keep changes in sync where it makes sense. Octopus authenticates
// as its integration user with the client-credentials flow (clientcreds.go).
package salesforce

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// TokenSource supplies an access token and can refresh it.
type TokenSource interface {
	AccessToken() string
	Refresh(ctx context.Context) (string, error)
}

type Client struct {
	HTTP        *http.Client
	InstanceURL string
	Version     string // API version, e.g. "v64.0"
	Tokens      TokenSource
}

// APIError is an error returned by the REST API.
type APIError struct {
	Status  int
	Code    string `json:"errorCode"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("salesforce %d: %s: %s", e.Status, e.Code, e.Message)
}

// IsTransient reports whether err is worth retrying later: network errors,
// locked records, server errors and API limits.
func IsTransient(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		var oe *OAuthError
		return !errors.As(err, &oe) // network and other non-API errors
	}
	switch ae.Code {
	case "UNABLE_TO_LOCK_ROW", "SERVER_UNAVAILABLE", "REQUEST_LIMIT_EXCEEDED", "REQUEST_RUNNING_TOO_LONG":
		return true
	}
	return ae.Status >= 500
}

// Do sends a request and decodes the JSON response into out (if not nil).
// path is relative to /services/data/<version> unless it starts with
// /services/. If the access token has expired, it's refreshed once.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	if !strings.HasPrefix(path, "/services/") {
		path = "/services/data/" + c.Version + path
	}
	token := c.Tokens.AccessToken()

	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.InstanceURL+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			if token, err = c.Tokens.Refresh(ctx); err != nil {
				return err
			}
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return readAPIError(resp)
		}
		if out == nil || resp.StatusCode == http.StatusNoContent {
			return nil
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
}

func readAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var errs []APIError
	if json.Unmarshal(raw, &errs) == nil && len(errs) > 0 {
		e := errs[0]
		e.Status = resp.StatusCode
		return &e
	}
	return &APIError{Status: resp.StatusCode, Code: "UNKNOWN", Message: strings.TrimSpace(string(raw))}
}

// Query runs a SOQL query and returns every record, following pages.
func Query[T any](ctx context.Context, c *Client, soql string) ([]T, error) {
	all := []T{}
	path := "/query?q=" + url.QueryEscape(soql)
	for {
		var page struct {
			Records        []T    `json:"records"`
			Done           bool   `json:"done"`
			NextRecordsURL string `json:"nextRecordsUrl"`
		}
		if err := c.Do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Records...)
		if page.Done || page.NextRecordsURL == "" {
			return all, nil
		}
		path = page.NextRecordsURL
	}
}

// Subrequest is one request in a composite call.
type Subrequest struct {
	Method      string `json:"method"`
	URL         string `json:"url"`
	ReferenceID string `json:"referenceId"`
	Body        any    `json:"body,omitempty"`
}

type SubResult struct {
	Body           json.RawMessage `json:"body"`
	HTTPStatusCode int             `json:"httpStatusCode"`
	ReferenceID    string          `json:"referenceId"`
}

// Err returns the subrequest's error, if it failed.
func (r SubResult) Err() error {
	if r.HTTPStatusCode < 300 {
		return nil
	}
	var errs []APIError
	if json.Unmarshal(r.Body, &errs) == nil && len(errs) > 0 {
		e := errs[0]
		e.Status = r.HTTPStatusCode
		return &e
	}
	return &APIError{Status: r.HTTPStatusCode, Code: "UNKNOWN", Message: string(r.Body)}
}

// Composite sends up to 25 subrequests in one call. With allOrNone, either
// all succeed or none are saved.
func (c *Client) Composite(ctx context.Context, allOrNone bool, reqs []Subrequest) ([]SubResult, error) {
	var resp struct {
		CompositeResponse []SubResult `json:"compositeResponse"`
	}
	body := map[string]any{"allOrNone": allOrNone, "compositeRequest": reqs}
	if err := c.Do(ctx, http.MethodPost, "/composite", body, &resp); err != nil {
		return nil, err
	}
	return resp.CompositeResponse, nil
}

var (
	quoter     = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	likeQuoter = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\t", `\t`, `%`, `\%`, `_`, `\_`)
)

// Quote returns s as a quoted SOQL string literal.
func Quote(s string) string {
	return "'" + quoter.Replace(s) + "'"
}

// QuoteLike returns s as a quoted SOQL LIKE pattern matching s anywhere.
func QuoteLike(s string) string {
	return "'%" + likeQuoter.Replace(s) + "%'"
}
