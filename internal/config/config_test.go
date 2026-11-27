package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	c, err := Load(env(map[string]string{
		"SF_LOGIN_URL": "https://example--dev.sandbox.my.salesforce.com/", "SF_CLIENT_ID": "id", "SF_CLIENT_SECRET": "secret",
	}), now)
	if err != nil {
		t.Fatal(err)
	}
	if c.SFLoginURL != "https://example--dev.sandbox.my.salesforce.com" || c.SFAPIVersion != "v64.0" ||
		c.PollInterval != 90*time.Second || c.SettleDelay != time.Minute || c.BatchSize != 200 ||
		c.CheckpointPath != "/data/checkpoint.json" || !c.StartFrom.Equal(now) || c.AllowLive ||
		c.OrgTimeZone.String() != "Australia/Sydney" || c.HTTPAddr != ":8080" {
		t.Errorf("config %+v", c)
	}
}

func TestErrors(t *testing.T) {
	_, err := Load(env(map[string]string{
		"SF_LOGIN_URL": "http://insecure", "POLL_INTERVAL": "soon", "BATCH_SIZE": "0",
		"START_FROM": "yesterday", "ALLOW_LIVE": "maybe", "ORG_TIMEZONE": "Mars/Base",
	}), time.Now())
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"SF_CLIENT_ID is required", "SF_CLIENT_SECRET is required", "https://",
		"POLL_INTERVAL", "BATCH_SIZE", "START_FROM", "ALLOW_LIVE", "ORG_TIMEZONE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestOverrides(t *testing.T) {
	c, err := Load(env(map[string]string{
		"SF_LOGIN_URL": "https://x.my.salesforce.com", "SF_CLIENT_ID": "id", "SF_CLIENT_SECRET": "s",
		"START_FROM": "2026-11-01T00:00:00Z", "ALLOW_LIVE": "true", "POLL_INTERVAL": "2m",
	}), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !c.AllowLive || c.PollInterval != 2*time.Minute || c.StartFrom.Format(time.DateOnly) != "2026-11-01" {
		t.Errorf("config %+v", c)
	}
}
