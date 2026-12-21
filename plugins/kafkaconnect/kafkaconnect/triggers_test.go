package kafkaconnect

import (
	"errors"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recorder struct {
	events []pluginsdk.TriggerEvent
	fail   error
}

func (r *recorder) emit(ev pluginsdk.TriggerEvent) error {
	if r.fail != nil {
		return r.fail
	}
	r.events = append(r.events, ev)
	return nil
}

func newTestWatch(t *testing.T, f *fakeConnect, trigger string, params map[string]any) *watch {
	t.Helper()
	server := f.start(t)
	return newWatch(newClient(server.URL, "", "", true), trigger, params)
}

var t0 = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func TestTaskFailed_FiresOnceWhenATaskFails(t *testing.T) {
	f := newFakeConnect().with(ordersSinkWithTwoTasks).with(fileSourceFixture)
	w := newTestWatch(t, f, triggerTaskFailed, nil)
	rec := &recorder{}

	require.NoError(t, w.poll(t.Context(), t0, rec.emit))
	assert.Empty(t, rec.events)

	f.setStates("orders-sink", stateRunning, stateRunning, stateFailed)
	require.NoError(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	require.Len(t, rec.events, 1)
	ev := rec.events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindTask, Namespace: "orders-sink", Name: "task-1"}, ev.Target)
	assert.Equal(t, map[string]any{
		"condition": "failed", "connector": "orders-sink", "task_id": int64(1), "state": "FAILED",
		"previous_state": "RUNNING", "connector_type": "sink", "worker_id": "worker-2:8083",
	}, ev.Facts)
	assert.Equal(t, "org.apache.kafka.connect.errors.ConnectException: task 1 died", ev.Detail)
	_, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[1], ev)
	require.NoError(t, err)

	// Still failed at the next poll: no second event.
	require.NoError(t, w.poll(t.Context(), t0.Add(2*time.Minute), rec.emit))
	assert.Len(t, rec.events, 1)

	// Restarted and failed again: a new event with its own fingerprint.
	f.setStates("orders-sink", stateRunning, stateRunning, stateRunning)
	require.NoError(t, w.poll(t.Context(), t0.Add(3*time.Minute), rec.emit))
	f.setStates("orders-sink", stateRunning, stateRunning, stateFailed)
	require.NoError(t, w.poll(t.Context(), t0.Add(4*time.Minute), rec.emit))
	require.Len(t, rec.events, 2)
	assert.NotEqual(t, rec.events[0].Fingerprint, rec.events[1].Fingerprint)
}

