package sfstore

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"octopus/internal/salesforce"
	"octopus/internal/source"
)

// Call logs (Dialpad__Call_Log__c) are read once Baby Shark has summarised
// them and judged them relevant to care (decision 2026-12-15 in CLAUDE.md).
// The text is Baby Shark's verbatim excerpts, not the transcript, which
// isn't stored: Octopus's evidence is checked against the excerpts. The
// version is Call_Summarised_At__c, so a call is read again only when Baby
// Shark summarises it again.

type callRow struct {
	ID               string  `json:"Id"`
	Name             string  `json:"Name"`
	Excerpts         *string `json:"Call_Excerpts__c"`
	SummarisedAt     string  `json:"Call_Summarised_At__c"`
	LastModifiedDate string  `json:"LastModifiedDate"`
	CreatedDate      string  `json:"CreatedDate"`
	ParentID         *string `json:"Dialpad__ParentObjectId__c"`
	TimeOfCall       *string `json:"Dialpad__Time_of_Call__c"`
	OwnerID          string  `json:"OwnerId"`
	Owner            *struct {
		FirstName *string `json:"FirstName"`
		LastName  *string `json:"LastName"`
	} `json:"Owner"`
}

const callFields = "Id, Name, Call_Excerpts__c, Call_Summarised_At__c, LastModifiedDate, CreatedDate, " +
	"Dialpad__ParentObjectId__c, Dialpad__Time_of_Call__c, OwnerId, Owner.FirstName, Owner.LastName"

// callRelevant selects the calls Octopus reads. Call_Excerpts__c (long
// text) can't be filtered on in SOQL; a call without excerpts is skipped as
// empty.
const callRelevant = "Call_Relevant__c = true AND Call_Summarised_At__c != null"

func (s *Store) callsAfter(ctx context.Context, after source.Cursor, until time.Time, limit int) ([]source.Record, error) {
	ts := after.Version.UTC().Format(soqlDateTime)
	from := "Call_Summarised_At__c >= " + ts
	if after.ID != "" {
		from = fmt.Sprintf("(Call_Summarised_At__c > %s OR (Call_Summarised_At__c = %s AND Id > %s))", ts, ts, salesforce.Quote(after.ID))
	}
	return s.queryCalls(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s AND %s AND Call_Summarised_At__c <= %s "+
		"ORDER BY Call_Summarised_At__c, Id LIMIT %d", callFields, source.CallLogs.Object, callRelevant, from,
		until.UTC().Format(soqlDateTime), limit))
}

// clientCalls is for the preview command: a client's relevant calls, newest
// first. Dialpad may link a call to the Person Account or to its person
// contact, by either form of Id.
func (s *Store) clientCalls(ctx context.Context, clientID, callID string, limit int) ([]source.Record, error) {
	accts, err := salesforce.Query[struct {
		ID              string  `json:"Id"`
		PersonContactID *string `json:"PersonContactId"`
	}](ctx, s.Client, "SELECT Id, PersonContactId FROM Account WHERE Id = "+salesforce.Quote(clientID))
	if err != nil || len(accts) == 0 {
		return nil, err
	}
	var ids []string
	for _, id := range []string{accts[0].ID, deref(accts[0].PersonContactID)} {
		if id != "" {
			ids = append(ids, salesforce.Quote(id), salesforce.Quote(id[:15]))
		}
	}
	where := callRelevant + " AND Dialpad__ParentObjectId__c IN (" + strings.Join(ids, ", ") + ")"
	if callID != "" {
		where += " AND Id = " + salesforce.Quote(callID)
	}
	return s.queryCalls(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY Call_Summarised_At__c DESC, Id DESC LIMIT %d",
		callFields, source.CallLogs.Object, where, limit))
}

