package salesforce

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCaseWatch(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	var events []pluginsdk.TriggerEvent
	w, err := newCaseWatch(map[string]any{"queues": []string{idQueue}, "priorities": []string{"High", "Urgent"}, "poll_seconds": 60}, func(e pluginsdk.TriggerEvent) error {
		events = append(events, e)
		return nil
	}, func() time.Time { return now })
	require.NoError(t, err)
	st, err := f.source().loadConfig(f.config(nil))
	require.NoError(t, err)
	w.c, _ = f.source().newAPIClient(context.Background(), st, "test")

	soql := "SELECT Id, CaseNumber, Subject, Priority, Status, OwnerId, Owner.Name FROM Case WHERE IsClosed = false AND OwnerId IN ('" + idQueue + "') AND Priority IN ('High', 'Urgent') AND SystemModstamp >= 2026-12-20T09:56:00Z ORDER BY SystemModstamp, Id"
	assert.Equal(t, soql, w.query())
	row := func(id, number, prio string) map[string]any {
		return map[string]any{"attributes": map[string]any{"type": "Case"}, "Id": id, "CaseNumber": number, "Subject": "Checkout\nfails", "Priority": prio, "Status": "New", "OwnerId": idQueue, "Owner": map[string]any{"Name": "Tier 1"}}
	}
	f.query(soql, row("500000000000001AAA", "00001001", "High"))
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, events, "the first poll only records what is already open")

	f.query(soql, row("500000000000001AAA", "00001001", "High"), row("500000000000002AAA", "00001002", "Urgent"), row("500000000000003AAA", "00001003", "Low"))
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 1)
	e := events[0]
	assert.Equal(t, triggerCaseOpened, e.Trigger)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindCase, Namespace: idQueue, Name: "00001002"}, e.Target)
	assert.Equal(t, "Checkout fails", e.Detail)
	assert.Equal(t, map[string]any{"condition": "priority", "case_number": "00001002", "case_id": "500000000000002AAA", "priority": "Urgent", "status": "New", "queue_id": idQueue, "queue": "Tier 1"}, e.Facts)

	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, events, 1, "a Case fires once")

	_, err = newCaseWatch(map[string]any{}, nil, time.Now)
	assert.Error(t, err)
	_, err = newCaseWatch(map[string]any{"queues": []string{"005000000000001"}}, nil, time.Now)
	assert.Error(t, err)
}
