package servicebus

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

func TestWatchFiresOncePerRise(t *testing.T) {
	f := newFake(t)
	// Above, still above, back to the threshold, above again.
	f.deadLetters = []int64{0, 6, 9, 5, 7}
	s := f.source()
	var mu sync.Mutex
	tick := testNow
	s.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		tick = tick.Add(time.Second)
		return tick
	}
	ctx, cancel := context.WithCancel(context.Background())
	var events []pluginsdk.TriggerEvent
	done := make(chan error, 1)
	go func() {
		done <- s.Watch(ctx, secretConfig(nil), triggerDeadLetters, map[string]any{"entities": []string{"Sales-SB/orders", "other-ns/orders"}, "threshold": int64(5)}, func(ev pluginsdk.TriggerEvent) error {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			return nil
		})
	}()
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.polls >= 6
	}, 5*time.Second, time.Millisecond)
	cancel()
	require.NoError(t, <-done)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 2)
	ev := events[0]
	assert.Equal(t, kindQueue, ev.Target.Kind)
	assert.Equal(t, "Sales-SB", ev.Target.Namespace)
	assert.Equal(t, "orders", ev.Target.Name)
	assert.Equal(t, map[string]any{"condition": conditionAbove, "namespace": "Sales-SB", "entity": "orders", "dead_letter_count": int64(6), "threshold": int64(5)}, ev.Facts)
	assert.Equal(t, int64(7), events[1].Facts["dead_letter_count"])
	assert.NotEqual(t, ev.Fingerprint, events[1].Fingerprint)
	for _, e := range events {
		_, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], e)
		require.NoError(t, err)
	}
}

func TestWatchStopsWhenAzureRefusesTheIdentity(t *testing.T) {
	f := newFake(t)
	f.failPath = nsBase + "/queues/orders"
	err := f.source().Watch(context.Background(), secretConfig(nil), triggerDeadLetters, map[string]any{"entities": []string{"Sales-SB/orders"}, "threshold": int64(0)}, func(pluginsdk.TriggerEvent) error { return nil })
	require.ErrorContains(t, err, "403")
}

func TestWatchRefusesBadParams(t *testing.T) {
	f := newFake(t)
	s := f.source()
	for _, p := range []map[string]any{
		{},
		{"entities": []string{"Sales-SB/orders"}},
		{"entities": []string{"orders"}, "threshold": int64(1)},
		{"entities": []string{"Sales-SB/orders"}, "threshold": int64(-1)},
	} {
		err := s.Watch(context.Background(), secretConfig(nil), triggerDeadLetters, p, nil)
		assert.Equal(t, codes.InvalidArgument, code(err), p)
	}
	assert.Equal(t, codes.InvalidArgument, code(s.Watch(context.Background(), secretConfig(nil), "other", nil, nil)))
}

func TestCapFact(t *testing.T) {
	assert.Equal(t, "ab", capFact("a\x07b"))
	long := make([]byte, pluginsdk.MaxTriggerFactLength+10)
	for i := range long {
		long[i] = 'x'
	}
	assert.Len(t, capFact(string(long)), pluginsdk.MaxTriggerFactLength)
}
