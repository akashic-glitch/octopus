package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"octopus/internal/babyshark"
	"octopus/internal/babyshark/dialpad"
	"octopus/internal/safeerr"
)

func yesNo(b bool) string {
	if b {
		return "found"
	}
	return "not found"
}

const previewUsage = `usage: babyshark preview [--model] [--user-only] <call log Id>

Prints what Baby Shark's model would be sent for one call: the call's
transcript from Dialpad, pseudonymised by the same code as a real run, with
the system prompt. With --model it also sends it to the model
(SUMMARISER=openrouter and its OPENROUTER_* settings) and prints what would
be written: relevance, classification, summary and excerpts, with names put
back. Nothing is written to Salesforce. Works on any call log, whether or
not a real run would pick it up.

The output is health information: the transcript is pseudonymised only in
part, and --model's output has real names. Handle it like the call itself.
`

// previewCalls finds one call log.
type previewCalls interface {
	Call(ctx context.Context, logID string) (babyshark.Call, bool, error)
}

type previewDeps struct {
	Calls       previewCalls
	Transcripts babyshark.Transcripts
	People      babyshark.People
	// Summariser builds the request; with --model it's also called, so it
	// needs a model client then.
	Summariser *babyshark.ModelSummariser
	CanCall    bool // the model's settings are present
}

func preview(ctx context.Context, w io.Writer, d previewDeps, args []string) error {
	fs := flag.NewFlagSet("preview", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.Usage = func() { fmt.Fprint(w, previewUsage) }
	callModel := fs.Bool("model", false, "also send it to the model and print what would be written")
	userOnly := fs.Bool("user-only", false, "leave out the system prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("preview: give one call log Id")
	}
	if *callModel && !d.CanCall {
		return errors.New("preview: --model needs SUMMARISER=openrouter, OPENROUTER_API_KEY and OPENROUTER_MODEL")
	}
	logID := fs.Arg(0)

	call, ok, err := d.Calls.Call(ctx, logID)
	if err != nil {
		return fmt.Errorf("reading the call log: %s", safeerr.Describe(err))
	}
	if !ok {
		return fmt.Errorf("no call log %q", logID)
	}
	if call.CallID == "" {
		return errors.New("the call log has no Dialpad call ID")
	}
	tr, err := d.Transcripts.Transcript(ctx, call.CallID)
	if errors.Is(err, dialpad.ErrNoTranscript) {
		return errors.New("Dialpad has no transcript for this call (yet)")
	}
	if err != nil {
		return fmt.Errorf("getting the transcript: %s", safeerr.Describe(err))
	}
	in := babyshark.Input{Call: call, Transcript: tr}
	if in.People, err = d.People.CallPeople(ctx, call); err != nil {
		return fmt.Errorf("reading the call's people: %s", safeerr.Describe(err))
	}
	if in.People.Client.IsZero() {
		fmt.Fprintln(w, "Note: no client name found on the call log's parent record, so the client isn't replaced unless they speak.")
	}
	fmt.Fprintf(w, "Names from Salesforce: client %s, call owner %s, %d from the client's record (GP, contacts, relatives).\n\n",
		yesNo(!in.People.Client.IsZero()), yesNo(!in.People.Owner.IsZero()), len(in.People.Related))

	req := d.Summariser.Request(in)
	if !*userOnly {
		fmt.Fprintf(w, "=== System prompt (%s) ===\n%s\n\n", babyshark.PromptVersion, req.System)
	}
	fmt.Fprintf(w, "=== User message: what the model is sent ===\n%s\n", req.User)
	if !*callModel {
		return nil
	}

	fmt.Fprintf(w, "\n=== From %s: what would be written ===\n", d.Summariser.Model())
	s, err := d.Summariser.Summarise(ctx, in)
	if err != nil {
		return fmt.Errorf("model: %s", safeerr.Describe(err))
	}
	if err := s.Validate(); err != nil {
		fmt.Fprintf(w, "Would NOT be written: %s\n", err)
	} else if err := s.CheckExcerpts(tr); err != nil {
		fmt.Fprintf(w, "Would NOT be written: %s\n", err)
	}
	fmt.Fprintf(w, "Relevant: %v\nClassification: %s\n\nSummary:\n%s\n", s.Relevant, s.Classification, s.Text)
	if len(s.Excerpts) == 0 {
		fmt.Fprintln(w, "\nExcerpts: none")
		return nil
	}
	fmt.Fprintf(w, "\nExcerpts (%d):\n", len(s.Excerpts))
	for i, e := range s.Excerpts {
		fmt.Fprintf(w, "\n[%d]\n%s\n", i+1, strings.TrimSpace(e))
	}
	return nil
}
