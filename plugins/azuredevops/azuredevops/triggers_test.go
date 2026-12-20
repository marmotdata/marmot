package azuredevops

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWatch(t *testing.T, f *fake, trigger string, params map[string]any, now time.Time) *watch {
	t.Helper()
	cfg, err := loadConfig(pluginsdk.RawConfig{"organization": testOrg, "token": testPAT})
	require.NoError(t, err)
	src := f.source()
	c, err := src.newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)
	return newWatch(c, cfg, trigger, params, now)
}

func collect(t *testing.T, w *watch, now time.Time) []pluginsdk.TriggerEvent {
	t.Helper()
	var got []pluginsdk.TriggerEvent
	require.NoError(t, w.poll(context.Background(), now, func(ev pluginsdk.TriggerEvent) error {
		got = append(got, ev)
		return nil
	}))
	return got
}

func TestRunFailedTrigger(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	failed := func(id int, finished string) map[string]any {
		return map[string]any{"id": id, "buildNumber": "b" + itoa(id), "status": "completed", "result": "failed", "reason": "individualCI", "sourceBranch": "refs/heads/main", "finishTime": finished, "definition": ref7(7, "orders-ci")}
	}
	f.routes["GET "+rAPI+"/build/builds"] = list(failed(501, "2026-12-01T11:50:00Z"))
	w := newTestWatch(t, f, triggerRunFailed, map[string]any{"projects": []string{"Retail"}, "pipelines": []string{"7"}}, now)

	got := collect(t, w, now)
	require.Len(t, got, 1)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindRun, Namespace: "Retail", Name: "501"}, got[0].Target)
	assert.Equal(t, "failed", got[0].Facts["condition"])
	assert.Equal(t, int64(7), got[0].Facts["pipeline_id"])
	assert.True(t, f.calledWith("GET "+rAPI+"/build/builds?", "definitions=7", "minTime=2026-12-01T11%3A00%3A00Z", "resultFilter=failed", "statusFilter=completed"))

	// The same failure is reported once; a new one is reported, and the window moves on.
	f.routes["GET "+rAPI+"/build/builds"] = list(failed(502, "2026-12-01T12:03:00Z"), failed(501, "2026-12-01T11:50:00Z"))
	got = collect(t, w, now.Add(5*time.Minute))
	require.Len(t, got, 1)
	assert.Equal(t, "502", got[0].Target.Name)
	assert.Equal(t, "2026-12-01T12:02:00Z", w.since.UTC().Format(time.RFC3339))
	for _, ev := range got {
		_, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
		require.NoError(t, err)
	}
}

func TestTaggedTrigger(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f.routes["POST "+rAPI+"/wit/wiql"] = map[string]any{"workItems": []any{map[string]any{"id": 77}, map[string]any{"id": 78}}}
	f.routes["GET "+rAPI+"/wit/workitems"] = list(
		map[string]any{"id": 77, "fields": map[string]any{"System.WorkItemType": "Bug", "System.State": "Active", "System.Title": "Orders late", "System.Tags": "Data; urgent"}},
		// CONTAINS also matched data-old, which is not the tag.
		map[string]any{"id": 78, "fields": map[string]any{"System.WorkItemType": "Task", "System.Tags": "data-old"}},
	)
	w := newTestWatch(t, f, triggerTagged, map[string]any{"tag": "data", "projects": []string{"Retail"}}, now)
	got := collect(t, w, now)
	require.Len(t, got, 2)
	assert.Equal(t, kindWorkItem, got[0].Target.Kind)
	assert.Equal(t, "77", got[0].Target.Name)
	assert.Equal(t, "Orders late", got[0].Detail)
	assert.Equal(t, kindPullRequest, got[1].Target.Kind)
	assert.Equal(t, "Retail/orders-service", got[1].Target.Namespace)
	assert.Contains(t, f.bodies["POST "+rAPI+"/wit/wiql"], "CONTAINS 'data'")
	for _, ev := range got {
		_, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[1], ev)
		require.NoError(t, err)
	}

	assert.Empty(t, collect(t, w, now.Add(time.Minute)), "an item still tagged is not reported again")

	// Untagging clears it, so tagging again fires again.
	f.routes["POST "+rAPI+"/wit/wiql"] = map[string]any{"workItems": []any{}}
	assert.Empty(t, collect(t, w, now.Add(2*time.Minute)))
	f.routes["POST "+rAPI+"/wit/wiql"] = map[string]any{"workItems": []any{map[string]any{"id": 77}}}
	got = collect(t, w, now.Add(3*time.Minute))
	require.Len(t, got, 1)
	assert.Equal(t, "77", got[0].Target.Name)
}

func TestTargetNamespace(t *testing.T) {
	assert.Equal(t, "Retail%20Shop/orders", targetNamespace("Retail Shop/orders"))
}
