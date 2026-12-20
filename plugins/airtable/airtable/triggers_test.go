package airtable

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

var testNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// watchFor makes a watch over the fake, checking every event it emits as Serve would.
func watchFor(t *testing.T, f *fake, config pluginsdk.RawConfig, params map[string]any) (*schemaWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	spec := TriggerSpecs()[0]
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	cfg, err := loadConfig(config)
	require.NoError(t, err)
	w, err := newSchemaWatch(cfg, pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return testNow })
	require.NoError(t, err)
	w.c, err = f.source().newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)
	return w, &events
}

func TestTableSchemaChanged(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, pluginsdk.RawConfig{"token": testToken}, map[string]any{"bases": []any{baseOps}})
	ctx := context.Background()

	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "the first poll only sets the baseline")
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "nothing changed")

	// A field renamed, a field added and one removed.
	proj := f.table(baseOps, tblProj)
	fields := proj["fields"].([]any)
	fields[0].(map[string]any)["name"] = "Project"
	fields = append(fields[:4], fields[5:]...)
	fields = append(fields, fld(id("fld", "PNew"), "Budget", "currency", "", map[string]any{"precision": 2, "symbol": "£"}))
	proj["fields"] = fields
	require.NoError(t, w.pollOnce(ctx))
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1, "one change fires once")
	ev := (*events)[0]
	assert.Equal(t, triggerSchemaChanged, ev.Trigger)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindBase, Name: baseOps}, ev.Target)
	assert.Equal(t, "Operations", ev.Detail)
	assert.Equal(t, testNow, ev.ObservedAt)
	assert.Equal(t, map[string]any{
		"base_id": baseOps, "tables_added": int64(0), "tables_removed": int64(0), "tables_changed": int64(0),
		"fields_added": int64(1), "fields_removed": int64(1), "fields_changed": int64(1),
	}, ev.Facts)

	// A table removed counts the table and its fields.
	f.tables[baseOps] = f.tables[baseOps][:3]
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 2)
	assert.Equal(t, int64(1), (*events)[1].Facts["tables_removed"])
	assert.Equal(t, int64(2), (*events)[1].Facts["fields_removed"])
	assert.NotEqual(t, (*events)[0].Fingerprint, (*events)[1].Fingerprint)
	assert.Zero(t, f.recordReads(), "a watch never reads records")
}

func TestWatchRefusesBasesOutsideTheConfig(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"token": testToken, "bases": []any{baseCRM}})
	require.NoError(t, err)
	_, err = newSchemaWatch(cfg, map[string]any{"bases": []string{baseOps}}, nil, time.Now)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	_, err = newSchemaWatch(cfg, map[string]any{}, nil, time.Now)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}

func TestWatchFailsOnFirstPoll(t *testing.T) {
	f := newFake(t)
	f.fail["/v0/meta/bases/"+baseOps+"/tables"] = 403
	err := f.source().Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, triggerSchemaChanged, map[string]any{"bases": []string{baseOps}}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Error(t, err)
	err = f.source().Watch(context.Background(), pluginsdk.RawConfig{"token": testToken}, "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}
