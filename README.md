# Octopus

Reads new and changed session notes (`maica_cc__Participant_Note__c`) in
Salesforce and proposes follow-up records as `Suggestion__c`. See CLAUDE.md
for the principles and design.

Current stage: a **rules-based dummy suggester** (`internal/suggest/rules.go`)
that proposes `CREATE_RISK` when a note mentions a fall, and `CLINICAL_EVENT`
for each of a fall, hospital admission or choking. Octopus fills the date and
the author's Staff__c record (`assessedBy`, `reportedBy`) itself. Every
suggestion is written as **Shadow** unless `ALLOW_LIVE=true` *and* the type's
Mode is Live.

The model suggester (`internal/model`) can run through **OpenRouter**
(`SUGGESTER=openrouter`, `OPENROUTER_API_KEY`, `OPENROUTER_MODEL` = a pinned
slug, optional `OPENROUTER_PROVIDERS`, and `MODEL_MAX_TOKENS`, default 16384, which
includes any thinking), until a model hosted in Australia is
chosen. OpenRouter has no Australian region; notes reach it pseudonymised.
Config refuses it with `ALLOW_LIVE`. Each request
asks for zero data retention, no data collection, `store: false`, and only
providers that honour the JSON schema. The production provider still needs
privacy officer sign-off.
Notes are already pseudonymised before any suggester sees them, rules included.

How a note version is handled (`pipeline.Process`):
1. If Salesforce already has suggestions for this version, the suggester isn't
   asked again (a model could answer differently); only superseding is redone.
2. Names (client, author) and identifiers become tokens (`internal/pseudo`).
   With `ClientContext` on, the client's current risks and open goals are
   listed by handle (R1, R2), never by Id.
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

| Package | What it does |
|---|---|
| `cmd/octopus` | wiring, health endpoint (`GET /healthz`) |
| `internal/config` | settings from env |
| `internal/salesforce` | REST client (copied from vc-server) + client-credentials token source, sObject Collections, describe |
| `internal/sfstore` | the Salesforce queries and writes the pipeline needs |
| `internal/pipeline` | poller (checkpoint, retries) and per-note processing (validate, upsert, supersede) |
| `internal/registry` | `Suggestion_Action_Type__mdt` + describe; payload validation mirroring `SuggestionService.apply` |
| `internal/suggest` | `Suggester` interface and the dummy rules |
| `internal/pseudo` | names and identifiers to tokens and back; evidence mapped back by position |
| `internal/model` | model suggester: schema and prompt from the registry, provider-neutral `Client`; `modeltest` has a fake |
| `internal/notes` | note model, rich text → plain text, verbatim evidence check |
| `internal/checkpoint` | cursor persisted to a file (Fly volume) |

## Settings

| Env | Default | |
|---|---|---|
| `SF_LOGIN_URL` | required | My Domain URL (client credentials doesn't work on login/test.salesforce.com) |
| `SF_CLIENT_ID`, `SF_CLIENT_SECRET` | required | External Client App consumer key/secret |
| `SF_API_VERSION` | `v64.0` | |
| `POLL_INTERVAL` | `90s` | |
| `SETTLE_DELAY` | `60s` | notes newer than this wait for the next cycle |
| `BATCH_SIZE` | `200` | notes per query |
| `MAX_ATTEMPTS` | `5` | non-transient failures before a note is skipped (logged) |
| `CHECKPOINT_PATH` | `/data/checkpoint.json` | |
| `START_FROM` | now | RFC 3339; only used when there's no checkpoint |
| `ALLOW_LIVE` | `false` | |
| `ORG_TIMEZONE` | `Australia/Sydney` | dates a note by CreatedDate when it has no appointment date |
| `HTTP_ADDR` | `:8080` | |
| `LOG_LEVEL` | `info` | |

## Salesforce setup (not done yet)

1. External Client App with OAuth, **client credentials flow** enabled, run-as
   a dedicated integration user.
2. Permission set for that user:
   - Read: `maica_cc__Participant_Note__c` (Notes, Contact, Appointment Date),
     Contact (AccountId, FirstName, LastName), User (FirstName, LastName),
     Account, `Suggestion_Action_Type__mdt`, `Staff__c` (User__c, Inactive__c).
   - For client context (model stage): Risk__c (Client_Name__c, Category__c,
     Risk_Status__c), Goals__c (Client_Name__c, Goal__c, Status__c).
   - Read on every field named in a registry field map (Risk__c,
     Clinicial_Indicator__c), plus `Risk_Status__c`. The describe call only returns fields the user can
     see, and Octopus won't load a type whose fields it can't check.
   - Create/Edit on `Suggestion__c` (no edit on any target object).

## Run locally

```sh
go test ./...
SF_LOGIN_URL=https://<my-domain>.my.salesforce.com SF_CLIENT_ID=... SF_CLIENT_SECRET=... \
  CHECKPOINT_PATH=./data/checkpoint.json go run ./cmd/octopus
```

Deploying: see the comments at the top of `fly.toml`.

## Previewing what the model sees

```sh
set -a; . ./.env.sandbox; set +a
go run ./cmd/octopus preview "Edith Carrow"            # newest note
go run ./cmd/octopus preview --all 0019r00001KAs1ZAAT  # every note, by Account Id
go run ./cmd/octopus preview --note <note Id> --user-only "Edith Carrow"
```

Prints the system prompt and user message a model would be sent for a
client's session note: the pseudonymised note and the client's records, built
by the same code as a real run. No model is called and nothing is written.
A name matching several clients lists them; use the Id. The output is health
information (pseudonymised, but with the client's records): handle it like
the notes themselves.

`scripts/seed-notes.sh <sandbox alias>` creates synthetic clients and notes
to try it on.
