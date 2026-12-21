package vanta

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func failingRoute(tests ...obj) route {
	return route{Method: http.MethodGet, Path: "/tests", Query: map[string]string{"pageSize": "100", "statusFilter": "NEEDS_ATTENTION"}, Body: pageOf(tests, "")}
}

func TestTestFailedWatch(t *testing.T) {
	f := newFake(t)
	f.override(failingRoute(testBody("access-reviewed", "Access reviewed quarterly", "NEEDS_ATTENTION", obj{"owner": ownerOf("Grace Hopper")})))

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	w := newFailedWatch(nil, nil, func() time.Time { return now })
	assert.Equal(t, 300*time.Second, w.poll)
	var events []pluginsdk.TriggerEvent
	w.emit = func(e pluginsdk.TriggerEvent) error { events = append(events, e); return nil }
	s := f.source()
	cfg, err := s.loadConfig(f.config(nil))
	require.NoError(t, err)
	w.c = s.newAPIClient(context.Background(), cfg, "test")

	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, events, "a test already failing when the watch starts does not fire")

	f.override(failingRoute(
		testBody("access-reviewed", "Access reviewed quarterly", "NEEDS_ATTENTION", nil),
		testBody("aws-encryption", "AWS storage encrypted", "NEEDS_ATTENTION", obj{"latestFlipDate": "2026-12-21T09:58:00.000Z", "owner": ownerOf("Ada Lovelace")}),
	))
	require.NoError(t, w.pollOnce(context.Background()))
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 1, "only the newly failing test fires, and only once")
	e := events[0]
	assert.Equal(t, "AWS storage encrypted", e.Detail)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindTest, Name: "aws-encryption"}, e.Target)
	assert.Equal(t, map[string]any{"condition": "failed", "test_id": "aws-encryption", "status": "NEEDS_ATTENTION", "category": "Account security", "latest_flip_date": "2026-12-21T09:58:00.000Z"}, e.Facts)
	assert.Equal(t, pluginsdk.TriggerFingerprint(triggerTestFailed, "failed", "aws-encryption", "2026-12-21T09:58:00.000Z"), e.Fingerprint)
	assert.Equal(t, now, e.ObservedAt)

	// It recovers, then fails again: a new failure fires again.
	f.override(failingRoute(testBody("access-reviewed", "Access reviewed quarterly", "NEEDS_ATTENTION", nil)))
	require.NoError(t, w.pollOnce(context.Background()))
	f.override(failingRoute(
		testBody("access-reviewed", "Access reviewed quarterly", "NEEDS_ATTENTION", nil),
		testBody("aws-encryption", "AWS storage encrypted", "NEEDS_ATTENTION", obj{"latestFlipDate": "2026-12-21T11:00:00.000Z"}),
	))
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, events, 2)
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
	for _, ev := range events {
		for _, v := range ev.Facts {
			assert.NotContains(t, v, "@acme.example", "owner addresses are never read")
		}
	}
}

func TestTestFailedWatchKeepsStateOnFailedPoll(t *testing.T) {
	f := newFake(t)
	f.override(failingRoute(testBody("a", "A", "NEEDS_ATTENTION", nil)))
	w := newFailedWatch(map[string]any{"poll_seconds": int64(60)}, func(pluginsdk.TriggerEvent) error { return nil }, time.Now)
	assert.Equal(t, time.Minute, w.poll)
	s := f.source()
	cfg, err := s.loadConfig(f.config(nil))
	require.NoError(t, err)
	w.c = s.newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, w.pollOnce(context.Background()))
	f.override(route{Method: http.MethodGet, Path: "/tests", Status: http.StatusBadGateway, Body: obj{"message": "Bad gateway"}})
	require.Error(t, w.pollOnce(context.Background()))
	assert.Equal(t, map[string]bool{"a": true}, w.failing)
}

func TestTestFailedWatchErrors(t *testing.T) {
	err := (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"client_id": "vci_1", "client_secret": "x"}, "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	f := newFake(t)
	err = f.source().Watch(context.Background(), f.config(map[string]any{"client_secret": "wrong"}), triggerTestFailed, nil, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}
