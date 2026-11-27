// Package config reads Octopus's settings from the environment.
package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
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
	CheckpointPath string        // CHECKPOINT_PATH, default /data/checkpoint.json
	StartFrom      time.Time     // START_FROM (RFC 3339), used only with no checkpoint; default now
	AllowLive      bool          // ALLOW_LIVE, default false: everything is written as Shadow
	OrgTimeZone    *time.Location
	HTTPAddr       string // HTTP_ADDR, default :8080
	LogLevel       string // LOG_LEVEL: debug, info (default), warn, error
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
		CheckpointPath: get("CHECKPOINT_PATH", "/data/checkpoint.json"),
		StartFrom:      now,
		HTTPAddr:       get("HTTP_ADDR", ":8080"),
		LogLevel:       get("LOG_LEVEL", "info"),
	}
	if c.SFLoginURL != "" && !strings.HasPrefix(c.SFLoginURL, "https://") {
		errs = append(errs, errors.New("SF_LOGIN_URL must be an https:// My Domain URL"))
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
	tz, err := time.LoadLocation(get("ORG_TIMEZONE", "Australia/Sydney"))
	if err != nil {
		errs = append(errs, fmt.Errorf("ORG_TIMEZONE: %w", err))
	}
	c.OrgTimeZone = tz
	return c, errors.Join(errs...)
}
