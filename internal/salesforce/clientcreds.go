package salesforce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// OAuthError is an error response from the OAuth token endpoint.
type OAuthError struct {
	Status      int
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

func (e *OAuthError) Error() string {
	return fmt.Sprintf("salesforce oauth %d: %s: %s", e.Status, e.Code, e.Description)
}

// ClientCredentials is a TokenSource for an External Client App using the
// OAuth client-credentials flow. Tokens are issued for the app's run-as
// integration user. There is no refresh token: Refresh asks for a new one.
type ClientCredentials struct {
	// LoginURL must be the org's My Domain URL (e.g.
	// https://example--dev.sandbox.my.salesforce.com). login.salesforce.com
	// and test.salesforce.com don't support this flow.
	LoginURL     string
	ClientID     string
	ClientSecret string
	HTTP         *http.Client

	mu          sync.Mutex
	token       string
	instanceURL string
}

func (c *ClientCredentials) AccessToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// InstanceURL is the API base URL returned with the last token.
func (c *ClientCredentials) InstanceURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.instanceURL
}

func (c *ClientCredentials) Refresh(ctx context.Context) (string, error) {
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.ClientID},
		"client_secret": {c.ClientSecret},
	}
	endpoint := strings.TrimRight(c.LoginURL, "/") + "/services/oauth2/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		oe := &OAuthError{Status: resp.StatusCode}
		_ = json.NewDecoder(resp.Body).Decode(oe)
		return "", oe
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		InstanceURL string `json:"instance_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return "", err
	}
	if tok.AccessToken == "" {
		return "", errors.New("salesforce oauth: empty access token")
	}
	c.mu.Lock()
	c.token, c.instanceURL = tok.AccessToken, tok.InstanceURL
	c.mu.Unlock()
	return tok.AccessToken, nil
}
