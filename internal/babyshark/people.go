package babyshark

import (
	"context"
	"strings"

	"octopus/internal/salesforce"
)

// SalesforcePeople finds the people Salesforce ties to a call: the client
// (the call log's parent: a Person Account, or a Contact, counted through
// its Person Account), the call log's owner, and the GP and contacts on the
// client's Account. Baby Shark's permission set gives read on these fields
// for this only.
type SalesforcePeople struct {
	Client *salesforce.Client
}

var _ People = (*SalesforcePeople)(nil)

type personRef struct {
	FirstName *string `json:"FirstName"`
	LastName  *string `json:"LastName"`
}

func (r *personRef) name() Name {
	if r == nil {
		return Name{}
	}
	return Name{First: deref(r.FirstName), Last: deref(r.LastName)}
}

// accountContacts are the client's Account's lookups to people, with what
// each says about them. The free-text descriptions beside some of them
// (Contact_Description__c) aren't used: they can hold names, and a note
// reaches the model as written.
var accountContacts = []struct{ rel, note string }{
	{"GP__r", "the client's GP"},
	{"Primary_Contact__r", "the client's primary contact"},
	{"Alt_Contact__r", "the client's alternative contact"},
	{"Preferred_Contact__r", "the client's preferred contact"},
	{"Referral_Contact__r", "the person who referred the client"},
}

func (s *SalesforcePeople) CallPeople(ctx context.Context, call Call) (CallPeople, error) {
	var p CallPeople
	if strings.HasPrefix(call.OwnerID, "005") && validID(call.OwnerID) {
		users, err := salesforce.Query[personRef](ctx, s.Client,
			"SELECT FirstName, LastName FROM User WHERE Id = "+salesforce.Quote(call.OwnerID))
		if err != nil {
			return p, err
		}
		if len(users) > 0 {
			p.Owner = users[0].name()
		}
	}

	// The client's Account: the parent itself, or for a Contact, the Person
	// Account whose person contact it is. Found by PersonContactId, since
	// Baby Shark can't read Contact.AccountId.
	id := call.ParentID
	var where string
	switch {
	case !validID(id):
		return p, nil
	case strings.HasPrefix(id, "001"):
		where = "Id = " + salesforce.Quote(id)
	case strings.HasPrefix(id, "003"):
		where = "PersonContactId = " + salesforce.Quote(id)
	default:
		return p, nil
	}
	fields := []string{"Id", "Name", "FirstName", "LastName", "IsPersonAccount"}
	for _, c := range accountContacts {
		fields = append(fields, c.rel+".FirstName", c.rel+".LastName")
	}
	rows, err := salesforce.Query[map[string]any](ctx, s.Client,
		"SELECT "+strings.Join(fields, ", ")+" FROM Account WHERE "+where)
	if err != nil {
		return p, err
	}
	if len(rows) == 0 {
		if strings.HasPrefix(id, "003") { // a Contact that isn't a client: its own name only
			cs, err := salesforce.Query[personRef](ctx, s.Client, "SELECT FirstName, LastName FROM Contact WHERE Id = "+salesforce.Quote(id))
			if err != nil || len(cs) == 0 {
				return p, err
			}
			p.Client = cs[0].name()
		}
		return p, nil
	}
	acct := rows[0]
	accountID := str(acct["Id"])
	if person, _ := acct["IsPersonAccount"].(bool); !person {
		p.Client = Name{Full: str(acct["Name"])} // a business Account has a Name only
		return p, nil
	}
	p.Client = Name{First: str(acct["FirstName"]), Last: str(acct["LastName"])}
	for _, c := range accountContacts {
		if rel, ok := acct[c.rel].(map[string]any); ok {
			n := Name{First: str(rel["FirstName"]), Last: str(rel["LastName"])}
			if !n.IsZero() {
				p.Related = append(p.Related, Related{Name: n, Note: c.note})
			}
		}
	}

	// Relatives and others linked to the client's Account, with their
	// relationship from the picklist. Inactive ones too (a former carer's
	// name is still worth replacing), and the direct one, the client's own
	// contact, which callPeople lists once. Baby Shark can't read IsActive
	// or IsDirect anyway.
	acrs, err := salesforce.Query[struct {
		Contact      *personRef `json:"Contact"`
		Relationship *string    `json:"Relationship_to_Client__c"`
	}](ctx, s.Client, "SELECT Contact.FirstName, Contact.LastName, Relationship_to_Client__c FROM AccountContactRelation "+
		"WHERE AccountId = "+salesforce.Quote(accountID)+" ORDER BY CreatedDate LIMIT 100")
	if err != nil {
		return p, err
	}
	for _, a := range acrs {
		n := a.Contact.name()
		if n.IsZero() {
			continue
		}
		note := ""
		var rels []string
		for _, r := range strings.Split(deref(a.Relationship), ";") {
			if r = strings.TrimSpace(r); r != "" && r != "Self" {
				rels = append(rels, relationshipWord(r))
			}
		}
		if len(rels) > 0 {
			note = "the client's " + strings.Join(rels, " and ")
		}
		p.Related = append(p.Related, Related{Name: n, Note: note})
	}
	return p, nil
}

// relationshipWord is a Relationship_to_Client__c value as it reads in a
// sentence: "Child-In-Law" is "child-in-law", "GP" stays "GP".
func relationshipWord(v string) string {
	switch v {
	case "GP", "SAH Provider":
		return v
	}
	return strings.ToLower(v)
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// validID reports whether s looks like a Salesforce Id (15 or 18 letters
// and digits), so nothing else reaches a query.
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
