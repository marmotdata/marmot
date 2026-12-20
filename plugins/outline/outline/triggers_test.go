package outline

import (
	"context"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func stamped(d map[string]any, updated, published string) map[string]any {
	d["updatedAt"] = updated
	d["publishedAt"] = published
	return d
}

func TestWatchDocumentChanged(t *testing.T) {
	f := newFake(t)
	var mu sync.Mutex
	poll := 0
	var stop context.CancelFunc
	f.handle("documents.list", func(body map[string]any) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, "updatedAt", body["sort"])
		assert.Equal(t, "DESC", body["direction"])
		poll++
		if poll >= 4 {
			stop()
		}
		var data []any
		switch poll {
		case 1:
			// What is there when the watch starts is only recorded.
			data = []any{stamped(doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "", testCollection, "", true), "2026-12-01T10:00:00.000Z", "2026-11-01T10:00:00.000Z")}
		case 2:
			data = []any{
				// Published after the mark: new.
				stamped(doc(docOrders, "Z41UmY20ku", "Orders pipeline", "", testCollection, "", true), "2026-12-01T10:05:00.000Z", "2026-12-01T10:04:59.000Z"),
				// A draft changed: not reported.
				stamped(doc(docDraft, "wHd1h8JZ7g", "My draft", "", testCollection, "", false), "2026-12-01T10:04:00.000Z", ""),
				// Edited after the mark: changed.
				stamped(doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "", testCollection, "", true), "2026-12-01T10:03:00.000Z", "2026-11-01T10:00:00.000Z"),
				stamped(doc(docOther, "Q1w2E3r4T5", "Old notes", "", testCollection, "", true), "2026-11-01T10:00:00.000Z", "2026-11-01T10:00:00.000Z"),
			}
		default:
			// Nothing new: the same newest document again.
			data = []any{stamped(doc(docOrders, "Z41UmY20ku", "Orders pipeline", "", testCollection, "", true), "2026-12-01T10:05:00.000Z", "2026-12-01T10:04:59.000Z")}
		}
		return 200, map[string]any{"data": data}
	})

	var events []pluginsdk.TriggerEvent
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stop = cancel
	s := &Source{noSleep: true, watchInterval: 10 * time.Millisecond}
	err := s.Watch(ctx, f.config(nil), triggerDocumentChanged, map[string]any{"collections": []string{testCollection}}, func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, conditionPublished, events[0].Facts["condition"])
	assert.Equal(t, docOrders, events[0].Target.Name)
	assert.Equal(t, "Orders pipeline", events[0].Facts["title"])
	assert.Equal(t, "Grace Hopper", events[0].Facts["updated_by"])
	assert.Equal(t, conditionUpdated, events[1].Facts["condition"])
	assert.Equal(t, docRunbooks, events[1].Target.Name)
	assert.NotEqual(t, events[0].Fingerprint, events[1].Fingerprint)
	for _, ev := range events {
		assert.Equal(t, kindDocument, ev.Target.Kind)
		assert.Equal(t, testCollection, ev.Target.Namespace)
	}
}

func TestWatchRefusedKeyStops(t *testing.T) {
	f := newFake(t)
	cfg := f.config(map[string]any{"api_key": "ol_api_wrong000000000000000000000000000000000"})
	err := (&Source{noSleep: true}).Watch(context.Background(), cfg, triggerDocumentChanged, map[string]any{"collections": []string{testCollection}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestWatchBadParams(t *testing.T) {
	f := newFake(t)
	emit := func(pluginsdk.TriggerEvent) error { return nil }
	err := (&Source{}).Watch(context.Background(), f.config(nil), triggerDocumentChanged, map[string]any{}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = (&Source{}).Watch(context.Background(), f.config(nil), triggerDocumentChanged, map[string]any{"collections": []string{"eng"}}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = (&Source{}).Watch(context.Background(), f.config(nil), "nope", nil, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
}
