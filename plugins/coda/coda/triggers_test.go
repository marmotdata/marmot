package coda

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRowAdded(t *testing.T) {
	f := newFake(t)
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	clock := start
	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	var events []pluginsdk.TriggerEvent
	w, err := newRowWatch(config, map[string]any{"tables": []string{"docA1/grid-Projects"}}, func(e pluginsdk.TriggerEvent) error {
		events = append(events, e)
		return nil
	}, func() time.Time { return clock })
	require.NoError(t, err)
	w.c = newClient(context.Background(), f.srv.URL+"/apis/v1", testToken, "test")
	ctx := context.Background()

	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, events, "rows that existed before the watch never fire")
	assert.Equal(t, "updatedAt", f.requests[len(f.requests)-1].Query["sortBy"])

	f.rows["docA1/grid-Projects"] = append(f.rows["docA1/grid-Projects"], map[string]any{
		"id": "i-New", "name": "Launch E2E-TRAP-NAME", "createdAt": "2026-03-01T00:01:00Z", "updatedAt": "2026-03-01T00:01:00Z",
		"values": map[string]any{"c-PContact": "row-trap@private.example"},
	})
	clock = start.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	last := f.requests[len(f.requests)-1]
	assert.NotEmpty(t, last.Query["syncToken"], "later polls ask only for changed rows")
	require.Len(t, events, 1)
	e := events[0]
	assert.Equal(t, triggerRowAdded, e.Trigger)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindRow, Namespace: "docA1/grid-Projects", Name: "i-New"}, e.Target)
	assert.Equal(t, map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "row_id": "i-New"}, e.Facts)
	assert.Equal(t, "Launch E2E-TRAP-NAME", e.Detail, "the row name is only untrusted detail")
	assert.NotContains(t, e.Facts, "row-trap@private.example")

	// The row is changed and seen again: it does not fire twice.
	f.syncTokens["again"] = "docA1/grid-Projects"
	f.syncFrom["again"] = 0
	w.tables[0].syncToken = "again"
	clock = start.Add(4 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	assert.Len(t, events, 1)

	// An expired sync token reads the table whole again.
	w.tables[0].syncToken = "expired"
	require.NoError(t, w.pollOnce(ctx))
	assert.Len(t, events, 1)
	assert.NotEmpty(t, w.tables[0].syncToken)
}

func TestRowAddedParams(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"token": testToken, "docs": []string{"docA1"}})
	require.NoError(t, err)
	now := time.Now
	noop := func(pluginsdk.TriggerEvent) error { return nil }
	_, err = newRowWatch(config, map[string]any{}, noop, now)
	assert.Equal(t, "InvalidArgument", codeOf(err))
	_, err = newRowWatch(config, map[string]any{"tables": []string{"grid-Projects"}}, noop, now)
	assert.Equal(t, "InvalidArgument", codeOf(err))
	_, err = newRowWatch(config, map[string]any{"tables": []any{"docB2/grid-Deals"}}, noop, now)
	assert.Equal(t, "PermissionDenied", codeOf(err))
	w, err := newRowWatch(config, map[string]any{"tables": []any{"docA1/grid-Projects"}, "poll_seconds": 60}, noop, now)
	require.NoError(t, err)
	assert.Equal(t, time.Minute, w.poll)

	err = (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, "nope", nil, noop)
	assert.Equal(t, "InvalidArgument", codeOf(err))
}
