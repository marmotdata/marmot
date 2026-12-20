package kafka

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLagWatchFiresOnTransitions(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	f.commit("other", "customers", 0, 0)
	spec := TriggerSpecs()[0]
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		if err != nil {
			return err
		}
		events = append(events, checked)
		return nil
	}
	ctx, now := context.Background(), time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	w := newWatch(f.admin, map[string]any{"groups": []string{"bill*"}, "threshold": int64(20)})

	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, events, 1, "billing is 30 behind; other is not watched")
	ev := events[0]
	assert.Equal(t, triggerLag, ev.Trigger)
	assert.Equal(t, kindGroup, ev.Target.Kind)
	assert.Equal(t, "billing", ev.Target.Name)
	assert.Equal(t, int64(30), ev.Facts["total_lag"])
	assert.Equal(t, "orders", ev.Facts["most_lagging_topic"])

	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 1, "a condition that still holds is not reported again")

	for p := int32(0); p < 3; p++ {
		f.commit("billing", "orders", p, 10)
	}
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 1, "lag back under the threshold clears")

	for i := 0; i < 30; i++ {
		f.produce("orders", int32(i%3))
	}
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, events, 2, "rising above the threshold again fires again")
}

func TestLagWatchExactGroupsAndDefaults(t *testing.T) {
	w := newWatch(nil, nil)
	assert.Equal(t, int64(defaultLagThreshold), w.threshold)
	_, exact := w.exactGroups()
	assert.False(t, exact)
	w = newWatch(nil, map[string]any{"groups": []string{"a", "b"}})
	g, exact := w.exactGroups()
	assert.True(t, exact)
	assert.Equal(t, []string{"a", "b"}, g)
	w = newWatch(nil, map[string]any{"groups": []string{"a", "b-*"}})
	_, exact = w.exactGroups()
	assert.False(t, exact)
}
