package risingwave

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLog is an event log that holds SINK_FAIL events, newest first like RisingWave returns them, and a clock.
type fakeLog struct {
	clock  time.Time
	events []sinkFailureEvent
}

func (f *fakeLog) now(context.Context) (time.Time, error) { return f.clock, nil }

func (f *fakeLog) failuresSince(_ context.Context, since time.Time) ([]sinkFailureEvent, error) {
	var out []sinkFailureEvent
	for i := len(f.events) - 1; i >= 0; i-- {
		if f.events[i].At.After(since) {
			out = append(out, f.events[i])
		}
	}
	return out, nil
}

func (f *fakeLog) fail(at time.Time, id int32, name, msg string) {
	f.events = append(f.events, sinkFailureEvent{sinkFailure: sinkFailure{At: at, Connector: "postgres", Error: msg}, SinkID: id, SinkName: name})
}

func TestSinkWatchFiresOnTransitions(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	log := &fakeLog{clock: t0}
	w := newSinkWatch(log, map[string]any{"clear_after_minutes": int64(5)})
	var got []pluginsdk.TriggerEvent
	emit := func(e pluginsdk.TriggerEvent) error { got = append(got, e); return nil }
	poll := func(at time.Time) {
		log.clock = at
		require.NoError(t, w.poll(context.Background(), emit))
	}

	poll(t0)
	assert.Empty(t, got, "no failures, no events")

	log.fail(t0.Add(10*time.Second), 29, "to_pg", "connection closed")
	log.fail(t0.Add(20*time.Second), 29, "to_pg", "connection refused")
	poll(t0.Add(time.Minute))
	require.Len(t, got, 1)
	assert.Equal(t, "to_pg", got[0].Target.Name)
	assert.Equal(t, kindSink, got[0].Target.Kind)
	assert.Equal(t, int64(29), got[0].Facts["sink_id"])
	assert.Equal(t, "connection refused", got[0].Detail, "the newest error is the detail")

	log.fail(t0.Add(90*time.Second), 29, "to_pg", "connection refused")
	poll(t0.Add(2 * time.Minute))
	assert.Len(t, got, 1, "a sink still failing does not fire again")

	poll(t0.Add(10 * time.Minute))
	assert.Len(t, got, 1, "a recovered sink clears without an event")

	log.fail(t0.Add(11*time.Minute), 29, "to_pg", "disk full")
	poll(t0.Add(12 * time.Minute))
	require.Len(t, got, 2, "failing again after recovering fires again")
	assert.NotEqual(t, got[0].Fingerprint, got[1].Fingerprint)

	log.fail(t0.Add(12*time.Minute+10*time.Second), 31, "to_kafka", "broker down")
	poll(t0.Add(13 * time.Minute))
	require.Len(t, got, 3, "another sink fires on its own")
	assert.Equal(t, "to_kafka", got[2].Target.Name)
}
