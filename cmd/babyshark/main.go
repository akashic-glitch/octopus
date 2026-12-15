// Command babyshark prepares Dialpad call logs for Octopus: it gets each
// call's transcript from Dialpad, summarises and classifies it, and writes
// the result back to Salesforce. See "Baby Shark" in CLAUDE.md.
//
// SUMMARISER chooses the dummy (the default) or a model through OpenRouter;
// WRITER chooses a dry run that writes nothing (the default) or writing
// Baby Shark's own fields on the call log.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"octopus/internal/babyshark"
	"octopus/internal/babyshark/dialpad"
	"octopus/internal/checkpoint"
	"octopus/internal/llm"
	"octopus/internal/safeerr"
	"octopus/internal/salesforce"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "preview" {
		if err := runPreview(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("baby shark stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Getenv, time.Now())
	if err != nil {
		return err
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		return errors.New("LOG_LEVEL: want debug, info, warn or error")
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sf, err := connect(ctx, cfg)
	if err != nil {
		return err
	}

	var summariser babyshark.Summariser = babyshark.Dummy{}
	var clients babyshark.Clients // only the model needs the client's name
	if cfg.Summariser == "openrouter" {
		summariser = modelSummariser(cfg)
		clients = &babyshark.SalesforceClients{Client: sf}
	}
	var writer babyshark.Writer = babyshark.DryRun{Log: log}
	if cfg.Writer == "salesforce" {
		writer = &babyshark.SalesforceWriter{Client: sf}
	}
	poller := &babyshark.Poller{
		Calls:          &babyshark.SalesforceCalls{Client: sf},
		Transcripts:    &dialpad.Client{HTTP: &http.Client{Timeout: 60 * time.Second}, BaseURL: cfg.DialpadBaseURL, APIKey: cfg.DialpadAPIKey},
		Summariser:     summariser,
		Clients:        clients,
		Writer:         writer,
		State:          checkpoint.File[babyshark.State]{Path: filepath.Join(cfg.StateDir, "calls.json")},
		Interval:       cfg.PollInterval,
		Overlap:        cfg.Overlap,
		StartFrom:      cfg.StartFrom,
		RetryDelay:     cfg.RetryDelay,
		TranscriptWait: cfg.TranscriptWait,
		MaxAttempts:    cfg.MaxAttempts,
		Keep:           cfg.Keep,
		Log:            log,
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           healthHandler(poller, cfg.PollInterval, time.Now()),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server failed", "error", err.Error())
			stop()
		}
	}()

	log.Info("baby shark started", "poll_interval", cfg.PollInterval.String(), "summariser", summariser.Model(), "writer", cfg.Writer)
	err = poller.Run(ctx)

	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	if errors.Is(err, context.Canceled) {
		log.Info("baby shark stopping")
		return nil
	}
	return err
}

// connect signs in to Salesforce as Baby Shark's integration user, to fail
// fast on bad credentials and learn the instance URL.
func connect(ctx context.Context, cfg config) (*salesforce.Client, error) {
	hc := &http.Client{Timeout: 60 * time.Second}
	tokens := &salesforce.ClientCredentials{
		LoginURL: cfg.SFLoginURL, ClientID: cfg.SFClientID, ClientSecret: cfg.SFClientSecret, HTTP: hc,
	}
	if _, err := tokens.Refresh(ctx); err != nil {
		return nil, errors.New("salesforce sign-in failed: " + safeerr.Describe(err))
	}
	return &salesforce.Client{HTTP: hc, InstanceURL: tokens.InstanceURL(), Version: cfg.SFAPIVersion, Tokens: tokens}, nil
}

// modelSummariser is the model summariser through OpenRouter. With
// SUMMARISER=dummy it has no model client: it can build requests (for the
// preview) but not send them.
func modelSummariser(cfg config) *babyshark.ModelSummariser {
	if cfg.Summariser != "openrouter" {
		return &babyshark.ModelSummariser{}
	}
	return &babyshark.ModelSummariser{Client: &llm.OpenRouter{
		HTTP:            &http.Client{Timeout: 150 * time.Second}, // the summariser's own timeout is shorter
		BaseURL:         cfg.OpenRouterBaseURL,
		APIKey:          cfg.OpenRouterAPIKey,
		ModelName:       cfg.OpenRouterModel,
		Providers:       cfg.OpenRouterProviders,
		ReasoningEffort: cfg.ModelReasoningEffort,
	}, MaxTokens: cfg.ModelMaxTokens}
}

// runPreview prints what the model would be sent for one call: see preview.
func runPreview(args []string) error {
	cfg, err := loadConfig(os.Getenv, time.Now())
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	sf, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	return preview(ctx, os.Stdout, previewDeps{
		Calls:       &babyshark.SalesforceCalls{Client: sf},
		Transcripts: &dialpad.Client{HTTP: &http.Client{Timeout: 60 * time.Second}, BaseURL: cfg.DialpadBaseURL, APIKey: cfg.DialpadAPIKey},
		Clients:     &babyshark.SalesforceClients{Client: sf},
		Summariser:  modelSummariser(cfg),
		CanCall:     cfg.Summariser == "openrouter",
	}, args)
}

// healthHandler serves /healthz: 200 while polls are succeeding (or during
// start-up), 503 once one hasn't succeeded for three intervals.
func healthHandler(p *babyshark.Poller, interval time.Duration, started time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		h := p.Health()
		stale := 3*interval + 30*time.Second
		ok := time.Since(h.LastSuccess) < stale || (h.LastSuccess.IsZero() && time.Since(started) < stale)
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(struct {
			OK bool `json:"ok"`
			babyshark.Health
		}{ok, h})
	})
	return mux
}
