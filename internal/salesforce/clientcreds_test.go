package salesforce

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientCredentials(t *testing.T) {
	issued := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/services/oauth2/token":
			r.ParseForm()
			if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != "id" || r.Form.Get("client_secret") != "secret" {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":"invalid_client","error_description":"bad"}`))
				return
			}
			issued++
			w.Write([]byte(`{"access_token":"tok` + string(rune('0'+issued)) + `","instance_url":"https://inst.example"}`))
		case "/services/data/v64.0/sobjects/Risk__c/describe":
			if r.Header.Get("Authorization") != "Bearer tok2" { // the first token has "expired"
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"name":"Risk__c","fields":[{"name":"Category__c","type":"picklist","picklistValues":[{"value":"Falls","active":true}]}]}`))
		}
	}))
	defer srv.Close()

	cc := &ClientCredentials{LoginURL: srv.URL + "/", ClientID: "id", ClientSecret: "secret", HTTP: srv.Client()}
	if _, err := cc.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cc.AccessToken() != "tok1" || cc.InstanceURL() != "https://inst.example" {
		t.Fatalf("token %q instance %q", cc.AccessToken(), cc.InstanceURL())
	}

	c := &Client{HTTP: srv.Client(), InstanceURL: srv.URL, Version: "v64.0", Tokens: cc}
	d, err := c.Describe(context.Background(), "Risk__c")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Fields) != 1 || d.Fields[0].PicklistValues[0].Value != "Falls" || issued != 2 {
		t.Errorf("describe %+v, issued %d", d, issued)
	}

	bad := &ClientCredentials{LoginURL: srv.URL, ClientID: "id", ClientSecret: "wrong", HTTP: srv.Client()}
	_, err = bad.Refresh(context.Background())
	if oe, ok := err.(*OAuthError); !ok || oe.Code != "invalid_client" {
		t.Errorf("err = %v", err)
	}
}
