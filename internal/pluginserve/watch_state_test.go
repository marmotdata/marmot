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

// awayWatcher works for a time, if at all, and then fails whenever it is tried.
type awayWatcher struct {
	flakyWatcher
	works time.Duration
	tries *[]time.Time
}

func (w awayWatcher) WatchTrigger(ctx context.Context, _ string, _ map[string]any, _ string, _ map[string]any, _ func([]pluginsdk.TriggerSpec) error) (pluginsdk.TriggerStream, error) {
	*w.tries = append(*w.tries, time.Now())
	if len(*w.tries) > 1 || w.works == 0 {
		return nil, errors.New("connection refused")
	}
	ctx, cancel := context.WithTimeout(ctx, w.works)
	return &endingStream{ctx: ctx, cancel: cancel}, nil
}

func TestAWatchThatWorkedIsTriedMoreOftenForAWhile(t *testing.T) {
	// pauses returns the longest pause between two tries that began in the span after the watch first failed.
	pauses := func(t *testing.T, works, from, to time.Duration) (longest time.Duration) {
		synctest.Test(t, func(t *testing.T) {
			var tries []time.Time
			failed := time.Now().Add(works)
			w := &triggerWatch{source: LocalSource{Name: "shop", PluginID: "test"}, name: "unhealthy", watcher: awayWatcher{works: works, tries: &tries}, dispatcher: newTriggerDispatcher(nil)}
			ctx, cancel := context.WithDeadline(t.Context(), failed.Add(time.Hour))
			defer cancel()
			w.run(ctx, make(chan error, 1))
			for i := 1; i < len(tries); i++ {
				if at := tries[i-1].Sub(failed); at >= from && at < to {
					longest = max(longest, tries[i].Sub(tries[i-1]))
				}
			}
		})
		return longest
	}
	assert.LessOrEqual(t, pauses(t, time.Hour, 0, 9*time.Minute), 10*time.Second, "it worked and may be back soon")
	assert.Greater(t, pauses(t, time.Hour, 0, 9*time.Minute), 5*time.Second, "but is not tried without a pause")
	assert.Greater(t, pauses(t, time.Hour, 12*time.Minute, time.Hour), 30*time.Second, "it has been away for long")
	assert.Greater(t, pauses(t, 0, 2*time.Minute, time.Hour), 30*time.Second, "it never worked")
	assert.Greater(t, pauses(t, 5*time.Second, 2*time.Minute, 9*time.Minute), 30*time.Second, "it ended before it could count as working")
}
