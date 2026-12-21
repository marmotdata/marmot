package bookstack

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestPageUpdated(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true, watchInterval: 10 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	events := make(chan pluginsdk.TriggerEvent, 10)
	done := make(chan error, 1)
	go func() {
		done <- s.Watch(ctx, f.config(nil), triggerPageUpdated, map[string]any{"books": []string{"handbook"}}, func(e pluginsdk.TriggerEvent) error {
			events <- e
			return nil
		})
	}()
	// Wait for the first look, which only learns where it starts.
	require.Eventually(t, func() bool { return f.callsTo("GET /api/pages?") >= 2 }, 3*time.Second, 5*time.Millisecond)

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	f.mu.Lock()
	f.page(11).updatedAt = now
	f.page(13).updatedAt = now // a draft
	f.page(14).updatedAt = now // a template
	f.page(20).updatedAt = now // another book
	f.mu.Unlock()

	var e pluginsdk.TriggerEvent
	select {
	case e = <-events:
	case <-ctx.Done():
		t.Fatal("no event")
	}
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindPage, Namespace: f.host() + "/books/1", Name: "11"}, e.Target)
	assert.Equal(t, map[string]any{"book": "handbook", "book_id": int64(1), "page_id": int64(11), "new": false, "url": f.url() + "/link/11"}, e.Facts)
	assert.Equal(t, "Loose page", e.Detail)

	// Several more polls report the same save nothing more.
	n := f.callsTo("GET /api/pages?")
	require.Eventually(t, func() bool { return f.callsTo("GET /api/pages?") >= n+3 }, 3*time.Second, 5*time.Millisecond)
	assert.Empty(t, events)

	// A second save of the same page is reported again.
	later := time.Now().UTC().Add(time.Second).Format("2006-01-02T15:04:05.000000Z")
	f.mu.Lock()
	f.page(10).updatedAt = later
	f.mu.Unlock()
	select {
	case e = <-events:
	case <-ctx.Done():
		t.Fatal("no second event")
	}
	assert.Equal(t, "10", e.Target.Name)
	assert.Equal(t, int64(2), e.Facts["chapter_id"])
	cancel()
	assert.NoError(t, <-done)
}

func TestPageUpdatedRefusals(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	emit := func(pluginsdk.TriggerEvent) error { return nil }
	err := s.Watch(context.Background(), f.config(nil), triggerPageUpdated, map[string]any{"books": []string{"nope"}}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(nil), triggerPageUpdated, map[string]any{}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(nil), "other", map[string]any{"books": []string{"handbook"}}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(map[string]any{"token_secret": "bad"}), triggerPageUpdated, map[string]any{"books": []string{"handbook"}}, emit)
	assert.Equal(t, codes.PermissionDenied, code(err))
}
