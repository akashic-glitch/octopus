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

	"octopus/internal/llm"
	"octopus/internal/model"
	"octopus/internal/pipeline"
	"octopus/internal/sfstore"
	"octopus/internal/source"
)

// previewStore is what the preview command reads: the pipeline's store,
// plus finding a client and their records.
type previewStore interface {
	pipeline.Store
	FindClients(ctx context.Context, idOrName string) ([]sfstore.Client, error)
	ClientRecords(ctx context.Context, src source.Spec, clientID, id string, limit int) ([]source.Record, error)
}

const previewUsage = `usage: octopus preview [--source notes|ah|sah|calls] [--record <Id>] [--all] [--user-only] <client name or Account Id>

Prints the prompt a model would be sent for a client's newest session note
(or newest assessment with --source ah or sah, or relevant phone call with
--source calls; the record given; or all of them with --all), built by the
same code as a real run. No model is called and nothing is written to
Salesforce. Assessments of any status are shown; a real run reads one only
once it's Complete.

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
	srcName := fs.String("source", "notes", "which records: notes, ah, sah or calls")
	recordID := fs.String("record", "", "preview this record instead of the newest")
	fs.StringVar(recordID, "note", "", "the same as --record")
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
	src, ok := source.Lookup(*srcName)
	if !ok {
		return fmt.Errorf("preview: unknown source %q (want notes, ah, sah or calls)", *srcName)
	}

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
	if *all || *recordID != "" {
		limit = 200
	}
	ns, err := store.ClientRecords(ctx, src, client.ID, *recordID, limit)
	if err != nil {
		return fmt.Errorf("loading records: %s", pipeline.SafeError(err))
	}
	if len(ns) == 0 {
		if *recordID != "" {
			return fmt.Errorf("%s has no %s %s", client.Name, src.Kind, *recordID)
		}
		return fmt.Errorf("%s has no %ss", client.Name, src.Kind)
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
		fmt.Fprintf(w, "\n######## %s %s (%s), dated %s\n", capitalise(src.Kind), n.Name, n.ID, n.Date)
		if src.IsAssessment() && n.Status != "Complete" {
			fmt.Fprintf(w, "Status %s: a real run only reads an assessment once it's Complete.\n", orBlank(n.Status))
		}
		switch {
		case err != nil:
			return fmt.Errorf("note %s: %s", n.ID, pipeline.SafeError(err))
		case c.Skipped != "":
			fmt.Fprintf(w, "A real run would skip this record (%s): nothing is sent.\n", c.Skipped)
			continue
		case capture.req == nil:
			fmt.Fprintln(w, "No action type can be offered for this record, so nothing is sent.")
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

// capturingClient is an llm.Client that records the request and answers
// with no suggestions.
type capturingClient struct{ req *llm.Request }

func (c *capturingClient) Model() string { return "preview" }

func (c *capturingClient) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	c.req = &req
	out, _ := json.Marshal(map[string]any{"suggestions": []any{}})
	return llm.Response{Output: out}, nil
}

// readOnly is a store that never writes, and reports no existing
// suggestions so that a note already handled is still previewed.
type readOnly struct{ pipeline.Store }

func (readOnly) Suggestions(context.Context, string) ([]pipeline.Existing, error) { return nil, nil }
func (readOnly) Upsert(context.Context, []pipeline.Suggestion) error              { return nil }
func (readOnly) Supersede(context.Context, []string) error                        { return nil }

func capitalise(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func orBlank(s string) string {
	if s == "" {
		return "(blank)"
	}
	return s
}
