package dataform

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestWatchReportsEachFailureOnce(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	withInvocations(f,
		invocation("ok", "nightly", "SUCCEEDED", "2026-12-19T01:00:00Z", "2026-12-19T01:05:00Z"),
		invocation("fail-new", "nightly", "FAILED", "2026-12-19T02:00:00Z", "2026-12-19T02:05:00Z"),
		invocation("fail-old", "nightly", "FAILED", "2026-12-17T02:00:00Z", "2026-12-17T02:05:00Z"),
		invocation("fail-hourly", "hourly", "FAILED", "2026-12-19T02:15:00Z", "2026-12-19T02:16:00Z"),
		invocation("running", "nightly", "RUNNING", "2026-12-19T02:50:00Z", ""),
	)
	f.set("GET /v1/"+testRepo+"/workflowInvocations/fail-new:query", map[string]any{"workflowInvocationActions": []any{
		map[string]any{"target": tgt(testProject, "marts", "fct_orders"), "state": "FAILED", "failureReason": "division by zero"},
	}})
	src := f.source()
	c, err := src.dataform(context.Background(), &Config{ProjectID: testProject, Location: "us-central1"}, cloudPlatformReadOnly)
	require.NoError(t, err)

	w := newWatch(c, map[string]any{"workflow_configs": []string{"nightly"}})
	var got []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { got = append(got, ev); return nil }
	require.NoError(t, w.poll(context.Background(), now, emit))
	require.Len(t, got, 1, "an old failure and another workflow config's are not reported")
	ev := got[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindWorkflowInvocation, Namespace: "analytics", Name: "fail-new"}, ev.Target)
	assert.Equal(t, "acme-analytics.marts.fct_orders: division by zero", ev.Detail)
	assert.Equal(t, "nightly", ev.Facts["workflow_config"])

	require.NoError(t, w.poll(context.Background(), now.Add(5*time.Minute), emit))
	assert.Len(t, got, 1, "a failure is reported once")

	// Without a workflow config filter the hourly failure is reported too; a failed action read leaves the detail empty.
	w = newWatch(c, nil)
	got = nil
	require.NoError(t, w.poll(context.Background(), now, emit))
	assert.Len(t, got, 2)
}
