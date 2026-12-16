# Octopus

Octopus is a small service that reads new practitioner records in Salesforce (session notes first) and **proposes** the follow-up records they imply: a new Risk, a Goal update, an appointment request for customer service, and so on. Practitioners approve, edit or dismiss each proposal in Salesforce or the mobile app. Octopus never creates clinical records itself.

Organisation: aged-care provider on Salesforce Enterprise Edition (core platform, not Health Cloud; no Einstein/Prompt Builder). Design doc: https://claude.ai/artifact/JYKNFFtkF5mFC1xsA3epqW

## Non-negotiable principles

- **Propose, don't create.** Octopus writes only to `Suggestion__c` (and, later, publishes `Suggestions_Ready__e`). Its integration user has no create/edit access to Risk__c, Goal, Case or any target object.
- **Humans approve as themselves.** Approval runs in Salesforce (`SuggestionService.apply`) with the practitioner's own permissions, so records are owned and audited to them.
- **Never suppress.** Octopus may add suggestions; it must never decide that something is *not* an incident, hide a suggestion, or mark one resolved. One recorded exception: Baby Shark's relevance filter on call logs (decision 2026-12-15, under Baby Shark below), which keeps clearly irrelevant calls from Octopus, with safeguards.
- **Evidence or nothing.** Every suggestion carries an `Evidence_Quote__c` that appears verbatim in the source text. Proposals without one are dropped before writing.
- **The model chooses from a menu.** It picks action types from the registry and fills their fields. It never chooses which Salesforce operations to run, and its output is validated against the registry before anything is written. Note text is untrusted input.
- **Health information.** Treat note text as health information even after pseudonymisation. Never log note text, payloads or evidence quotes. The target is a model provider with zero data retention and an Australian region; the final choice is pending privacy officer sign-off. **Interim decision (2026-11-30, project lead):** until a model hosted in Australia is chosen, Octopus may use OpenRouter (no Australian region) with real notes. Pseudonymisation and zero retention are the protections in the meantime. Every request sets `provider.zdr: true`, `data_collection: "deny"`, `store: false`. **Decision 2026-12-02 (project lead):** config no longer refuses OpenRouter with `ALLOW_LIVE`, so model suggestions of Live types are written as Pending and reach practitioners (who still review every one). The privacy officer's agreement to this interim arrangement isn't recorded yet. It ends when an Australian-hosted model is chosen.
- **Pseudonymisation is partial.** `internal/pseudo` replaces only names Octopus knows: the client (`[CLIENT]`), the note's author (`[STAFF_1]`), plus phone numbers, emails and long ID numbers (`[ID_n]`), and street addresses by their shape (`[ADDRESS_n]`, since 2026-12-16: a number, capitalised words and a street type, "12 High St"; or capitalised words and a full street type, "Banksia Crescent"; suburbs aren't replaced). Family members aren't reliably recorded in Salesforce, and related contacts only when relevant to care, so other people's names in a note (a daughter, a neighbour, a GP) reach the model unchanged. The privacy officer has accepted this for now: related contacts are not pseudonymised unless testing samples of pseudonymised notes and context turns up problems. The main protections are meant to be zero retention and the Australian region. Under the interim OpenRouter arrangement there's no Australian region, so zero retention is the only one left. Two exceptions: someone who shares the client's surname ("her daughter Susan Whitaker") gets a `[FAMILY_n]` token, so the model doesn't mistake them for the client; and people named in an assessment's own contact and GP fields get `[CONTACT_n]` tokens. A relative's first name on its own ("Susan said") still gets through, and assessments' free-text fields about family, carers and supports carry many more names than notes.

## Architecture

```
Practitioner (mobile app / desktop) → session note saved in Salesforce
Octopus (Fly.io, Sydney, own Fly app) polls for new/changed notes
  → reads note or completed assessment + client context (current Risks and open Goals with their content, the client's profile, clinical events and incidents from the past year)
  → pseudonymises (swap client, family, staff names for tokens; strip IDs)
  → model: which registry action types apply + draft payloads + evidence quote each
  → re-insert names, validate against registry + picklists, check evidence verbatim
  → upsert Suggestion__c (Pending if type Mode = Live, Shadow if Mode = Shadow)
Practitioner reviews in the Account-page panel or the mobile app → apply/dismiss
```

The mobile app is separate: its own External Client App, its own Go server on Fly.io (Sydney). Octopus and the app never talk directly; Salesforce is the hub. Keep separate Fly apps and secrets.

## Salesforce: already built and deployed to the dev sandbox

Source lives in `salesforce/` (Salesforce DX project; deploy with `sf project deploy start --source-dir force-app --target-org <alias>`).

