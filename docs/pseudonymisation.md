# Pseudonymisation: what's replaced before a model sees a record

*As of 2026-12-16 (Octopus prompt `model-16`, Baby Shark prompt `call-2`).*

Before any text goes to a model, Octopus and Baby Shark replace names and
identifiers with tokens such as `[CLIENT]` or `[CONTACT_2]`. When the model
answers, the tokens are swapped back for the original words, so staff see
real names. Nothing is matched against a list of names in general: only the
people Salesforce ties to the record are replaced, plus anything shaped like
an identifier or a street address. This is **partial pseudonymisation**, not
anonymisation. The privacy officer accepted it for notes. For call
transcripts, what "anonymised" must mean is still open (CLAUDE.md, Open
questions).

The code is in `internal/pseudo` (shared), with the people for each kind of
record chosen in `internal/sfstore` (Octopus) and
`internal/babyshark/summariser.go` and `people.go` (Baby Shark).

## Tokens

| Token | Stands for |
|---|---|
| `[CLIENT]` | the client |
| `[STAFF_n]` | staff: the author of a note or assessment, the owner of a call, staff speaking on a call |
| `[FAMILY_n]` | someone named with the client's surname who isn't the client ("her daughter Susan Carrow") |
| `[CONTACT_n]` | other people Salesforce knows of: contacts and the GP on an assessment, people on the client's record, other speakers on a call |
| `[ADDRESS_n]` | a street address |
| `[ID_n]` | an email, or a number with 8 or more digits (phone, Medicare, NDIS); dates are left alone |

The same person or address gets the same token everywhere in one record.

## Who is replaced, by kind of record

| Record | People replaced |
|---|---|
| Session note | the client; the author |
| Assessment | the client; the author; the GP named on it (AH), or its primary contact, alternative contact and GP names (SAH) |
| Call transcript (Baby Shark) | the client (the call log's parent record); the call log's owner; the GP, primary, alternative, preferred and referral contacts on the client's Account; the client's related contacts (inactive ones too); every speaker, as Dialpad labels them |
| Call excerpts (Octopus) | the client; the call log's owner; every speaker label in the excerpts |

For a call, the model is also told who some of these people are, without
their names. It reads, for example, "[CONTACT_1]: the client's GP" or
"[CONTACT_2]: the client's child". This comes only from what a lookup field
means and from the `Relationship_to_Client__c` picklist, never from free
text, which can hold names.

## How names are matched

- A person's full name, first name and last name are each replaced wherever
  they appear, not only where Salesforce recorded them: "Is that Edith?"
  becomes "Is that [CLIENT]?".
- A one-word name is replaced only when it's capitalised, so names that are
  also ordinary words ("Will", "Rose") don't replace "will" or "a rose".
- A first name followed by the client's surname is taken to be a relative,
  `[FAMILY_n]`, unless it's the client's own name or a title ("Mrs Carrow").
- A speaker label containing digits (an unknown caller's number) isn't
  treated as a name; the identifier rule covers it.

## How addresses are matched

Addresses are found by their shape, not looked up, so an address Salesforce
doesn't hold is caught too:

- a street number (optionally with a unit), one to three capitalised words,
  and a street type: "12 High Street", "unit 4/7 Banksia cres", "210-214
  Great Western Hwy";
- with no number, one to three capitalised words and a full street type that
  is rarely anything else (Street, Road, Avenue, Crescent, Drive, Parade,
  Terrace, Boulevard, Highway, Circuit, Esplanade, Promenade): "Banksia
  Crescent".

An address must sit on one line. Suburbs and towns aren't replaced: they
rarely identify anyone alone, and matter for visits and travel.

## What gets through

- **People Salesforce doesn't tie to the record.** A neighbour, a
  pharmacist, or a relative who doesn't speak on the call, isn't on the
  client's record and doesn't share the client's surname. In notes, this
  includes every relative and the GP: notes don't use the contacts on the
  client's record.
- **First names of relatives** with a different surname ("Susan said") in
  notes and assessments.
- **Misspelt names.** A transcription that writes "Edit" for "Edith".
- **Nicknames and family words.** "Mum", "Nan", "Bob" for Robert.
- **Street names said on their own,** without a number or a full street
  type ("she lives on Banksia").
- **Other identifying details.** Ages, dates, suburbs, rare conditions,
  named facilities and services. None of these are replaced.

## Protections around it

- Every model request asks for zero data retention (`provider.zdr`,
  `data_collection: "deny"`, `store: false`). OpenRouter has no Australian
  region; it's an interim arrangement until an Australian-hosted model is
  chosen (CLAUDE.md, Health information).
- Neither service logs record text, transcripts, payloads or evidence.
- Transcripts aren't stored: Baby Shark keeps only verbatim excerpts, in
  Salesforce.

## Checking it

`octopus preview` and `babyshark preview` print exactly what a model would be
sent for a record, pseudonymised, without calling a model or writing
anything (README, "Previewing what the model sees"). The output is health
information: handle it like the record itself, and don't keep it in the
repository.

## Planned

The broader replacement chosen on 2026-12-15 has three tiers. Tiers 1 (names
tied to a call) and 3 (addresses by shape) are built. Tier 2, every name
Salesforce knows (full names, and surnames after a title), and client street
names said without a number, are not; both need Baby Shark to read every
client's, staff member's and contact's details (CLAUDE.md, Baby Shark).
