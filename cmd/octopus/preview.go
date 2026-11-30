package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"octopus/internal/model"
	"octopus/internal/notes"
	"octopus/internal/pipeline"
	"octopus/internal/sfstore"
)

// previewStore is what the preview command reads: the pipeline's store,
// plus finding a client and their notes.
type previewStore interface {
	pipeline.Store
	FindClients(ctx context.Context, idOrName string) ([]sfstore.Client, error)
	ClientNotes(ctx context.Context, clientID, noteID string, limit int) ([]notes.Note, error)
}

const previewUsage = `usage: octopus preview [--note <Id>] [--all] [--user-only] <client name or Account Id>

Prints the prompt a model would be sent for a client's newest session note
(or the note given, or all of them with --all), built by the same code as a
real run. No model is called and nothing is written to Salesforce.

The output is health information (pseudonymised, with the client's records):
handle it like the notes themselves.
`

// preview prints the model prompt for one or more of a client's notes. The
// notes go through pipeline.Process as in a real run, but the model client
// only records the request, and the store doesn't write.
func preview(ctx context.Context, w io.Writer, store previewStore, args []string) error {
	fs := flag.NewFlagSet("preview", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.Usage = func() { fmt.Fprint(w, previewUsage) }
	noteID := fs.String("note", "", "preview this note instead of the newest")
	all := fs.Bool("all", false, "preview every note, newest first")
	userOnly := fs.Bool("user-only", false, "leave out the system prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return errors.New("preview: give a client name or Account Id")
	}
	query := strings.Join(fs.Args(), " ") // names needn't be quoted

	clients, err := store.FindClients(ctx, query)
	if err != nil {
		return fmt.Errorf("finding the client: %s", pipeline.SafeError(err))
	}
	switch len(clients) {
	case 0:
		return fmt.Errorf("no client matches %q", query)
	case 1:
	default:
		fmt.Fprintf(w, "Several clients match %q:\n", query)
		for _, c := range clients {
			fmt.Fprintf(w, "  %s  %s\n", c.ID, c.Name)
		}
		return errors.New("preview: give the Account Id of the one you mean")
	}
	client := clients[0]

	limit := 1
	if *all || *noteID != "" {
		limit = 200
	}
	ns, err := store.ClientNotes(ctx, client.ID, *noteID, limit)
	if err != nil {
		return fmt.Errorf("loading notes: %s", pipeline.SafeError(err))
	}
	if len(ns) == 0 {
		if *noteID != "" {
			return fmt.Errorf("%s has no note %s", client.Name, *noteID)
		}
		return fmt.Errorf("%s has no session notes", client.Name)
	}
	reg, _, err := store.Registry(ctx)
	if err != nil {
		return fmt.Errorf("loading the registry: %s", pipeline.SafeError(err))
	}

	fmt.Fprintf(w, "Client: %s (%s)\nAction types in Shadow or Live: %d\n", client.Name, client.ID, len(reg))
	lastSystem := ""
	for _, n := range ns {
		staff, err := store.StaffByUser(ctx, []string{n.AuthorID})
		if err != nil {
			return fmt.Errorf("loading the author's Staff record: %s", pipeline.SafeError(err))
		}
		n.AuthorStaff = staff[n.AuthorID]

		capture := &capturingClient{}
		p := &pipeline.Processor{
			Store:         readOnly{store},
			Suggester:     &model.Suggester{Client: capture},
			ClientContext: true, // as a model run does
			Log:           slog.New(slog.DiscardHandler),
		}
		c, err := p.Process(ctx, n, reg)
		fmt.Fprintf(w, "\n######## Note %s (%s), dated %s\n", n.Name, n.ID, n.Date)
		switch {
		case err != nil:
			return fmt.Errorf("note %s: %s", n.ID, pipeline.SafeError(err))
		case c.Skipped != "":
			fmt.Fprintf(w, "A real run would skip this note (%s): nothing is sent.\n", c.Skipped)
			continue
		case capture.req == nil:
			fmt.Fprintln(w, "No action type can be offered for this note, so nothing is sent.")
			continue
		}
		if !*userOnly {
			if capture.req.System == lastSystem {
				fmt.Fprintln(w, "\n=== SYSTEM PROMPT: the same as above")
			} else {
				fmt.Fprintf(w, "\n=== SYSTEM PROMPT\n%s\n", capture.req.System)
			}
			lastSystem = capture.req.System
		}
		fmt.Fprintf(w, "\n=== USER MESSAGE\n%s\n", capture.req.User)
	}
	return nil
}

// capturingClient is a model.Client that records the request and answers
// with no suggestions.
type capturingClient struct{ req *model.Request }

func (c *capturingClient) Model() string { return "preview" }

func (c *capturingClient) Complete(_ context.Context, req model.Request) (model.Response, error) {
	c.req = &req
	out, _ := json.Marshal(map[string]any{"suggestions": []any{}})
	return model.Response{Output: out}, nil
}

// readOnly is a store that never writes, and reports no existing
// suggestions so that a note already handled is still previewed.
type readOnly struct{ pipeline.Store }

func (readOnly) Suggestions(context.Context, string) ([]pipeline.Existing, error) { return nil, nil }
func (readOnly) Upsert(context.Context, []pipeline.Suggestion) error              { return nil }
func (readOnly) Supersede(context.Context, []string) error                        { return nil }
