package smartsheet

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func watchFor(t *testing.T, f *fake, trigger string, params map[string]any, now *time.Time) (*sheetWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	var events []pluginsdk.TriggerEvent
	w, err := newSheetWatch(trigger, params, func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	}, func() time.Time { return *now })
	require.NoError(t, err)
	cfg, err := loadConfig(base())
	require.NoError(t, err)
	w.c, err = f.source().newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)
	return w, &events
}

func TestSheetChanged(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 1, 6, 9, 0, 0, 0, time.UTC)
	w, events := watchFor(t, f, triggerSheetChanged, map[string]any{"sheets": []string{"3001", "3002"}}, &now)
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "the first poll only learns versions")

	f.versions["3001"] = 45
	now = now.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, map[string]any{"sheet_id": "3001", "from_version": "41", "to_version": "45"}, ev.Facts)
	assert.Equal(t, kindSheet, ev.Target.Kind)
	assert.Empty(t, ev.Detail)
	for _, p := range f.requestPaths() {
		assert.Regexp(t, `^GET /sheets/[0-9]+/version$`, p, "sheet_changed reads versions only")
	}
}

func TestRowAdded(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 1, 6, 9, 58, 0, 0, time.UTC)
	w, events := watchFor(t, f, triggerRowAdded, map[string]any{"sheets": []string{"3001"}}, &now)
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))

	// No version change, no row read.
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events)

	f.rows["3001"] = append(f.rows["3001"], map[string]any{"id": 7003, "rowNumber": 3, "createdAt": "2026-01-06T10:00:00Z", "cells": []any{map[string]any{"columnId": 6001, "value": "TRAP-CELL"}}})
	f.versions["3001"]++
	now = time.Date(2026, 1, 6, 10, 1, 0, 0, time.UTC)
	require.NoError(t, w.pollOnce(ctx))
	// A later change re-reads the same window; the row fires once.
	f.versions["3001"]++
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1, "older rows and repeats do not fire")
	ev := (*events)[0]
	assert.Equal(t, map[string]any{"sheet_id": "3001", "row_id": "7003", "row_number": 3}, ev.Facts)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindRow, Namespace: "3001", Name: "7003"}, ev.Target)
	assert.Empty(t, ev.Detail, "no cell text travels in an event")
	assert.Equal(t, "nonexistentCells", f.requests[len(f.requests)-1].Query["exclude"])
}

func TestWatchRefusesBadParams(t *testing.T) {
	_, err := newSheetWatch(triggerRowAdded, map[string]any{}, nil, time.Now)
	assert.Equal(t, "InvalidArgument", codeOf(err))
	_, err = newSheetWatch(triggerRowAdded, map[string]any{"sheets": []string{"abc"}}, nil, time.Now)
	assert.Equal(t, "InvalidArgument", codeOf(err))
	err = (&Source{}).Watch(context.Background(), base(), "nope", nil, nil)
	assert.Equal(t, "InvalidArgument", codeOf(err))
}

func TestWatchFailsOnUnknownSheet(t *testing.T) {
	f := newFake(t)
	now := time.Now()
	w, _ := watchFor(t, f, triggerSheetChanged, map[string]any{"sheets": []string{"3999"}}, &now)
	assert.Equal(t, "NotFound", codeOf(w.pollOnce(context.Background())))
}