### Suggestion__c
| Field | Type | Notes for Octopus |
|---|---|---|
| Name | Auto number (SUG-000123) | don't set |
| Status__c | Picklist | Pending, Accepted, Accepted with edits, Dismissed, Superseded, Expired, Shadow. Restricted picklist. Octopus sets Pending/Shadow on create, Superseded on rerun. `SuggestionTrigger` rejects Superseded unless the current status is Pending or Shadow |
| Action_Type__c | Text | registry key, e.g. `CREATE_RISK` |
| Client__c | Lookup(Account), **required** | clients are **Person Accounts**; Octopus skips notes with no client |
| Assigned_To__c | Lookup(User) | normally the note's author |
| Source_Object__c | Text, **required** | API name of the source record's object |
| Source_Record_Id__c | Text(18) | |
| Source_Version__c | Date/Time | source LastModifiedDate when read; drives the stale check |
| Target_Record_Id__c | Text(18) | only for Update action types |
| Proposed_Payload__c | Long text (JSON) | keys = the registry field map's keys |
| Final_Payload__c, Previous_Values__c, Created_Record_Id__c, Reviewed_By__c, Reviewed_At__c, Dismiss_Reason__c, Dismiss_Note__c, Error__c | | set by Salesforce on review; Octopus doesn't touch. Previous_Values__c (2026-12-07): for an applied update, the target's values just before, of the fields it changed (JSON keyed like the payload; very long values are replaced by a note so apply never fails on length) |
| Evidence_Quote__c | Long text | verbatim from source |
| Rationale__c | Text(255) | one line, plain words |
| Confidence__c | Number 0–1 | |
| Run_Id__c | Text(18) | groups one run on one source version |
| Idempotency_Key__c | Text, External Id, unique | hash(source id + source version + action type + target + ordinal); the ordinal numbers several suggestions of one type in one version. Always **upsert** on this |
| Model__c, Prompt_Version__c | Text | for comparing versions |
| Verdict__c, Verdict_Note__c, Verdict_By__c, Verdict_At__c | | sample review (2026-12-04): an admin's judgement (Correct, Correct with changes, Wrong, Already recorded), mainly of Shadow suggestions, for reports. `SuggestionTrigger` stamps By/At; a verdict never changes Status__c. Permission set `Suggestion_Sample_Review` (view all suggestions, edit the verdict). Octopus doesn't touch them |

### Suggestion_Action_Type__mdt (the registry)
The **key is the record's API name (DeveloperName)**, e.g. `CREATE_RISK`; the label ("New risk") is display only. There is no separate key field. Read with SOQL (`getInstance` truncates long text).

Fields: `Target_Object__c`, `Operation__c` (Create/Update), `Field_Map__c` (JSON, below), `Mode__c` (Off/Shadow/Live), `Confidence_Threshold__c`, `Dismiss_Requires_Note__c`, `Escalate_On_Dismiss__c`, `Expiry_Days__c`, `Sources__c` (comma-separated source object API names the type may be proposed for; blank = all; `:reassessment` after an assessment object limits it to a client's assessments after their first). `CLINICAL_EVENT` is for notes and reassessments (decision 2026-12-01, management: practitioners transcribe events from reassessments by hand and don't want the double entry). A first assessment restates history, so it gets none; a reassessment is sent with the previous assessment's date, and the prompt asks for events only since then. Octopus must only propose types whose Mode is Shadow or Live, and should honour the threshold. **Modes in source are all Shadow** (2026-12-15, project lead): production starts in Shadow, and a deploy sets an org's modes to what the files say. The sandbox has all eight Live, set by hand; don't deploy the registry files to it without setting them Live first (or retrieve its copies).

Field map format (CREATE_RISK, live in sandbox):
```json
{
  "fields": {
    "details":          { "field": "Risk_Details__c",          "required": true },
    "category":         { "field": "Category__c",              "required": true },
    "whoIsAtRisk":      { "field": "Who_Is_At_Risk__c" },
    "impactedActivity": { "field": "Impacted_Activity__c" },
    "controlMeasures":  { "field": "Risk_Control_Measures__c" },
    "impact":           { "field": "Risk_Impact__c" },
    "probability":      { "field": "Risk_Probability__c" },
    "reviewDate":       { "field": "Review_Date__c" },
    "sensitive":        { "field": "Sensitive_Risk__c" },
    "dateAdded":        { "field": "Date_Added__c",            "required": true },
    "assessedBy":       { "field": "Assessed_By__c" }
  },
  "clientField": "Client_Name__c",
  "defaults": { "Risk_Status__c": "Current" }
}
```
Optional keys: `sourceField` (lookup on the target set to the source record), `ownerQueue` (queue DeveloperName, for Cases). A field entry may have `values` (a list) to offer only some of a picklist's values; Octopus enforces it, Salesforce's apply doesn't.

