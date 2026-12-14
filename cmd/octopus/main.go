// Command octopus polls Salesforce for new session notes and proposes the
// follow-up records they imply, as Suggestion__c records.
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
	_ "time/tzdata" // the runtime image has no zoneinfo

	"octopus/internal/checkpoint"
	"octopus/internal/config"
	"octopus/internal/llm"
	"octopus/internal/model"
	"octopus/internal/pipeline"
	"octopus/internal/salesforce"
	"octopus/internal/sfstore"
	"octopus/internal/source"
	"octopus/internal/suggest"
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
		slog.Error("octopus stopped", "error", err.Error())
		os.Exit(1)
	}
}

// runPreview prints the model prompt for a client's note: see preview.
func runPreview(args []string) error {
	cfg, err := config.Load(os.Getenv, time.Now())
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	store, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	return preview(ctx, os.Stdout, store, args)
}

// connect signs in to Salesforce as the integration user. It fails fast on
// bad credentials, and learns the instance URL.
func connect(ctx context.Context, cfg config.Config) (*sfstore.Store, error) {
	hc := &http.Client{Timeout: 60 * time.Second}
	tokens := &salesforce.ClientCredentials{
		LoginURL: cfg.SFLoginURL, ClientID: cfg.SFClientID, ClientSecret: cfg.SFClientSecret, HTTP: hc,
	}
	if _, err := tokens.Refresh(ctx); err != nil {
		return nil, errors.New("salesforce sign-in failed: " + pipeline.SafeError(err))
	}
	client := &salesforce.Client{HTTP: hc, InstanceURL: tokens.InstanceURL(), Version: cfg.SFAPIVersion, Tokens: tokens}
	return &sfstore.Store{Client: client, TZ: cfg.OrgTimeZone}, nil
}

func run() error {
	cfg, err := config.Load(os.Getenv, time.Now())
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

	store, err := connect(ctx, cfg)
	if err != nil {
		return err
	}

	var suggester suggest.Suggester = suggest.DefaultRules()
	if cfg.Suggester == "openrouter" {
		suggester = &model.Suggester{Client: &llm.OpenRouter{
			HTTP:      &http.Client{Timeout: 120 * time.Second}, // the suggester's own timeout is shorter
			BaseURL:   cfg.OpenRouterBaseURL,
			APIKey:    cfg.OpenRouterAPIKey,
			ModelName: cfg.OpenRouterModel,
			Providers: cfg.OpenRouterProviders,

			ReasoningEffort: cfg.ModelReasoningEffort,
		}, MaxTokens: cfg.ModelMaxTokens}
	}

	processor := &pipeline.Processor{
		Store:     store,
		Suggester: suggester,
		AllowLive: cfg.AllowLive,
		// A model needs the client's existing records to propose updates and
		// spot repeats; the rules don't use them.
		ClientContext: cfg.Suggester != "rules",
		Log:           log,
	}
	var pollers pipeline.Pollers
	var sources []string
	for _, src := range cfg.Sources {
		pollers = append(pollers, &pipeline.Poller{
			Source:      src,
			Store:       store,
			Processor:   processor,
			Checkpoints: checkpoint.File[source.Cursor]{Path: filepath.Join(cfg.CheckpointDir, src.Object+".json")},
			Interval:    cfg.PollInterval,
			Settle:      cfg.SettleDelay,
			StartFrom:   cfg.StartFrom,
			BatchSize:   cfg.BatchSize,
			MaxAttempts: cfg.MaxAttempts,
			Log:         log,
		})
		sources = append(sources, src.Object)
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           healthHandler(pollers, cfg.PollInterval, time.Now()),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server failed", "error", err.Error())
			stop()
		}
	}()

	log.Info("octopus started", "poll_interval", cfg.PollInterval.String(), "allow_live", cfg.AllowLive,
		"suggester", suggester.Model(), "sources", sources)
	err = pollers.Run(ctx)

	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	if errors.Is(err, context.Canceled) {
		log.Info("octopus stopping")
		return nil
	}
	return err
}

// healthHandler serves /healthz: 200 while every source's polls are
// succeeding (or during start-up), 503 once one hasn't succeeded for three
// intervals.
func healthHandler(ps pipeline.Pollers, interval time.Duration, started time.Time) http.Handler {
	type sourceHealth struct {
		OK bool `json:"ok"`
		pipeline.Health
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		stale := 3*interval + 30*time.Second
		allOK := true
		var out []sourceHealth
		for _, h := range ps.Health() {
			ok := time.Since(h.LastSuccess) < stale || (h.LastSuccess.IsZero() && time.Since(started) < stale)
			allOK = allOK && ok
			out = append(out, sourceHealth{ok, h})
		}
		w.Header().Set("Content-Type", "application/json")
		if !allOK {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(struct {
			OK      bool           `json:"ok"`
			Sources []sourceHealth `json:"sources"`
		}{allOK, out})
	})
	return mux
}
