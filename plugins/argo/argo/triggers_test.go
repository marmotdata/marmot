package argo

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func collect(events *[]pluginsdk.TriggerEvent) func(pluginsdk.TriggerEvent) error {
	return func(ev pluginsdk.TriggerEvent) error {
		*events = append(*events, ev)
		return nil
	}
}

const failedWorkflows = `{"metadata":{},"items":[
	{"metadata":{"name":"nightly-etl-a","namespace":"data","uid":"f1","labels":{"workflows.argoproj.io/workflow-template":"nightly-etl","workflows.argoproj.io/cron-workflow":"nightly-etl-cron"}},"status":{"phase":"Failed","finishedAt":"2026-12-20T02:11:30Z","message":"child failed"}},
	{"metadata":{"name":"slack-notify-b","namespace":"data","uid":"f2","labels":{"workflows.argoproj.io/cluster-workflow-template":"slack-notify"}},"status":{"phase":"Error","message":"timeout"}},
	{"metadata":{"name":"adhoc","namespace":"data","uid":"f3","labels":{}},"status":{"phase":"Failed"}}]}`

func TestWorkflowFailedTrigger(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/workflows/data", Query: map[string]string{"listOptions.labelSelector": labelPhase + " in (Failed,Error)"}, Body: failedWorkflows})
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c, err := workflowsClient(context.Background(), config)
	require.NoError(t, err)

	w := newWorkflowWatch(c, config, map[string]any{"templates": []string{"data/nightly-etl"}})
	var events []pluginsdk.TriggerEvent
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	require.NoError(t, w.poll(context.Background(), now, collect(&events)))
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindWorkflow, Namespace: "data", Name: "nightly-etl-a"}, ev.Target)
	assert.Equal(t, map[string]any{"condition": "failed", "phase": "Failed", "template": "data/nightly-etl", "cluster_scope": false, "finished_at": "2026-12-20T02:11:30Z", "cron_workflow": "nightly-etl-cron"}, ev.Facts)
	assert.Equal(t, "child failed", ev.Detail)

	// The same failure is reported once.
	require.NoError(t, w.poll(context.Background(), now, collect(&events)))
	assert.Len(t, events, 1)

	// Every template: the cluster template's workflow fires too, the ad hoc one never does.
	all := newWorkflowWatch(c, config, nil)
	events = nil
	require.NoError(t, all.poll(context.Background(), now, collect(&events)))
	require.Len(t, events, 2)
	assert.Equal(t, "slack-notify", events[1].Facts["template"])
	assert.Equal(t, true, events[1].Facts["cluster_scope"])
}

func TestApplicationUnhealthyTrigger(t *testing.T) {
	f := newFake(t)
	config, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c, err := argoCDClient(context.Background(), config)
	require.NoError(t, err)

	w := newAppWatch(c, config, nil)
	var events []pluginsdk.TriggerEvent
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	require.NoError(t, w.poll(context.Background(), now, collect(&events)))
	require.Len(t, events, 2)
	assert.Equal(t, "degraded", events[0].Facts["condition"])
	assert.Equal(t, "out_of_sync", events[1].Facts["condition"])
	assert.Equal(t, "shop-worker", events[0].Target.Name)
	require.NoError(t, w.poll(context.Background(), now, collect(&events)))
	assert.Len(t, events, 2, "a condition that still holds fires once")

	// It recovers, then degrades again: it fires again.
	f.override(route{Method: http.MethodGet, Path: "/cd/api/v1/applications", Body: `{"metadata":{},"items":[]}`})
	require.NoError(t, w.poll(context.Background(), now, collect(&events)))
	f.override(route{Method: http.MethodGet, Path: "/cd/api/v1/applications", File: "applications.json"})
	require.NoError(t, w.poll(context.Background(), now, collect(&events)))
	assert.Len(t, events, 4)

	only := newAppWatch(c, config, map[string]any{"conditions": []string{"degraded"}, "applications": []string{"shop-api"}})
	events = nil
	require.NoError(t, only.poll(context.Background(), now, collect(&events)))
	assert.Empty(t, events)
}

func TestWatchUnknownTrigger(t *testing.T) {
	f := newFake(t)
	err := (&Source{}).Watch(context.Background(), f.config(nil), "nope", nil, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Error(t, err)
}
