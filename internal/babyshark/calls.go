package babyshark

import (
	"context"
	"fmt"
	"time"

	"octopus/internal/salesforce"
)

const sfDateTime = "2006-01-02T15:04:05.000-0700" // how the REST API returns datetimes

// SalesforceCalls reads Dialpad__Call_Log__c.
type SalesforceCalls struct {
	Client *salesforce.Client
}

var _ Calls = (*SalesforceCalls)(nil)

// callQuery selects call logs worth summarising: linked to a record and a
// Task, at least a minute long, not anonymous, not missed, and not already
// summarised (so a lost state file doesn't mean redoing calls; to summarise
// a call again, clear its Call_Summarised_At__c). %s is the SystemModstamp
// to read after.
const callQuery = callFields + `
WHERE SystemModstamp > %s
  AND Dialpad__ParentObjectId__c != null
  AND Dialpad__Linked_Task_ID__c != null
  AND Dialpad__CallDurationInSeconds__c >= 60
  AND Dialpad__ObjectName__c != 'Anonymous'
  AND (NOT Dialpad__Subject__c LIKE '%%Missed%%')
  AND Call_Summarised_At__c = null
ORDER BY SystemModstamp, Id`

const callFields = `SELECT Id, SystemModstamp, Dialpad__CallId__c, Dialpad__ParentObjectId__c, Dialpad__Linked_Task_ID__c,
  OwnerId, Dialpad__Time_of_Call__c, Dialpad__CallDurationInSeconds__c
FROM Dialpad__Call_Log__c`

type callRow struct {
	ID             string   `json:"Id"`
	SystemModstamp string   `json:"SystemModstamp"`
	CallID         *string  `json:"Dialpad__CallId__c"`
	ParentID       *string  `json:"Dialpad__ParentObjectId__c"`
	TaskID         *string  `json:"Dialpad__Linked_Task_ID__c"`
	OwnerID        string   `json:"OwnerId"`
	TimeOfCall     *string  `json:"Dialpad__Time_of_Call__c"`
	Seconds        *float64 `json:"Dialpad__CallDurationInSeconds__c"`
}

// Call reads one call log by Id, whether or not it passes callQuery's
// filters (for the preview command). It reports false if there's none.
func (s *SalesforceCalls) Call(ctx context.Context, logID string) (Call, bool, error) {
	if !validID(logID) {
		return Call{}, false, nil
	}
	soql := callFields + " WHERE Id = " + salesforce.Quote(logID)
	calls, err := s.query(ctx, soql)
	if err != nil || len(calls) == 0 {
		return Call{}, false, err
	}
	return calls[0], true, nil
}

func (s *SalesforceCalls) CallsSince(ctx context.Context, since time.Time) ([]Call, error) {
	return s.query(ctx, fmt.Sprintf(callQuery, since.UTC().Format("2006-01-02T15:04:05Z")))
}

func (s *SalesforceCalls) query(ctx context.Context, soql string) ([]Call, error) {
	rows, err := salesforce.Query[callRow](ctx, s.Client, soql)
	if err != nil {
		return nil, err
	}
	calls := make([]Call, 0, len(rows))
	for _, r := range rows {
		mod, err := time.Parse(sfDateTime, r.SystemModstamp)
		if err != nil {
			return nil, fmt.Errorf("call log %s: bad SystemModstamp", r.ID)
		}
		c := Call{LogID: r.ID, CallID: deref(r.CallID), ParentID: deref(r.ParentID), TaskID: deref(r.TaskID),
			OwnerID: r.OwnerID, Modstamp: mod}
		if r.TimeOfCall != nil {
			c.TimeOfCall, _ = time.Parse(sfDateTime, *r.TimeOfCall)
		}
		if r.Seconds != nil {
			c.Seconds = int(*r.Seconds)
		}
		calls = append(calls, c)
	}
	return calls, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
