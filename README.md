# Octopus

Reads practitioner records in Salesforce and proposes follow-up records as
`Suggestion__c`. See CLAUDE.md for the principles and design.

Sources (`SOURCES`, default `notes`):

| Alias | Object | Read when |
|---|---|---|
| `notes` | `maica_cc__Participant_Note__c` (session notes) | created or changed (LastModifiedDate) |
| `ah` | `Assessment__c` (AH assessments) | completed: `Completed_At__c` is set by a flow when Status becomes Complete |
| `sah` | `HCP_Assessment__c` (SAH assessments) | completed, as above |
| `calls` | `Dialpad__Call_Log__c` (phone calls) | Baby Shark has summarised it and judged it relevant: `Call_Summarised_At__c` |

An assessment is read once when it's completed; later edits don't bring it
back, completing it again does. It's sent as a form: each filled-in field as
"Label: value" (labels shared by several fields, like "Details", are built
from the API name; formula, lookup, phone and email fields aren't sent), and
evidence must come from one field. Each action type can be limited to some
sources (`Sources__c` on the registry). `CLINICAL_EVENT` is for notes and
reassessments (`Assessment__c:reassessment`): a client's first assessment
restates their history, so it gets none, and a reassessment is sent with the
previous assessment's date so the model proposes only events since then.
`CREATE_INCIDENT` and `CREATE_COMPLAINT` (both Incidents & Complaints
records, told apart by Event Type) have the same sources; either it may be a stub for staff to complete, since a note rarely
holds a whole incident report. Every record is sent with its own date, so
"on Tuesday" can be turned into an event date. `UPDATE_PROFILE` updates the
client profile fields on the client's Account (medications, allergies,
mobility and so on) from any source; the profile is always in the client
context, so the model changes only what the record changes.

A phone call is read once Baby Shark has summarised it and judged it
relevant to care. Octopus reads Baby Shark's verbatim excerpts of the
transcript (a blank line between passages, each line "Speaker: words"), not
the summary, and evidence must come from one excerpt. The client is the
call's parent record (a Person Account, or a Contact's Account), the author
the call log's owner, and every speaker is pseudonymised. Action types with
a blank `Sources__c` apply to calls too.

Current stage: a **rules-based dummy suggester** (`internal/suggest/rules.go`)
that proposes `CREATE_RISK` when a note mentions a fall, and `CLINICAL_EVENT`
for each of a fall, hospital admission or choking. Octopus fills the date and
the author's Staff__c record (`assessedBy`, `reportedBy`) itself. Every
suggestion is written as **Shadow** unless `ALLOW_LIVE=true` *and* the type's
Mode is Live.

The model suggester (`internal/model`, calling a model through `internal/llm`) can run through **OpenRouter**
(`SUGGESTER=openrouter`, `OPENROUTER_API_KEY`, `OPENROUTER_MODEL` = a pinned
slug, optional `OPENROUTER_PROVIDERS`, `MODEL_MAX_TOKENS`, default 16384, which
includes any thinking, and `MODEL_REASONING_EFFORT`, default `low`: left to its
default, Gemini Flash thought for nearly two minutes and ~16,000 tokens on one
assessment, past the 90-second timeout, and gave the same answer that `low`
gave in five seconds), until a model hosted in Australia is
chosen. OpenRouter has no Australian region; notes reach it pseudonymised.
It may be used with `ALLOW_LIVE` (decision 2026-12-02), so Live types are
written as Pending for practitioners to review. Each request
asks for zero data retention, no data collection, `store: false`, and only
providers that honour the JSON schema. In that schema a payload is a list of
field/value pairs (field names per type, values as text), not an object with
a property per field: Anthropic compiles the schema into a grammar with size
limits (24 optional fields, and too large a grammar with seven types as objects).
Picklist values are listed in the prompt and checked by Octopus; a bad value
in an optional field is cleared (logged by key) rather than dropping the
suggestion. The production provider still needs
privacy officer sign-off.
Notes are already pseudonymised before any suggester sees them, rules included.

How a note version is handled (`pipeline.Process`):
1. If Salesforce already has suggestions for this version, the suggester isn't
   asked again (a model could answer differently); only superseding is redone.
2. Names (client, author) and identifiers become tokens (`internal/pseudo`).
   With `ClientContext` on, the client's current risks and open goals, their
   profile, and clinical events and incidents from the past year, are listed
   by handle (R1, R2), never by Id.