func TestTaskFailed_IgnoresFailuresFromBeforeTheWatch(t *testing.T) {
	f := newFakeConnect().with(brokenSinkFixture)
	w := newTestWatch(t, f, triggerTaskFailed, nil)
	rec := &recorder{}
	require.NoError(t, w.poll(t.Context(), t0, rec.emit))
	require.NoError(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	assert.Empty(t, rec.events)
}

func TestTaskFailed_ANewConnectorThatFailsAtOnceFires(t *testing.T) {
	f := newFakeConnect().with(fileSourceFixture)
	w := newTestWatch(t, f, triggerTaskFailed, nil)
	rec := &recorder{}
	require.NoError(t, w.poll(t.Context(), t0, rec.emit))

	f.with(brokenSinkFixture)
	require.NoError(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	require.Len(t, rec.events, 1)
	assert.Equal(t, "broken-sink", rec.events[0].Facts["connector"])
	assert.NotContains(t, rec.events[0].Facts, "previous_state")
	assert.True(t, strings.HasPrefix(rec.events[0].Detail, "org.apache.kafka.connect.errors.ConnectException: Couldn't find or create file"))
}

func TestTaskFailed_TheTraceIsCutToTheDetailLimit(t *testing.T) {
	f := newFakeConnect().with(fileSourceFixture)
	w := newTestWatch(t, f, triggerTaskFailed, nil)
	rec := &recorder{}
	require.NoError(t, w.poll(t.Context(), t0, rec.emit))
	f.with(brokenSinkFixture)
	require.NoError(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	require.Len(t, rec.events, 1)
	assert.LessOrEqual(t, len(rec.events[0].Detail), pluginsdk.MaxTriggerDetail)
	assert.Greater(t, len(f.status("broken-sink").Tasks[0].Trace), pluginsdk.MaxTriggerDetail)
}

func TestTaskFailed_WatchesOnlyTheNamedConnectors(t *testing.T) {
	f := newFakeConnect().with(ordersSinkWithTwoTasks).with(fileSinkFixture)
	w := newTestWatch(t, f, triggerTaskFailed, map[string]any{"connectors": []string{"orders-file-sink"}})
	rec := &recorder{}
	require.NoError(t, w.poll(t.Context(), t0, rec.emit))
	f.setStates("orders-sink", stateRunning, stateFailed, stateFailed)
	require.NoError(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	assert.Empty(t, rec.events)
	f.setStates("orders-file-sink", stateRunning, stateFailed)
	require.NoError(t, w.poll(t.Context(), t0.Add(2*time.Minute), rec.emit))
	require.Len(t, rec.events, 1)
	assert.Equal(t, "orders-file-sink", rec.events[0].Facts["connector"])
}

func TestTaskFailed_AFailedEmitIsRetriedAtTheNextPoll(t *testing.T) {
	f := newFakeConnect().with(fileSinkFixture)
	w := newTestWatch(t, f, triggerTaskFailed, nil)
	rec := &recorder{}
	require.NoError(t, w.poll(t.Context(), t0, rec.emit))
	f.setStates("orders-file-sink", stateRunning, stateFailed)
	rec.fail = errors.New("host gone")
	require.Error(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	rec.fail = nil
	require.NoError(t, w.poll(t.Context(), t0.Add(2*time.Minute), rec.emit))
	assert.Len(t, rec.events, 1)
}

func TestConnectorFailed_FiresForTheConnectorInstanceNotItsTasks(t *testing.T) {
	f := newFakeConnect().with(ordersSinkWithTwoTasks)
	w := newTestWatch(t, f, triggerConnectorFailed, nil)
	rec := &recorder{}
	require.NoError(t, w.poll(t.Context(), t0, rec.emit))

	f.setStates("orders-sink", stateRunning, stateFailed)
	require.NoError(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	assert.Empty(t, rec.events, "a failed task is task_failed's to report")

	s := f.status("orders-sink")
	s.Connector.State, s.Connector.Trace = stateFailed, "java.lang.IllegalStateException: no route to db"
	f.setStatus("orders-sink", s)
	require.NoError(t, w.poll(t.Context(), t0.Add(2*time.Minute), rec.emit))
	require.Len(t, rec.events, 1)
	ev := rec.events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindConnector, Name: "orders-sink"}, ev.Target)
	assert.Equal(t, map[string]any{"condition": "failed", "connector": "orders-sink", "state": "FAILED", "previous_state": "RUNNING", "connector_type": "sink", "worker_id": "worker-1:8083"}, ev.Facts)
	assert.Equal(t, "java.lang.IllegalStateException: no route to db", ev.Detail)
	_, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
	require.NoError(t, err)
}

func TestWatch_ReadsStatusesWithoutConfig(t *testing.T) {
	f := newFakeConnect().with(ordersSinkWithTwoTasks)
	w := newTestWatch(t, f, triggerTaskFailed, nil)
	require.NoError(t, w.poll(t.Context(), t0, (&recorder{}).emit))
	assert.Equal(t, []string{"/connectors?expand=status"}, f.requests)
}

func TestWatch_AWorkerWithoutExpandIsReadConnectorByConnector(t *testing.T) {
	f := newFakeConnect().with(fileSinkFixture)
	f.noExpand = true
	w := newTestWatch(t, f, triggerTaskFailed, nil)
	rec := &recorder{}
	require.NoError(t, w.poll(t.Context(), t0, rec.emit))
	f.setStates("orders-file-sink", stateRunning, stateFailed)
	require.NoError(t, w.poll(t.Context(), t0.Add(time.Minute), rec.emit))
	assert.Len(t, rec.events, 1)
}

func TestWatch_UnknownTriggerFails(t *testing.T) {
	err := (&Source{}).Watch(t.Context(), pluginsdk.RawConfig{"host": "http://connect:8083"}, "nope", nil, (&recorder{}).emit)
	assert.ErrorContains(t, err, "unknown trigger")
}