**Filled by Octopus, not the model:** `dateAdded` (the note's date) and `assessedBy` (the note author's Staff__c record: `Staff__c.User__c` = the note's CreatedById; Staff is a custom object, not User).
**Filled by the model:** everything else. Picklist/multi-picklist values must be exact API values (multi-select joined with `;`). Fetch allowed values via the describe API and put them in the prompt.

Apex validation in `apply` rejects: unknown payload keys, missing required fields, inactive picklist values, over-length text. Mirror these checks in Octopus so bad proposals never reach a practitioner.

### Review surfaces (done)
- `suggestionReviewPanel` LWC on the client Account page (desktop). For an update, text fields show a word diff against the record's current text.
- `suggestionDetail` LWC ("Suggestion Changes") for the Suggestion record page, any status: proposed values; once applied, what the update changed on the record (from Previous_Values__c) and what the reviewer edited. Shares `c/suggestionUtils` (display helpers, word diff) with the panel. Add it to the page in Lightning App Builder.
- Invocable actions for the mobile app, called with the practitioner's token:
  `POST /services/data/v64.0/actions/custom/apex/SuggestionApplyAction` and `.../SuggestionDismissAction`.

## Octopus: what to build

Language: **Go**, to match the mobile app's server (one language for the team to maintain; the work is I/O integration, not ML).

1. **Auth:** new External Client App (not a Connected App: those can't be created since Spring '26) with OAuth client-credentials flow, run-as a dedicated integration user. Permission set `Octopus` (in source since 2026-12-15; retrieved from the sandbox, where it was made by hand): read session notes, Accounts, Contacts, assessments, Risk__c, Goals__c, Clinical Events, Staff__c, registry; create/edit Suggestion__c only. Plus `Octopus_Sources` (generated, below).
2. **Polling** every 1–2 min: notes with LastModifiedDate > last checkpoint (persist the checkpoint). Later: Flow → platform event → Pub/Sub API.
3. **Per note:** load registry (Live/Shadow types), client context, picklist values; pseudonymise; call model with structured (JSON schema) output; de-pseudonymise; validate; drop low-confidence; upsert suggestions (all or none per note version; a version that already has suggestions isn't sent to the model again); mark open suggestions from earlier versions as Superseded **only when this version proposes the same suggestion again** (same type, target and evidence). Never supersede on type alone: that would hide a suggestion. Duplicates are acceptable; hidden suggestions are not.
4. **Start with a rules-based dummy suggester** behind an interface, so the pipeline works end to end before any model or real notes are involved. Then swap in the model, in Shadow mode, for `CREATE_RISK`, `UPDATE_RISK`, `CREATE_GOAL`, `UPDATE_GOAL`, `CLINICAL_EVENT` and `CREATE_INCIDENT`.

**Client context (decision 2026-11-30, project lead):** Octopus sends the client's current risks in full (category, details, who is at risk, impacted activity, control measures, impact, probability, review date) and goals not yet achieved in full (goal, status, progress, related to, plan, barriers, target and review dates), pseudonymised like the note, with no limit on amount. The client's profile (the UPDATE_PROFILE fields on their Account) is always included, even when blank. Clinical events from the past 12 months (category, date, detail; decision 2026-12-01) and incidents and complaints from the past 12 months (type, date, status, summary) are included too, so a model can say when an event it proposes may repeat one on file; they can't be update targets. A model can't propose a useful update without the record's content. Fields are labelled with the field-map payload keys. An update replaces each field it includes, so the prompt asks for the whole new text of a field, keeping what's already there. The review panel shows each field's current value under the proposed one for Update suggestions.
5. **Ops:** structured logs with ids and counts only; retries with idempotent upserts; a health endpoint; secrets in Fly secrets.

### Sources

Octopus reads several kinds of record (`internal/source`), each with its own poller and checkpoint (`SOURCES`, `CHECKPOINT_DIR`):

- **Session notes**, `maica_cc__Participant_Note__c` (fields in salesforce/maica_cc__Participant_Note__c.csv; text in `maica_cc__Notes__c`). Read when created or changed (LastModifiedDate).
- **AH assessments**, `Assessment__c` (Allied Health; record types per discipline; `Practitioner__c` is the author), and **SAH assessments**, `HCP_Assessment__c` (Support at Home and CHSP; the creator is the author). Both link to the client by `Client_Name__c` → Account, have `Status__c` (Draft, Complete) and `Completed_At__c`, set by a before-save flow (in source) when Status becomes Complete. Octopus polls on `Completed_At__c`: an assessment is read once when completed, edits after completion don't trigger it, completing it again does. Differences in content between the two don't matter to Octopus.
  - Sent as a form: each filled-in custom field as "Label: value", fields separated by blank lines, and evidence must come from one field (the prompt asks for it to start with the field's label). Labels shared by several fields ("Details", "Support Required": short labels for a form layout) are built from the API name. Formula, lookup, phone and email fields aren't sent; nor are the GP fields (`GP__c` is a formula with the practice address), though contact and GP names are read for pseudonymisation.
  - The SAH flow `HCP_Assessment_Account_Info` copies contact and living-situation details from the client's Account into the assessment on save.
  - The integration user reads them through the `Octopus_Sources` permission set, generated from the objects' describes by `scripts/gen-sources-permset.py`: regenerate it when fields are added, or new fields are silently not sent.
- An assessment is a **reassessment** when the client has an earlier assessment of the same object (by CreatedDate) that isn't a Draft; ones from before Status__c existed are blank, and count. Its date (`Assessment_Date__c`, else CreatedDate) goes to the model as the previous assessment's date.
- **Phone calls**, `Dialpad__Call_Log__c` (`calls`; added 2026-12-15), once Baby Shark has summarised them and judged them relevant (`Call_Relevant__c`). Octopus reads Baby Shark's verbatim excerpts (`Call_Excerpts__c`), never its summary and never the transcript; evidence must come from one excerpt (like a form's field), so it's always what was said. Polled on `Call_Summarised_At__c`: read once, and again only if Baby Shark summarises the call again.
  - Client: the call's parent record, a Person Account or a Contact counted through its Account (15- or 18-character Id); a call about anything else has no client and is skipped. Author: the call log's owner (the staff member whose call it was; none if a queue owns it), whose Staff__c record fills the staff fields. Date: `Dialpad__Time_of_Call__c` in the org's time zone.
  - Pseudonymised like an assessment: client and owner, plus every speaker label in the excerpts as `[CONTACT_n]` (Octopus can't tell other staff from family, so they're contacts too).
  - Action types with a blank `Sources__c` apply to calls too: set `Sources__c` on any type that shouldn't (`Dialpad__Call_Log__c` names the object).
  - Salesforce's stale check compares the call log's LastModifiedDate, which Dialpad and Baby Shark can change after Octopus reads it, so "source has changed" warnings on call suggestions are likely and usually harmless. A reviewer who can't read the call log sees every one as stale.
  - The integration user reads the five call log fields it queries through `Octopus_Sources` (added to `scripts/gen-sources-permset.py`).
- Each record carries two times: its **version** (the poll position and the identity of what was handled: LastModifiedDate for notes, `Completed_At__c` for assessments, `Call_Summarised_At__c` for calls; "already handled" matches on `Run_Id__c`, a hash of record Id and version) and its **LastModifiedDate when read**, written as `Source_Version__c` for Salesforce's stale check.
- Later sources: case conferences, perhaps Slack messages, prepared by Baby Shark (below). Care plans are client-facing S-Docs reports, not records, and out of scope for now.

## Baby Shark

**Decision 2026-12-14** (after the management demo): Baby Shark is a companion service that prepares sparse, unstructured records for Octopus: it fetches them (call transcripts from Dialpad first; case conferences and perhaps Slack later), summarises and classifies them, and writes the result back to Salesforce. Octopus then reads Baby Shark's output as one of its sources. They never talk directly; Salesforce is the hub.

**Decision 2026-12-15 (project lead): Baby Shark also keeps Octopus's costs down.** Most calls are clinically irrelevant and many are long; sending each whole transcript to Octopus, with its strong model and full client context, would multiply its cost. Baby Shark reads every transcript with a cheaper model and no client context, and passes Octopus only what bears on care:
- **Relevance flag.** Baby Shark marks each call relevant or not relevant to care. Octopus reads only relevant calls. This is a model deciding a record isn't worth reading, an exception to *Never suppress* accepted for cost, with these safeguards:
  - bias to relevant: only calls that are clearly administrative (rescheduling, billing, wrong numbers, messages left) are marked not relevant; when in doubt, relevant;
  - staff see every call's summary and flag on the Task page (`callSummary`), so a wrong flag is visible;
  - a small random sample of not-relevant calls goes to Octopus anyway or to review, to measure what the filter misses (ties in with the recall question under Open questions).
- **Verbatim excerpts.** For a relevant call, Baby Shark's model picks the passages that bear on care, with their speakers. Baby Shark checks each word for word against the transcript (dropping any that don't match) and writes them to the call log. Octopus reads the excerpts, not the transcript, as the source text, and checks its evidence quotes against them, so evidence still comes from what was said.
- **Transcripts aren't stored** anywhere: not in Salesforce, not on Baby Shark's volume beyond the moment it handles the call. The excerpts are what's kept.

**Decision 2026-12-15 (privacy officer, via project lead): OpenRouter may be used for call transcripts only once they're anonymised.** What "anonymised" requires is to be confirmed (open question below): our pseudonymisation is partial, and transcripts name many more third parties than notes.

**Decision 2026-12-15 (project lead): limited testing with real production call transcripts** through OpenRouter, using the speaker-based pseudonymisation as it stands, so the privacy officer can examine the pseudonymised transcripts and decide what "anonymised" must mean. Testing only: it isn't agreement to run Baby Shark's model on calls in general, which waits for the privacy officer. The privacy officer examines the output of `babyshark preview <call log Id>` (what the model is sent; `--model` adds what would be written), which writes nothing to Salesforce; run Baby Shark itself in production only with `WRITER=dry-run` during testing.
- Dialpad's transcripts name each speaker on every line and mark them as a Dialpad user (`user_id`: staff) or contact (`contact_id`: the other party), so speakers can be tokenised: staff as `[STAFF_n]`, the other party as `[CLIENT]` or `[CONTACT_n]`, with every word of each speaker's name replaced wherever it's spoken, first names included; plus the client from the parent record and phone numbers, emails and ID numbers as in `internal/pseudo`.
- Not caught: people who are named but don't speak (a GP, a pharmacist, a neighbour), and names the transcription misspells.
- Direction (project lead, 2026-12-15): widen the names replaced to every name Salesforce knows (all clients, staff, contacts, GP names), perhaps with street names from addresses, rather than adding a name-detection model or service. In three tiers:
  1. **Names tied to the call** (built 2026-12-16, prompt `call-2`): besides the speakers and the client, the call log's owner (`[STAFF_1]`, whether or not they speak), and the GP, primary, alternative, preferred and referral contacts on the client's Account and its related contacts (`AccountContactRelation`, inactive ones too) as `[CONTACT_n]`, in every form, first names included. Where Salesforce says who they are (the lookup's meaning, or `Relationship_to_Client__c`), the model is told ("[CONTACT_1]: the client's GP") before the transcript; free-text descriptions aren't used, since they can hold names. `internal/babyshark/people.go`.
  2. **Every name in Salesforce**, full names only, a surname alone only after a title, with a list of ordinary and clinical words never replaced. Not built: it needs Baby Shark to read every client's, staff member's and contact's name.
  3. **Addresses**: by shape, in `internal/pseudo`, so notes and assessments get them too (built 2026-12-16). Client street names said without a number ("she lives on Banksia") would need every client's address; not built.
  Still not caught: people Salesforce doesn't know who don't speak, first names of people known only by other names, misspellings.

**One repo, two programs.** Baby Shark is `cmd/babyshark` in this repo and Go module, sharing packages with Octopus rather than copying them, so a fix to pseudonymisation or the Salesforce client reaches both. It is deployed separately:
- its own Fly app (Sydney) and volume, one machine, like Octopus;
- its own External Client App, integration user and permission set;
- the Dialpad API key only in Baby Shark's Fly secrets (it gives access to every recorded call).

Why not inside Octopus: Baby Shark writes directly to records, and Octopus's integration user can't write anything but `Suggestion__c`. That limit is enforced by Salesforce, not our code, and must stay. Keeping them apart also means Dialpad outages or rate limits can't hold up notes and assessments.

**Shared packages** (nothing specific to either service goes in them): `internal/salesforce`, `internal/llm` (model client, OpenRouter; `llmtest` fake), `internal/pseudo`, `internal/text` (rich text → plain text, verbatim checks), `internal/checkpoint` (`File[T]`: any JSON state), `internal/safeerr` (errors described for logs without record content; whether a retry may work). Octopus only: `config`, `source`, `sfstore`, `pipeline`, `registry`, `suggest`, `model`. Baby Shark's own packages go under `internal/babyshark/`; its settings are in `cmd/babyshark/config.go` (same Salesforce variable names as Octopus, its own values). The Dockerfile builds either program (`CMD` build arg); Baby Shark deploys with `fly.babyshark.toml`.

**Current stage** (2026-12-15): `cmd/babyshark` polls call logs and gets transcripts from Dialpad. `SUMMARISER` picks the summariser: `dummy` (the default; `internal/babyshark/dummy.go`: says only how long the call was, classifies by keywords, calls anything but Other relevant, takes the first line as its excerpt) or `openrouter` (`internal/babyshark/summariser.go`, prompt `call-2`: pseudonymises the transcript by speaker and by the people Salesforce ties to the call, asks for summary, classification, relevance and excerpts, puts names back, keeps only excerpts copied exactly). Real transcripts may go to `openrouter` only for the limited testing above (decision 2026-12-15), until the privacy officer has said what "anonymised" requires; so far it's tested with the fake model only. `WRITER` picks the writer: `dry-run` (the default; writes nothing, logs ids) or `salesforce` (`internal/babyshark/writer.go`: one update of Baby Shark's seven fields on the call log). Dry run is the default because a written summary marks the call done, and the real summariser would then skip it. Whatever the summariser, the poller checks every excerpt against the transcript before writing. Classifications are a placeholder list (`babyshark.Classifications`). Fields, permission sets and `callSummary` (with the relevance flag) are deployed to the sandbox, and a run with the dummy and the Salesforce writer has written all seven fields to a test call log. Octopus reads relevant calls' excerpts as the `calls` source (see Sources above; prompt `model-16`). Tiers 1 and 3 of the broader name replacement are built (2026-12-16, above); next, perhaps tier 2.

**Rules for Baby Shark:**
- It writes only to fields it owns (summary, classification, model and prompt version), never to fields a person wrote (a Task's Subject or Description), and never creates clinical records. A rerun replaces only its own output.
- **Only the relevance flag decides what Octopus reads** (decision 2026-12-15 above, with its safeguards). The classification labels and sorts but never filters.
- **Evidence comes from what was said, not the summary.** A model's summary isn't the source, so Octopus checks evidence quotes against the verbatim excerpts, which Baby Shark has checked against the transcript.
- Same health-information rules as Octopus: never log transcripts, summaries or payloads; pseudonymise before the model; zero retention on every request; classifications come from a fixed list and are validated before writing.

**Call logs** (`Dialpad__Call_Log__c`, fields in `salesforce/Dialpad__Call_Log__c.csv`): joins Dialpad's call (`Dialpad__CallId__c`), the record it's about (`Dialpad__ParentObjectId__c`, an Account or Contact: check which for Person Account clients) and the Task the call is logged under (`Dialpad__Linked_Task_ID__c`). Relevant logs:
```sql
WHERE SystemModstamp > %s
  AND Dialpad__ParentObjectId__c != null
  AND Dialpad__Linked_Task_ID__c != null
  AND Dialpad__CallDurationInSeconds__c >= 60
  AND Dialpad__ObjectName__c != 'Anonymous'
  AND (NOT Dialpad__Subject__c LIKE '%%Missed%%')
ORDER BY SystemModstamp
```
- Checkpoint on **SystemModstamp**, not `Dialpad__Time_of_Call__c`: the log is created after the call ends and the Account or Task link may be filled in later, so a checkpoint on the call's start time would miss logs that arrive or get linked late. Each cycle re-reads the last 15 minutes; results are keyed on the call ID, so reading a log twice does no harm.
- Waiting for the transcript is separate from the checkpoint: a log can qualify before Dialpad has finished the transcript. Baby Shark keeps a small per-call state (pending, done, unavailable) with retries; a call waiting for its transcript doesn't hold the checkpoint back and isn't dropped when it falls out of the query window. "Done" should also be readable from Salesforce (Baby Shark's output is filled in), so a lost volume doesn't mean redoing calls.
- Baby Shark's own writes to the log bump SystemModstamp; the per-call state stops that re-processing a call.

**Where Baby Shark writes** (decided 2026-12-14; deployed to the sandbox 2026-12-15): **only its own fields on `Dialpad__Call_Log__c`, never the Task.** Operators edit Task summaries in a format they're trained on, so Baby Shark must not touch them; and with Tasks Controlled by Parent and Accounts public read/write, editing other people's Tasks would need edit access to every client Account anyway.
- Fields: `Call_Summary__c` (long text), `Call_Classification__c`, `Call_Relevant__c` (checkbox; Octopus reads only ticked ones), `Call_Excerpts__c` (long text, 131,072: verbatim passages with their speakers, a blank line between passages; empty when not relevant), `Call_Summary_Model__c`, `Call_Summary_Prompt_Version__c`, `Call_Summarised_At__c` (set = done; readable from Salesforce if the state file is lost). Octopus's integration user reads the relevance flag, excerpts and Summarised At (not the summary) through `Octopus_Sources`.
- `Call_Classification` is a global value set; keep it in step with `babyshark.Classifications` (placeholder values for now).
- Permission sets: `Baby_Shark` (integration user: read and edit `Dialpad__Call_Log__c`, read the Dialpad fields it queries, edit only its own fields; read Account and Contact for names only (the client, and the GP and contact lookups on the client's Account and `Relationship_to_Client__c` on its related contacts, to replace them before the model); Baby Shark can't read `IsActive` or `IsDirect` on related contacts, so it doesn't filter on them, nor `Contact.AccountId`, so it finds a Contact parent's Person Account by `PersonContactId`; nothing on Task. The user needs the **Salesforce API Integration** permission set licence assigned, or Salesforce refuses Account read for an integration user; `Baby_Shark` itself has no licence, and a permission set's licence can't be changed once created) and `Call_Summary_Read` (staff: read-only on those fields, since a rerun would overwrite an edit).
- The "Dialpad Ai" section on Task pages is Dialpad's managed component `Dialpad:DialpadAi` on `Task_Record_Page`. It shows Dialpad's own `Dialpad__AI_*` fields from the call log, has no settings or field sets, and can't show ours. Baby Shark's summary is shown on Task pages by our own read-only LWC `callSummary` (controller `CallSummaryController`, with sharing and user mode), placed above Dialpad Ai in Lightning App Builder. It finds the call logs whose `Dialpad__Linked_Task_ID__c` is the Task's Id (15 or 18 characters, compared exactly, since SOQL ignores case) and shows only summarised ones, newest first; a Task with none (many call Tasks have no call log) shows nothing. `Call_Summary_Read` is all staff need to see it.
- The Dialpad package licence is site-wide (Free, unlimited) in the sandbox, so the integration user needs none assigned. Check production's the same way.
- The call query skips logs whose `Call_Summarised_At__c` is set, so a lost state file doesn't mean redoing calls. To summarise a call again (a new prompt version, say), clear that field.
- Transcripts: `GET https://dialpad.com/api/v2/transcripts/{call_id}` with the API key as a bearer token (1200 a minute). Only `type: "transcript"` lines are used (moments are Dialpad AI's highlights, not what was said), as "Speaker: words". Dialpad doesn't document a readiness flag or what the endpoint returns before a transcript is ready: a 404 or no spoken lines is taken as "not yet", asked again every `RETRY_DELAY` (5 min) until `TRANSCRIPT_WAIT` (24 h), then the call is Unavailable (logged). **Check this against real calls.**
- Dialpad already writes its own AI fields to the log (`Dialpad__Ai_Summary_RichText__c`, `Dialpad__Ai_Action_Items_RichText__c`, `Dialpad__AI_Call_Purpose__c`, `Dialpad__AI_Outcome__c`). Their quality is poor and they can't be customised, which is why Baby Shark exists: it makes its own summary and classification from the transcript and doesn't use Dialpad's.

## Open questions
- [ ] Before real notes go to a model: test samples of pseudonymised notes and client context with the privacy officer. If names leak in ways that matter, pseudonymise related contacts (AccountContactRelation, which has `Relationship_to_Client__c`) and consider a "relationship word + name" heuristic ("her daughter Jane").
- [ ] Model provider/region and retention terms (e.g. Claude via AWS Bedrock in Sydney); needs privacy officer sign-off. Until then, OpenRouter is used as an interim measure (see Health information above).
- [ ] Record the privacy officer's agreement (or not) to the interim OpenRouter arrangement. OpenRouter isn't hosted in Australia, and pseudonymisation is partial: names of family, neighbours and GPs reach the model as written.
- [ ] Baby Shark: what "anonymised" means in the privacy officer's agreement (2026-12-15). Speaker and client names, phone numbers and IDs can be replaced; names of people who don't speak, and misspelt names, get through unless a name-detection step runs before the transcript leaves Baby Shark. Ask whether partial pseudonymisation (as for notes) is enough, or every name must go. Also check Dialpad's recording and transcription consent wording.
- [x] Baby Shark: where the transcript lives for Octopus's evidence check. Nowhere: Octopus reads verbatim excerpts instead (decision 2026-12-15).
- [ ] Precision/recall bar for moving an action type from Shadow to Live, and who approves it. Precision comes from verdicts on sampled suggestions; recall needs sampling source records (including ones with no suggestions) and noting what was missed, which reports on Suggestion__c can't show and may need its own review layout.

## Lessons from the Salesforce build
- Clients are Person Accounts: create test clients with the person-account RecordType + FirstName/LastName; Name can't be set.
- `Source_Object__c` is required on Suggestion__c.
- Apex `Assert.*` throws if the message argument is null; `String.valueOf(null String)` returns null, so use an explicit null-to-empty helper.
- Static methods aren't allowed on Apex inner classes.
- The Developer Console can't create LWCs; use the `sf` CLI.
- `Risk_Status__c` has values 'Current' and 'Previous', is required, and has no default (the registry default supplies 'Current').

## Target objects
- **Risk__c**: `Client_Name__c` → Account. No title field (Name is an auto number); describe a risk by `Category__c` (multi-select) + `Risk_Status__c`. Assessor: `Assessed_By__c` → Staff__c. Target of `CREATE_RISK` and `UPDATE_RISK`. `UPDATE_RISK` can't change `Risk_Status__c`, `Sensitive_Risk__c`, `Date_Added__c` or `Assessed_By__c`: an update never closes a risk, changes who can see it, or rewrites who assessed it.
- **Goals__c** (label Goal; our goal object; ignore Maica's `maica_cc__Participant_Goal__c`): `Client_Name__c` → Account, goal text `Goal__c`, `Status__c` (Achieved / Working Towards / Refocused), `Progress__c`, `Related_To__c`, `Plan_to_Achieve__c`, `Identified_Barriers_or_Concerns__c`, `Target_Date__c`, `Review_Date__c`, `Reablement_Goal__c`, `Date_Added__c`, `Added_By__c` → Staff__c. Target of `CREATE_GOAL` (Status defaults to Working Towards; Octopus fills `dateAdded` and `addedBy`) and `UPDATE_GOAL` (can set status, including Achieved, for a practitioner to approve).
- **Clinicial_Indicator__c** (label Clinical Event; the API name really is misspelt): `Client_Name__c` → Account, `Category__c` (includes 'Fall'), `Date_Reported__c`, `Reported_By_Internal__c` → Staff__c, `Detail__c`. Target of `CLINICAL_EVENT`.
- **Incidents_Complaints__c** (Incidents & Complaints): `Client_Name__c` → Account, `Event_Type__c` (Incident / Complaint, required), `Incident_Type__c`, `Summary_of_Event__c` (75 chars), narrative long-text fields, `Reporting_Staff_Name__c` → Staff__c, and a management section (status, report recipients and dates, review date) left to staff. Record types Incident and Master; Incident is the default. Target of `CREATE_INCIDENT` (Shadow; decisions 2026-12-02, project lead):
  - An incident is an event of concern that may need follow-up, investigation or resolution, clinical or not, including what a client reports happened away from a visit.
  - `Event_Type__c` defaults to Incident and "Complaint" is left out of the incident types: complaints have their own type, `CREATE_COMPLAINT` (below).
  - Every fall is an incident; several falls in one record are one incident. A falls risk is updated only when falling seems to be getting more likely or more harmful.
  - Often a stub: notes rarely hold a whole report, so only summary, description and type are required, and staff complete it. Dismissing needs a note.
  - Sources: notes, reassessments and phone calls (calls added 2026-12-15, project lead), and later case conferences. Staff often lodge incidents days after the visit, so the client context won't catch every repeat.
  - Octopus fills `reportingStaff` (the author's Staff__c); the model gives the event date, worked out from the record's date.
- `CREATE_COMPLAINT` (Shadow, 2026-12-02) targets the same object: Event Type and Incident Type both default to Complaint, status to Event Reported. A complaint is someone (client, family, friend, carer) unhappy with the organisation's services, staff, communication or decisions; often a stub like incidents. `relationship` (`Relationship_with_VC__c`) is who made the complaint, and `dateOfEvent` the date it was made, not the date of what it's about. Same sources; dismissing needs a note. A record can need both a complaint and an incident.
- **Account** (the client, a Person Account): target of `UPDATE_PROFILE` (Shadow, 2026-12-04), the client profile staff read before working with a client: `Key_Medical_Info__c`, `Medications__c`, `Allergies__c` (255 chars), `Functional_Details__c`, `Mobility_Details__c`, `Falls_History_and_Details__c`, `Clinical_Indicators__c`, `Cognition_and_Emotional_Wellbeing__c`, `Support_Considerations__c` (key `workerNotes`: support workers read it) and `Special_Considerations__c` (key `internalNotes`: staff only). All plain long text; no other Account field can be changed. All sources, first assessments included: the SAH flow `HCP_Assessment_Account_Info` copies the profile into a new SAH assessment, practitioners revise it there, and Octopus proposes the revisions back to the Account. The prompt asks for existing text to be kept word for word, since a reviewer comparing long text could miss a rewording. The integration user reads the fields through `Octopus_Sources`.
- **Staff__c**: `User__c` → User links a staff record to a Salesforce login.
- `Suggestion__c` metadata is in source under `objects/`; Shadow status and a unique Idempotency_Key__c were added there (check the sandbox has them deployed).