3. Proposals are mapped back: evidence is cut from the original note where the
   quote was found, so it's verbatim by construction; handles become Ids; a
   token Octopus didn't issue drops the proposal. Then the registry checks run.
4. All of the version's suggestions are written in one all-or-none upsert. A
   note can have several of one type (a fall and an admission: two events).
5. An open suggestion from an earlier version is superseded only if this
   version proposes the same suggestion again (same type, target and
   evidence). Anything else stays open: a duplicate is acceptable, a hidden
   suggestion isn't.

## Layout

Shared with Baby Shark (see CLAUDE.md): keep these free of Octopus's
suggestion logic.

| Package | What it does |
|---|---|
| `internal/salesforce` | REST client (copied from vc-server) + client-credentials token source, sObject Collections, describe |
| `internal/llm` | provider-neutral model `Client` and OpenRouter; `llmtest` has a fake |
| `internal/pseudo` | names and identifiers to tokens and back; evidence mapped back by position |
| `internal/text` | rich text → plain text, verbatim evidence checks |
| `internal/checkpoint` | a poller's state persisted to a file (Fly volume) |
| `internal/safeerr` | errors described for logs without record content; whether a retry may work |

Baby Shark only (see CLAUDE.md):

| Package | What it does |
|---|---|
| `cmd/babyshark` | settings, wiring, health endpoint; deployed with `fly.babyshark.toml` |
| `internal/babyshark` | call-log query, the poller and its per-call state, client names, model and dummy summarisers, Salesforce and dry-run writers |
| `internal/babyshark/dialpad` | Dialpad transcripts |

Octopus only:

| Package | What it does |
|---|---|
| `cmd/octopus` | wiring, health endpoint (`GET /healthz`) |
| `internal/config` | settings from env |
| `internal/sfstore` | the Salesforce queries and writes the pipeline needs; `assessments.go` renders an assessment as a form |
| `internal/pipeline` | one poller per source (checkpoint, retries) and per-record processing (validate, upsert, supersede) |
| `internal/registry` | `Suggestion_Action_Type__mdt` + describe; payload validation mirroring `SuggestionService.apply` |
| `internal/suggest` | `Suggester` interface and the dummy rules |
| `internal/model` | model suggester: schema and prompt from the registry |
| `internal/source` | the sources and the `Record` each becomes |

## Settings

