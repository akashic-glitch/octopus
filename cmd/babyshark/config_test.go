package main

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigDefaults(t *testing.T) {
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	c, err := loadConfig(env(map[string]string{
		"SF_LOGIN_URL": "https://example.my.salesforce.com/", "SF_CLIENT_ID": "id", "SF_CLIENT_SECRET": "secret",
		"DIALPAD_API_KEY": "key",
	}), now)
	if err != nil {
		t.Fatal(err)
	}
	if c.SFLoginURL != "https://example.my.salesforce.com" || c.Overlap != 15*time.Minute || c.TranscriptWait != 24*time.Hour ||
		c.StateDir != "/data" || !c.StartFrom.Equal(now) || c.DialpadBaseURL != "https://dialpad.com" || c.Writer != "dry-run" || c.Summariser != "dummy" {
		t.Errorf("config %+v", c)
	}
}

func TestConfigErrors(t *testing.T) {
	_, err := loadConfig(env(map[string]string{
		"SF_LOGIN_URL": "http://example.com", "KEEP": "1h", "MAX_ATTEMPTS": "0", "WRITER": "yes",
		"SUMMARISER": "openrouter", "OPENROUTER_MODEL": "~anthropic/claude-haiku-latest", "MODEL_REASONING_EFFORT": "max",
	}), time.Now())
	for _, want := range []string{"SF_CLIENT_ID is required", "DIALPAD_API_KEY is required", "SF_LOGIN_URL must be",
		"KEEP: must be at least", "MAX_ATTEMPTS", "WRITER",
		"OPENROUTER_API_KEY is required", "OPENROUTER_MODEL: pin", "MODEL_REASONING_EFFORT"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in %v", want, err)
		}
	}
}
