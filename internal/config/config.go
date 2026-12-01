// Package config reads Octopus's settings from the environment.
package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"octopus/internal/source"
)

type Config struct {
	SFLoginURL     string        // SF_LOGIN_URL: the org's My Domain URL
	SFClientID     string        // SF_CLIENT_ID
	SFClientSecret string        // SF_CLIENT_SECRET
	SFAPIVersion   string        // SF_API_VERSION, default v64.0
	PollInterval   time.Duration // POLL_INTERVAL, default 90s
	SettleDelay    time.Duration // SETTLE_DELAY, default 60s
	BatchSize      int           // BATCH_SIZE, default 200
	MaxAttempts    int           // MAX_ATTEMPTS, default 5
	CheckpointDir  string        // CHECKPOINT_DIR, default /data: one <object>.json per source
	Sources        []source.Spec // SOURCES: comma-separated notes, ah, sah (or object names); default notes
	StartFrom      time.Time     // START_FROM (RFC 3339), used only with no checkpoint; default now
	AllowLive      bool          // ALLOW_LIVE, default false: everything is written as Shadow
	OrgTimeZone    *time.Location
	HTTPAddr       string // HTTP_ADDR, default :8080
	LogLevel       string // LOG_LEVEL: debug, info (default), warn, error

	// Suggester is SUGGESTER: "rules" (default) or "openrouter".
	Suggester string
	// OpenRouter settings, used only with SUGGESTER=openrouter. Never with
	// ALLOW_LIVE: model suggestions stay Shadow.
	OpenRouterAPIKey    string   // OPENROUTER_API_KEY (a Fly secret)
	OpenRouterModel     string   // OPENROUTER_MODEL, a pinned slug (no ~alias)
	OpenRouterProviders []string // OPENROUTER_PROVIDERS, comma-separated, optional
	OpenRouterBaseURL   string   // OPENROUTER_BASE_URL, default https://openrouter.ai/api/v1
	ModelMaxTokens      int      // MODEL_MAX_TOKENS, default 16384: output cap per call, thinking included
	// ModelReasoningEffort is MODEL_REASONING_EFFORT, default low: how
	// much a reasoning model thinks (none, minimal, low, medium, high,
	// xhigh). Gemini Flash left to its default thinks for minutes and
	// nearly fills MODEL_MAX_TOKENS on an assessment; low answers the same
	// in seconds.
	ModelReasoningEffort string
}

// Load reads the config using getenv (os.Getenv in production).
func Load(getenv func(string) string, now time.Time) (Config, error) {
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
	integer := func(key string, def int) int {
		n, err := strconv.Atoi(get(key, strconv.Itoa(def)))
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Errorf("%s: want a positive integer", key))
		}
		return n
	}

	c := Config{
		SFLoginURL:     strings.TrimRight(required("SF_LOGIN_URL"), "/"),
		SFClientID:     required("SF_CLIENT_ID"),
		SFClientSecret: required("SF_CLIENT_SECRET"),
		SFAPIVersion:   get("SF_API_VERSION", "v64.0"),
		PollInterval:   duration("POLL_INTERVAL", "90s"),
		SettleDelay:    duration("SETTLE_DELAY", "60s"),
		BatchSize:      integer("BATCH_SIZE", 200),
		MaxAttempts:    integer("MAX_ATTEMPTS", 5),
		CheckpointDir:  get("CHECKPOINT_DIR", "/data"),
		StartFrom:      now,
		HTTPAddr:       get("HTTP_ADDR", ":8080"),
		LogLevel:       get("LOG_LEVEL", "info"),
	}
	if c.SFLoginURL != "" && !strings.HasPrefix(c.SFLoginURL, "https://") {
		errs = append(errs, errors.New("SF_LOGIN_URL must be an https:// My Domain URL"))
	}
	if get("CHECKPOINT_PATH", "") != "" {
		errs = append(errs, errors.New("CHECKPOINT_PATH is replaced by CHECKPOINT_DIR (a directory: one checkpoint per source)"))
	}
	for _, name := range strings.Split(get("SOURCES", "notes"), ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		src, ok := source.Lookup(name)
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("SOURCES: unknown source %q (want notes, ah, sah)", name))
		case slices.Contains(c.Sources, src):
		default:
			c.Sources = append(c.Sources, src)
		}
	}
	if len(c.Sources) == 0 {
		errs = append(errs, errors.New("SOURCES: name at least one source"))
	}
	if c.BatchSize > 2000 {
		errs = append(errs, errors.New("BATCH_SIZE: at most 2000"))
	}
	if v := get("START_FROM", ""); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			errs = append(errs, errors.New("START_FROM: want RFC 3339, e.g. 2026-11-01T00:00:00Z"))
		}
		c.StartFrom = t
	}
	if v := get("ALLOW_LIVE", "false"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, errors.New("ALLOW_LIVE: want true or false"))
		}
		c.AllowLive = b
	}
	c.Suggester = get("SUGGESTER", "rules")
	switch c.Suggester {
	case "rules":
	case "openrouter":
		c.OpenRouterAPIKey = required("OPENROUTER_API_KEY")
		c.OpenRouterModel = required("OPENROUTER_MODEL")
		c.ModelMaxTokens = integer("MODEL_MAX_TOKENS", 16384)
		c.ModelReasoningEffort = strings.ToLower(strings.TrimSpace(get("MODEL_REASONING_EFFORT", "low")))
		switch c.ModelReasoningEffort {
		case "none", "minimal", "low", "medium", "high", "xhigh":
		default:
			errs = append(errs, errors.New("MODEL_REASONING_EFFORT: want none, minimal, low, medium, high or xhigh"))
		}
		c.OpenRouterBaseURL = strings.TrimRight(get("OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1"), "/")
		for _, p := range strings.Split(get("OPENROUTER_PROVIDERS", ""), ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.OpenRouterProviders = append(c.OpenRouterProviders, p)
			}
		}
		if strings.HasPrefix(c.OpenRouterModel, "~") || strings.Contains(c.OpenRouterModel, "latest") {
			// An alias moves under us, and Model__c would no longer say
			// which model made a suggestion.
			errs = append(errs, errors.New("OPENROUTER_MODEL: pin a model, not an alias"))
		}
		if n := len("openrouter:" + c.OpenRouterModel); n > 255 {
			// Recorded on every suggestion as Model__c, which is Text(255).
			errs = append(errs, errors.New("OPENROUTER_MODEL: too long for Suggestion__c.Model__c"))
		}
		if !strings.HasPrefix(c.OpenRouterBaseURL, "https://") {
			errs = append(errs, errors.New("OPENROUTER_BASE_URL must be https://"))
		}
		if c.AllowLive {
			errs = append(errs, errors.New("SUGGESTER=openrouter can't be used with ALLOW_LIVE"))
		}
	default:
		errs = append(errs, errors.New("SUGGESTER: want rules or openrouter"))
	}
	tz, err := time.LoadLocation(get("ORG_TIMEZONE", "Australia/Sydney"))
	if err != nil {
		errs = append(errs, fmt.Errorf("ORG_TIMEZONE: %w", err))
	}
	c.OrgTimeZone = tz
	return c, errors.Join(errs...)
}
