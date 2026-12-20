package dbtcloud

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:2b1f0e3c-6d4a-4c1b-9e8f-7a6b5c4d3e2f"

// pluginBinary builds this plugin, so the tools are exercised over the real wire protocol, where Serve checks every request against the manifest. The build cache makes every build after the first quick.
func pluginBinary(t *testing.T) plugintest.Binary {
	t.Helper()
	return plugintest.Build(t, "..")
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:analyst", Origin: testOrigin}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestMetaOverTheWire(t *testing.T) {
	meta, err := pluginBinary(t).Meta(context.Background())
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 6)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
}

func TestGetRunReadsOverTheWire(t *testing.T) {
	f := newShopCloud(t)
	f.run(5002)["status"] = runError
	f.run(5002)["status_message"] = "Database Error in model stg_orders"
	f.run(5002)["run_steps"] = []map[string]any{
		{"index": 1, "name": "Clone git repository", "status": runSuccess, "logs": "Cloned\n"},
		{"index": 2, "name": "Invoke dbt with `dbt build`", "status": runError, "logs": "line 1\nline 2\nDatabase Error in model stg_orders\n"},
	}
	bin := pluginBinary(t)
	ctx := context.Background()

	res, err := bin.ExecuteTool(ctx, f.config(nil), toolReq(toolGetRun, map[string]any{"run_id": 5002}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out runSummary
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "error", out.Status)
	assert.Equal(t, int64(4002), out.JobID)
	assert.Equal(t, "Database Error in model stg_orders", out.StatusMessage)
	assert.Equal(t, []stepSummary{{1, "Clone git repository", "success"}, {2, "Invoke dbt with `dbt build`", "error"}}, out.Steps)

	res, err = bin.ExecuteTool(ctx, f.config(nil), toolReq(toolGetRunLogs, map[string]any{"run_id": 5002, "lines": 2}))
	require.NoError(t, err)
	var logs struct {
		Steps []stepLog `json:"steps"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &logs))
	require.Len(t, logs.Steps, 1, "only the failed step")
	assert.Equal(t, 2, logs.Steps[0].Index)
	assert.Equal(t, 3, logs.Steps[0].TotalLines)
	assert.Equal(t, []string{"line 2", "Database Error in model stg_orders"}, logs.Steps[0].Lines)

	res, err = bin.ExecuteTool(ctx, f.config(nil), toolReq(toolListJobRuns, map[string]any{"job_id": 4001, "limit": 5}))
	require.NoError(t, err)
	var runs struct {
		JobName string       `json:"job_name"`
		Runs    []runSummary `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &runs))
	assert.Equal(t, "Nightly build", runs.JobName)
	require.Len(t, runs.Runs, 1)
	assert.Equal(t, int64(5001), runs.Runs[0].ID)

	// Reads stay within the config's projects: a run in another project is refused.
	_, err = bin.ExecuteTool(ctx, f.config(map[string]any{"project_ids": []string{"9999"}}), toolReq(toolGetRun, map[string]any{"run_id": 5002}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	// Serve refuses to plan a read.
	_, err = bin.PlanTool(ctx, f.config(nil), toolReq(toolGetRun, map[string]any{"run_id": 5002}))
	assert.Error(t, err)
}

func TestTriggerJobRunOverTheWire(t *testing.T) {
	f := newShopCloud(t)
	bin := pluginBinary(t)
	ctx := context.Background()
	cfg := f.config(map[string]any{"tools": map[string]any{"job_ids": []string{"4001"}}})
	req := toolReq(toolTriggerJob, map[string]any{"job_id": 4001, "reason": "orders look stale"})

	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.Equal(t, kindJob, plan.TargetKind)
	assert.Contains(t, plan.Summary, "Nightly build")
	assert.NotEmpty(t, plan.Precondition)
	assert.Empty(t, f.posts, "planning changes nothing")

	// Executing without the plan's precondition is refused by Serve, and with another one by the plugin.
	_, err = bin.ExecuteTool(ctx, cfg, req)
	require.Error(t, err)
	stale := req
	stale.Precondition = "sha256:0000"
	_, err = bin.ExecuteTool(ctx, cfg, stale)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.posts)

	req.Precondition = plan.Precondition
	res, err := bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.Contains(t, res.Summary, "Started run 6001")
	require.Len(t, f.posts, 1)
	assert.Equal(t, "/api/v2/accounts/1001/jobs/4001/run/", f.posts[0].Path)
	assert.Equal(t, "Triggered by Marmot "+testOrigin+": orders look stale", f.posts[0].Body["cause"])

	// The new run is queued, so a second trigger of the same plan is stale and a fresh plan is refused.
	_, err = bin.ExecuteTool(ctx, cfg, req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	_, err = bin.PlanTool(ctx, cfg, req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Len(t, f.posts, 1)
}

func TestWritesNeedTheJobInToolsScope(t *testing.T) {
	f := newShopCloud(t)
	bin := pluginBinary(t)
	ctx := context.Background()
	for _, cfg := range []pluginsdk.RawConfig{
		f.config(nil),
		f.config(map[string]any{"tools": map[string]any{"job_ids": []string{"4002"}}}),
		f.config(map[string]any{"environment_ids": []string{"3002"}, "tools": map[string]any{"job_ids": []string{"4001"}}}),
	} {
		_, err := bin.PlanTool(ctx, cfg, toolReq(toolTriggerJob, map[string]any{"job_id": 4001}))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	}
	assert.Empty(t, f.posts)
}

func TestCancelRunOverTheWire(t *testing.T) {
	f := newShopCloud(t)
	f.runs = append(f.runs, fakeRun(5004, 4001, runRunning, false))
	bin := pluginBinary(t)
	ctx := context.Background()
	cfg := f.config(map[string]any{"tools": map[string]any{"job_ids": []string{"4001"}}})

	// A finished run has nothing to cancel.
	_, err := bin.PlanTool(ctx, cfg, toolReq(toolCancelRun, map[string]any{"run_id": 5001}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	req := toolReq(toolCancelRun, map[string]any{"run_id": 5004})
	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"run_id":5004,"status":"cancelled"}`, string(res.After))
	require.Len(t, f.posts, 1)
	assert.Equal(t, "/api/v2/accounts/1001/runs/5004/cancel/", f.posts[0].Path)
}

func TestRetryFailedRunOverTheWire(t *testing.T) {
	f := newShopCloud(t)
	failed := fakeRun(5005, 4001, runError, false)
	failed["can_retry"] = true
	f.runs = append(f.runs, failed)
	bin := pluginBinary(t)
	ctx := context.Background()
	cfg := f.config(map[string]any{"tools": map[string]any{"job_ids": []string{"4001"}}})

	// A successful run is not retried.
	_, err := bin.PlanTool(ctx, cfg, toolReq(toolRetryRun, map[string]any{"run_id": 5001}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	req := toolReq(toolRetryRun, map[string]any{"run_id": 5005})
	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.Contains(t, res.Summary, "retrying run 5005")
	require.Len(t, f.posts, 1)
	assert.Equal(t, "/api/v2/accounts/1001/runs/5005/retry/", f.posts[0].Path)

	// The retry is now the job's latest run, so the failed run cannot be retried again.
	_, err = bin.PlanTool(ctx, cfg, toolReq(toolRetryRun, map[string]any{"run_id": 5005}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
}

func TestRetryRefusedWhenDBTCloudSaysNo(t *testing.T) {
	f := newShopCloud(t)
	failed := fakeRun(5005, 4001, runError, false)
	failed["can_retry"] = false
	failed["retry_not_supported_reason"] = "RETRY_UNSUPPORTED_CMD"
	f.runs = append(f.runs, failed)
	var s Source
	_, err := s.PlanTool(context.Background(), f.config(map[string]any{"tools": map[string]any{"job_ids": []string{"4001"}}}),
		toolReq(toolRetryRun, map[string]any{"run_id": 5005}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Contains(t, err.Error(), "RETRY_UNSUPPORTED_CMD")
}

func TestTailLines(t *testing.T) {
	lines, total := tailLines("a\nb\nc\n", 2)
	assert.Equal(t, []string{"b", "c"}, lines)
	assert.Equal(t, 3, total)
	lines, total = tailLines("", 5)
	assert.Empty(t, lines)
	assert.Zero(t, total)
	long := strings.Repeat("é", 400)
	lines, _ = tailLines(long, 1)
	assert.LessOrEqual(t, len(lines[0]), maxLogLineBytes)
	assert.True(t, strings.HasPrefix(long, lines[0]))
}

func TestWatchReportsRunsThatFailAfterItStarts(t *testing.T) {
	f := newShopCloud(t)
	old := fakeRun(5010, 4001, runError, false)
	f.runs = append(f.runs, old)
	cfg, err := parseConfig(f.config(nil))
	require.NoError(t, err)

	var mu sync.Mutex
	var events []pluginsdk.TriggerEvent
	w := &failedRunWatch{cfg: cfg, c: newClient(context.Background(), cfg), seen: map[int64]bool{}, emit: func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
		if err != nil {
			return err
		}
		mu.Lock()
		events = append(events, checked)
		mu.Unlock()
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.run(ctx, 20*time.Millisecond) }()

	time.Sleep(100 * time.Millisecond)
	f.mu.Lock()
	failed := fakeRun(5011, 4002, runError, false)
	failed["status_message"] = "Database Error"
	f.runs = append(f.runs, failed)
	f.mu.Unlock()
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(events) > 0 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	cancel()
	require.NoError(t, <-done)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 1, "the run that had already failed is not reported, and the new one once")
	ev := events[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindJob, Namespace: "3001", Name: "4002"}, ev.Target)
	assert.Equal(t, int64(5011), ev.Facts["run_id"])
	assert.Equal(t, "run_failed", ev.Facts["condition"])
	assert.Equal(t, "Database Error", ev.Detail)
}

func TestFailedRunEventTimes(t *testing.T) {
	for _, finished := range []string{"2026-12-01T10:05:00Z", "2026-12-01 10:05:00.000000+00:00"} {
		ev := failedRunEvent(run{ID: 1, JobDefinitionID: 2, EnvironmentID: 3, ProjectID: 4, Status: runError, FinishedAt: finished})
		assert.Equal(t, time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC), ev.ObservedAt.UTC(), finished)
	}
}
