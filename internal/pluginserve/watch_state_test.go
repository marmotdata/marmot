package pluginserve

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

// flakyWatcher fails to watch until a moment, then watches for an hour at a time.
type flakyWatcher struct{ until time.Time }

func (w flakyWatcher) TriggerManifest(context.Context, string) ([]pluginsdk.TriggerSpec, error) {
	return []pluginsdk.TriggerSpec{testTriggerSpec()}, nil
}

func (w flakyWatcher) WatchTrigger(ctx context.Context, _ string, _ map[string]any, _ string, _ map[string]any, gate func([]pluginsdk.TriggerSpec) error) (pluginsdk.TriggerStream, error) {
	if err := gate([]pluginsdk.TriggerSpec{testTriggerSpec()}); err != nil {
		return nil, err
	}
	if time.Now().Before(w.until) {
		return nil, errors.New("too many watchers")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	return &endingStream{ctx: ctx, cancel: cancel}, nil
}

type endingStream struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *endingStream) Recv() (*pluginsdk.TriggerEvent, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func (s *endingStream) Close() error { s.cancel(); return nil }

func TestWhyAWatchDoesNotWorkIsTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var told []string
		w := &triggerWatch{
			source: LocalSource{Name: "shop", PluginID: "test"}, name: "unhealthy", policy: TriggerPolicy{Params: map[string]any{"for_minutes": 1}},
			watcher: flakyWatcher{until: time.Now().Add(2 * time.Minute)}, dispatcher: newTriggerDispatcher(nil),
			told: func(source, trigger string, err error) {
				now := source + " " + trigger + " works"
				if err != nil {
					now = source + " " + trigger + ": " + err.Error()
				}
				mu.Lock()
				defer mu.Unlock()
				if len(told) == 0 || told[len(told)-1] != now {
					told = append(told, now)
				}
			},
		}
		ctx, cancel := context.WithCancel(t.Context())
		go w.run(ctx, make(chan error, 1))
		time.Sleep(5 * time.Hour)
		cancel()
		synctest.Wait()
		assert.Equal(t, []string{"shop unhealthy: too many watchers", "shop unhealthy works"}, told, "one that ends after an hour is no problem")
	})
}
