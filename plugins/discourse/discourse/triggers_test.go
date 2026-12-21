package discourse

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestTopicCreated(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true, watchInterval: 10 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	events := make(chan pluginsdk.TriggerEvent, 10)
	done := make(chan error, 1)
	go func() {
		done <- s.Watch(ctx, f.config(nil), triggerTopicCreated, map[string]any{"categories": []string{"engineering"}}, func(e pluginsdk.TriggerEvent) error {
			events <- e
			return nil
		})
	}()
	// Wait for the first look, which only learns the topics already there.
	require.Eventually(t, func() bool { return f.callsTo("GET /c/engineering/1/l/latest.json") >= 2 }, 3*time.Second, 5*time.Millisecond)

	now := time.Now().UTC().Format(time.RFC3339)
	f.mu.Lock()
	f.topics = append(f.topics,
		&fakeTopic{id: 50, title: "New question about orders", category: 1, archetype: "regular", visible: true, tags: []string{"orders"}, createdAt: now, author: "ada"},
		&fakeTopic{id: 51, title: "Made by the tools", category: 1, archetype: "regular", visible: true, createdAt: now, author: fakeUser},
		&fakeTopic{id: 52, title: "Unlisted", category: 1, archetype: "regular", visible: false, createdAt: now, author: "ada"},
		&fakeTopic{id: 53, title: "Moved in from long ago", category: 1, archetype: "regular", visible: true, createdAt: "2020-01-01T00:00:00Z", author: "ada"},
		&fakeTopic{id: 54, title: "In a subcategory", category: 2, archetype: "regular", visible: true, createdAt: now, author: "ada"},
	)
	f.mu.Unlock()

	var e pluginsdk.TriggerEvent
	select {
	case e = <-events:
	case <-ctx.Done():
		t.Fatal("no event")
	}
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindTopic, Namespace: f.host() + "/c/1", Name: "50"}, e.Target)
	assert.Equal(t, map[string]any{"category": "engineering", "category_id": int64(1), "topic_id": int64(50), "tags": "orders", "url": f.url() + "/t/50"}, e.Facts)
	assert.Equal(t, "New question about orders", e.Detail)
	for _, v := range e.Facts {
		if s, ok := v.(string); ok {
			assert.NotContains(t, s, "question", "the title travels only as detail")
		}
	}

	// Several more polls report nothing else.
	n := f.callsTo("GET /c/engineering/1/l/latest.json")
	require.Eventually(t, func() bool { return f.callsTo("GET /c/engineering/1/l/latest.json") >= n+3 }, 3*time.Second, 5*time.Millisecond)
	assert.Empty(t, events)
	cancel()
	assert.NoError(t, <-done)
}

func TestTopicCreatedRefusals(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	emit := func(pluginsdk.TriggerEvent) error { return nil }
	err := s.Watch(context.Background(), f.config(nil), triggerTopicCreated, map[string]any{"categories": []string{"nope"}}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(nil), triggerTopicCreated, map[string]any{}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(nil), "other", map[string]any{"categories": []string{"engineering"}}, emit)
	assert.Equal(t, codes.InvalidArgument, code(err))
	err = s.Watch(context.Background(), f.config(map[string]any{"api_key": "bad"}), triggerTopicCreated, map[string]any{"categories": []string{"engineering"}}, emit)
	assert.Equal(t, codes.PermissionDenied, code(err))
}
