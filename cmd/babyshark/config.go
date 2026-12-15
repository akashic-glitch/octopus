package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// config is Baby Shark's settings, from the environment. The Salesforce
// settings have the same names as Octopus's, but Baby Shark signs in as its
// own integration user (its own External Client App), with its own values.
type config struct {
	SFLoginURL     string        // SF_LOGIN_URL: the org's My Domain URL
	SFClientID     string        // SF_CLIENT_ID
	SFClientSecret string        // SF_CLIENT_SECRET
	SFAPIVersion   string        // SF_API_VERSION, default v64.0
	DialpadAPIKey  string        // DIALPAD_API_KEY (a Fly secret; reaches every recorded call)
	DialpadBaseURL string        // DIALPAD_BASE_URL, default https://dialpad.com
	PollInterval   time.Duration // POLL_INTERVAL, default 2m
	Overlap        time.Duration // OVERLAP, default 15m: each cycle re-reads this far back
	RetryDelay     time.Duration // RETRY_DELAY, default 5m: between asks for a transcript
	TranscriptWait time.Duration // TRANSCRIPT_WAIT, default 24h: then a call is marked unavailable
	Keep           time.Duration // KEEP, default 720h: how long finished calls are remembered
	MaxAttempts    int           // MAX_ATTEMPTS, default 5
	StateDir       string        // STATE_DIR, default /data: holds calls.json
	StartFrom      time.Time     // START_FROM (RFC 3339), used only with no saved state; default now
	HTTPAddr       string        // HTTP_ADDR, default :8080
	LogLevel       string        // LOG_LEVEL: debug, info (default), warn, error
	// Writer is WRITER: dry-run (default) logs what it would write and
	// writes nothing; salesforce writes Baby Shark's fields on the call log.
	// Dry run is the default because a summary written marks the call done:
	// the real summariser would skip it.
	Writer string
	// Summariser is SUMMARISER: dummy (default) or openrouter. A real
	// transcript may go to OpenRouter only once it's anonymised (privacy
	// officer, 2026-12-15); what that requires is still open (CLAUDE.md).
	Summariser           string
	OpenRouterAPIKey     string   // OPENROUTER_API_KEY (a Fly secret)
	OpenRouterModel      string   // OPENROUTER_MODEL, a pinned slug (no ~alias)
	OpenRouterProviders  []string // OPENROUTER_PROVIDERS, comma-separated, optional
	OpenRouterBaseURL    string   // OPENROUTER_BASE_URL, default https://openrouter.ai/api/v1
	ModelMaxTokens       int      // MODEL_MAX_TOKENS, default 16384: output cap per call, thinking included
	ModelReasoningEffort string   // MODEL_REASONING_EFFORT, default low
}

func loadConfig(getenv func(string) string, now time.Time) (config, error) {
	var errs []error
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	required := func(key string) string {
		v := get(key, "")
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", key))
		}
		return v
	}
	duration := func(key, def string) time.Duration {
		d, err := time.ParseDuration(get(key, def))
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s: want a positive duration like 90s", key))
		}
		return d
	}
	c := config{
		SFLoginURL:     strings.TrimRight(required("SF_LOGIN_URL"), "/"),
		SFClientID:     required("SF_CLIENT_ID"),
		SFClientSecret: required("SF_CLIENT_SECRET"),
		SFAPIVersion:   get("SF_API_VERSION", "v64.0"),
		DialpadAPIKey:  required("DIALPAD_API_KEY"),
		DialpadBaseURL: strings.TrimRight(get("DIALPAD_BASE_URL", "https://dialpad.com"), "/"),
		PollInterval:   duration("POLL_INTERVAL", "2m"),
		Overlap:        duration("OVERLAP", "15m"),
		RetryDelay:     duration("RETRY_DELAY", "5m"),
		TranscriptWait: duration("TRANSCRIPT_WAIT", "24h"),
		Keep:           duration("KEEP", "720h"),
		StateDir:       get("STATE_DIR", "/data"),
		StartFrom:      now,
		HTTPAddr:       get("HTTP_ADDR", ":8080"),
		LogLevel:       get("LOG_LEVEL", "info"),
		Writer:         get("WRITER", "dry-run"),
	}
	if c.Writer != "dry-run" && c.Writer != "salesforce" {
		errs = append(errs, errors.New("WRITER: want dry-run or salesforce"))
	}
	n, err := strconv.Atoi(get("MAX_ATTEMPTS", "5"))
	if err != nil || n <= 0 {
		errs = append(errs, errors.New("MAX_ATTEMPTS: want a positive integer"))
	}
	c.MaxAttempts = n
	c.Summariser = get("SUMMARISER", "dummy")
	switch c.Summariser {
	case "dummy":
	case "openrouter":
		c.OpenRouterAPIKey = required("OPENROUTER_API_KEY")
		c.OpenRouterModel = required("OPENROUTER_MODEL")
		c.OpenRouterBaseURL = strings.TrimRight(get("OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1"), "/")
		for _, p := range strings.Split(get("OPENROUTER_PROVIDERS", ""), ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.OpenRouterProviders = append(c.OpenRouterProviders, p)
			}
		}
		m, err := strconv.Atoi(get("MODEL_MAX_TOKENS", "16384"))
		if err != nil || m <= 0 {
			errs = append(errs, errors.New("MODEL_MAX_TOKENS: want a positive integer"))
		}
		c.ModelMaxTokens = m
		c.ModelReasoningEffort = strings.ToLower(get("MODEL_REASONING_EFFORT", "low"))
		switch c.ModelReasoningEffort {
		case "none", "minimal", "low", "medium", "high", "xhigh":
		default:
			errs = append(errs, errors.New("MODEL_REASONING_EFFORT: want none, minimal, low, medium, high or xhigh"))
		}
		if strings.HasPrefix(c.OpenRouterModel, "~") || strings.Contains(c.OpenRouterModel, "latest") {
			// An alias moves under us, and Call_Summary_Model__c would no
			// longer say which model wrote a summary.
			errs = append(errs, errors.New("OPENROUTER_MODEL: pin a model, not an alias"))
		}
		if len("openrouter:"+c.OpenRouterModel) > 255 {
			errs = append(errs, errors.New("OPENROUTER_MODEL: too long for Call_Summary_Model__c"))
		}
		if !strings.HasPrefix(c.OpenRouterBaseURL, "https://") {
			errs = append(errs, errors.New("OPENROUTER_BASE_URL must be https://"))
		}
	default:
		errs = append(errs, errors.New("SUMMARISER: want dummy or openrouter"))
	}
	if c.SFLoginURL != "" && !strings.HasPrefix(c.SFLoginURL, "https://") {
		errs = append(errs, errors.New("SF_LOGIN_URL must be an https:// My Domain URL"))
	}
	if !strings.HasPrefix(c.DialpadBaseURL, "https://") {
		errs = append(errs, errors.New("DIALPAD_BASE_URL must be https://"))
	}
	if c.Keep < c.TranscriptWait || c.Keep < c.Overlap {
		// A call forgotten while it can still be read again would be
		// summarised again.
		errs = append(errs, errors.New("KEEP: must be at least TRANSCRIPT_WAIT and OVERLAP"))
	}
	if v := get("START_FROM", ""); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			errs = append(errs, errors.New("START_FROM: want RFC 3339, e.g. 2026-12-01T00:00:00Z"))
		}
		c.StartFrom = t
	}
	return c, errors.Join(errs...)
}