func (s *Store) queryCalls(ctx context.Context, soql string) ([]source.Record, error) {
	rows, err := salesforce.Query[callRow](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	clients, err := s.callClients(ctx, rows)
	if err != nil {
		return nil, err
	}
	out := make([]source.Record, 0, len(rows))
	for _, r := range rows {
		c, err := s.toCall(r, clients)
		if err != nil {
			return nil, fmt.Errorf("call log %s: %w", r.ID, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// callClient is the Person Account a call is about.
type callClient struct {
	ID, FirstName, LastName string
}

// callClients finds the client for each call's parent record, keyed by the
// first 15 characters of the parent's Id (Dialpad may store either form).
// A parent that's a Contact counts through its Account. Only Person
// Accounts are clients: a call about anything else has none, and the
// pipeline skips it.
func (s *Store) callClients(ctx context.Context, rows []callRow) (map[string]callClient, error) {
	var accountIDs, contactIDs []string
	for _, r := range rows {
		id := deref(r.ParentID)
		if !validID(id) {
			continue
		}
		switch {
		case strings.HasPrefix(id, "001"):
			accountIDs = append(accountIDs, salesforce.Quote(id))
		case strings.HasPrefix(id, "003"):
			contactIDs = append(contactIDs, salesforce.Quote(id))
		}
	}
	contactAccount := map[string]string{} // contact Id (15) -> Account Id
	if len(contactIDs) > 0 {
		cs, err := salesforce.Query[struct {
			ID        string  `json:"Id"`
			AccountID *string `json:"AccountId"`
		}](ctx, s.Client, "SELECT Id, AccountId FROM Contact WHERE Id IN ("+strings.Join(contactIDs, ", ")+")")
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if a := deref(c.AccountID); a != "" {
				contactAccount[c.ID[:15]] = a
				accountIDs = append(accountIDs, salesforce.Quote(a))
			}
		}
	}
	accounts := map[string]callClient{} // Account Id (15) -> client
	if len(accountIDs) > 0 {
		as, err := salesforce.Query[struct {
			ID              string  `json:"Id"`
			FirstName       *string `json:"FirstName"`
			LastName        *string `json:"LastName"`
			IsPersonAccount bool    `json:"IsPersonAccount"`
		}](ctx, s.Client, "SELECT Id, FirstName, LastName, IsPersonAccount FROM Account WHERE Id IN ("+strings.Join(accountIDs, ", ")+")")
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			if a.IsPersonAccount {
				accounts[a.ID[:15]] = callClient{ID: a.ID, FirstName: deref(a.FirstName), LastName: deref(a.LastName)}
			}
		}
	}
	out := map[string]callClient{}
	for _, r := range rows {
		id := deref(r.ParentID)
		if !validID(id) {
			continue
		}
		key := id[:15]
		if a, ok := contactAccount[key]; ok {
			key = a[:15]
		}
		if c, ok := accounts[key]; ok {
			out[id[:15]] = c
		}
	}
	return out, nil
}

func (s *Store) toCall(r callRow, clients map[string]callClient) (source.Record, error) {
	version, err := time.Parse(sfDateTime, r.SummarisedAt)
	if err != nil {
		return source.Record{}, fmt.Errorf("bad Call_Summarised_At__c")
	}
	lm, err := time.Parse(sfDateTime, r.LastModifiedDate)
	if err != nil {
		return source.Record{}, fmt.Errorf("bad LastModifiedDate")
	}
	c := source.Record{Spec: source.CallLogs, ID: r.ID, Name: r.Name, Version: version, LastModified: lm}
	if strings.HasPrefix(r.OwnerID, "005") { // a user, not a queue
		c.AuthorID = r.OwnerID
		if r.Owner != nil {
			c.AuthorFirstName, c.AuthorLastName = deref(r.Owner.FirstName), deref(r.Owner.LastName)
		}
	}
	if p := deref(r.ParentID); validID(p) {
		if cl, ok := clients[p[:15]]; ok {
			c.ClientID, c.ClientFirstName, c.ClientLastName = cl.ID, cl.FirstName, cl.LastName
		}
	}
	c.Text = strings.TrimSpace(deref(r.Excerpts))
	c.Others = CallSpeakers(c.Text)
	when := deref(r.TimeOfCall)
	if when == "" {
		when = r.CreatedDate
	}
	if t, err := time.Parse(sfDateTime, when); err == nil {
		c.Date = t.In(s.TZ).Format(time.DateOnly)
	}
	return c, nil
}

// CallSpeakers returns the speakers named in a call's excerpts, where each
// line is "Speaker: words" as Baby Shark writes them, in order of first
// speaking. They're pseudonymised like an assessment's contacts, so people
// on the call who aren't the client or the call's owner (family, a GP) get
// [CONTACT_n]. A label with digits (an unknown caller's number) is left to
// the identifier rules; a line with no label gives nothing, or at worst a
// word or two taken for a name, which only replaces more.
func CallSpeakers(excerpts string) []string {
	var out []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(excerpts, "\n") {
		label, _, ok := strings.Cut(line, ": ")
		label = strings.Join(strings.Fields(label), " ")
		if !ok || label == "" || len([]rune(label)) > 60 || len(strings.Fields(label)) > 5 ||
			strings.ContainsFunc(label, unicode.IsDigit) || seen[strings.ToLower(label)] {
			continue
		}
		seen[strings.ToLower(label)] = true
		out = append(out, label)
	}
	return out
}

// validID reports whether s looks like a Salesforce Id, so nothing else
// reaches a query.
func validID(s string) bool {
	if len(s) != 15 && len(s) != 18 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}
