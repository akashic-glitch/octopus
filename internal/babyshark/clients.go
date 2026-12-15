package babyshark

import (
	"context"
	"strings"

	"octopus/internal/salesforce"
)

// SalesforceClients reads the name on a call log's parent record: an
// Account (clients are Person Accounts) or a Contact. Baby Shark's
// permission set gives read on both, for this only.
type SalesforceClients struct {
	Client *salesforce.Client
}

var _ Clients = (*SalesforceClients)(nil)

type nameRow struct {
	Name      string  `json:"Name"`
	FirstName *string `json:"FirstName"`
	LastName  *string `json:"LastName"`
}

func (s *SalesforceClients) ClientName(ctx context.Context, parentID string) (ClientName, error) {
	var soql string
	switch {
	case !validID(parentID):
		return ClientName{}, nil
	case strings.HasPrefix(parentID, "001"):
		soql = "SELECT Name, FirstName, LastName FROM Account WHERE Id = " + salesforce.Quote(parentID)
	case strings.HasPrefix(parentID, "003"):
		soql = "SELECT Name, FirstName, LastName FROM Contact WHERE Id = " + salesforce.Quote(parentID)
	default:
		return ClientName{}, nil
	}
	rows, err := salesforce.Query[nameRow](ctx, s.Client, soql)
	if err != nil || len(rows) == 0 {
		return ClientName{}, err
	}
	r := rows[0]
	n := ClientName{First: deref(r.FirstName), Last: deref(r.LastName)}
	if n.First == "" && n.Last == "" {
		n.Full = r.Name // a business Account has a Name only
	}
	return n, nil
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