| Env | Default | |
|---|---|---|
| `SF_LOGIN_URL` | required | My Domain URL (client credentials doesn't work on login/test.salesforce.com) |
| `SF_CLIENT_ID`, `SF_CLIENT_SECRET` | required | External Client App consumer key/secret |
| `SF_API_VERSION` | `v64.0` | |
| `POLL_INTERVAL` | `90s` | |
| `SETTLE_DELAY` | `60s` | records newer than this wait for the next cycle |
| `BATCH_SIZE` | `200` | records per query |
| `MAX_ATTEMPTS` | `5` | non-transient failures before a record is skipped (logged) |
| `SOURCES` | `notes` | comma-separated: `notes`, `ah`, `sah`, `calls` |
| `CHECKPOINT_DIR` | `/data` | one `<object>.json` checkpoint per source (replaces `CHECKPOINT_PATH`) |
| `START_FROM` | now | RFC 3339; only used when there's no checkpoint |
| `ALLOW_LIVE` | `false` | |
| `ORG_TIMEZONE` | `Australia/Sydney` | dates a note by CreatedDate when it has no appointment date |
| `HTTP_ADDR` | `:8080` | |
| `LOG_LEVEL` | `info` | |

## Salesforce setup

1. External Client App with OAuth, **client credentials flow** enabled, run-as
   a dedicated integration user.
2. Permission set for that user: `Octopus` (in source since 2026-12-15;
   retrieved from the sandbox, where it was made by hand):
   - Read: `maica_cc__Participant_Note__c` (Notes, Contact, Appointment Date),
     Contact (AccountId, FirstName, LastName), User (FirstName, LastName),
     Account, `Suggestion_Action_Type__mdt`, `Staff__c` (User__c, Inactive__c).
   - For client context (model stage): Risk__c (Client_Name__c, Category__c,
     Risk_Status__c), Goals__c (Client_Name__c, Goal__c, Status__c).
   - Read on every field named in a registry field map (Risk__c,
     Clinicial_Indicator__c), plus `Risk_Status__c`. The describe call only returns fields the user can
     see, and Octopus won't load a type whose fields it can't check.
   - Create/Edit on `Suggestion__c` (no edit on any target object).
3. For assessments and incidents: the `Octopus_Sources` permission set (in
   source), read on both assessment objects and `Incidents_Complaints__c` and
   every custom field on them, plus Goals__c's fields and the client profile
   fields on Account. Regenerate it with `scripts/gen-sources-permset.py <org>` after
   fields are added (a field the user can't read is silently not sent), then
   deploy it and assign it to the integration user.

### Deploying to production

The production org's alias is `vc`. Every registry type in source is
**Shadow**: a deploy sets production's modes to what the files say, so change
a file before deploying if a type should be Live (the sandbox has them all
Live).

1. By hand first: the `octopus` and `babyshark` integration users, each with
   the **Salesforce API Integration** permission set licence, and their
   External Client Apps (client credentials, run-as that user).
2. Deploy everything, dry run first. Name our test classes: `RunLocalTests`
   would also run every other test in the org.
   ```sh
   cd salesforce
   T="--test-level RunSpecifiedTests --tests SuggestionServiceTest --tests SuggestionPanelControllerTest --tests SuggestionTriggerHandlerTest --tests CallSummaryControllerTest"
   sf project deploy start --dry-run --target-org vc --source-dir force-app $T
   sf project deploy start           --target-org vc --source-dir force-app $T
   ```
3. Then by hand: assign `Octopus` and `Octopus_Sources` to the octopus user,
   `Baby_Shark` to the babyshark user, `Call_Summary_Read` to staff and
   `Suggestion_Sample_Review` to whoever reviews samples; place the review
   panel (Account page), Suggestion Changes (Suggestion page) and Call Summary
   (Task page, above Dialpad Ai) in Lightning App Builder; check Dialpad's
   package licence is site-wide, as in the sandbox.

To deploy only Baby Shark's parts (its fields, value set, permission sets and
the Call Summary component, nothing of Octopus's), for instance after a
change to its permission set:
```sh
scripts/deploy-babyshark.sh vc            # dry run
scripts/deploy-babyshark.sh vc --deploy
```

## Run locally

```sh
go test ./...
SF_LOGIN_URL=https://<my-domain>.my.salesforce.com SF_CLIENT_ID=... SF_CLIENT_SECRET=... \
  CHECKPOINT_DIR=./data SOURCES=notes,ah,sah go run ./cmd/octopus
```

Deploying: see the comments at the top of `fly.toml`.

## Previewing what the model sees

```sh
set -a; . ./.env.sandbox; set +a
go run ./cmd/octopus preview "Edith Carrow"              # newest note
go run ./cmd/octopus preview --source ah "Edith Carrow"  # newest AH assessment (sah for SAH)
go run ./cmd/octopus preview --all 0019r00001KAs1ZAAT    # every note, by Account Id
go run ./cmd/octopus preview --record <Id> --user-only "Edith Carrow"
```

Prints the system prompt and user message a model would be sent for a
client's note or assessment: the pseudonymised record and the client's
records, built by the same code as a real run. Assessments of any status are
shown (a real run reads one only once it's Complete). No model is called and nothing is written.
A name matching several clients lists them; use the Id. The output is health
information (pseudonymised, but with the client's records): handle it like
the notes themselves.

`scripts/seed-notes.sh <sandbox alias>` creates synthetic clients, notes and
assessments to try it on.

Baby Shark has the same for one call (settings as for running it, e.g.
`set -a; . ./.env.babyshark.sandbox; set +a`):

```sh
go run ./cmd/babyshark preview <call log Id>           # what the model would be sent
go run ./cmd/babyshark preview --model <call log Id>   # and what would be written (SUMMARISER=openrouter)
```

It prints the call's transcript, pseudonymised as in a real run, with the
system prompt; `--model` also calls the model and prints the relevance,
classification, summary and excerpts, with names put back. Nothing is
written to Salesforce. This is how the privacy officer examines the
pseudonymisation (CLAUDE.md, decision 2026-12-15). The output is health
information: handle it like the call itself.

What's replaced, what gets through and why is in
[docs/pseudonymisation.md](docs/pseudonymisation.md).
