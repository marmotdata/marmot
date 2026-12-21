package wikijs

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPageUpdatedFiresOncePerChange(t *testing.T) {
	f := newFake(t)
	s := &Source{watchInterval: 20 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan pluginsdk.TriggerEvent, 10)
	done := make(chan error, 1)
	go func() {
		done <- s.Watch(ctx, f.config(nil), triggerPageUpdated, map[string]any{"paths": []string{"engineering"}}, func(ev pluginsdk.TriggerEvent) error {
			events <- ev
			return nil
		})
	}()
	// Let the first poll record where the wiki stands.
	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	f.touch(f.pages[1]) // home: not watched
	f.touch(f.pages[4]) // the draft: unpublished
	f.touch(f.pages[3]) // deploy: watched
	f.mu.Unlock()

	select {
	case ev := <-events:
		assert.Equal(t, "3", ev.Target.Name)
		assert.Equal(t, "Deploy", ev.Detail)
		assert.Equal(t, "engineering/runbooks/deploy", ev.Facts["path"])
		assert.Equal(t, false, ev.Facts["created"])
	case <-time.After(5 * time.Second):
		t.Fatal("no event for the watched page")
	}
	select {
	case ev := <-events:
		t.Fatalf("a second event %+v for one change", ev)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	require.NoError(t, <-done)
}

func TestWatchRefusesAWrongKey(t *testing.T) {
	f := newFake(t)
	err := (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL, "api_key": "wrong"}, triggerPageUpdated, map[string]any{"paths": []string{"engineering"}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
}
