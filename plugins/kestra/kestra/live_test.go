package kestra

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveTools runs the tools against a real Kestra holding the e2e fixture's flows (test/e2e/plugins/kestra/fixture). It is skipped unless KESTRA_TEST_URL, KESTRA_TEST_USERNAME and KESTRA_TEST_PASSWORD are set.
func TestLiveTools(t *testing.T) {
	base := os.Getenv("KESTRA_TEST_URL")
	if base == "" {
		t.Skip("KESTRA_TEST_URL is not set")
	}
	cfg := pluginsdk.RawConfig{"url": base, "username": os.Getenv("KESTRA_TEST_USERNAME"), "password": os.Getenv("KESTRA_TEST_PASSWORD"),
		"tools": map[string]any{"flows": []any{"marmot.ops/*"}}}
	s := &Source{}
	ctx := context.Background()

	write := func(tool string, params map[string]any) *pluginsdk.ToolResult {
		t.Helper()
		p, err := s.PlanTool(ctx, cfg, toolReq(tool, params))
		require.NoError(t, err, tool)
		req := toolReq(tool, params)
		req.Precondition = p.Precondition
		res, err := s.ExecuteTool(ctx, cfg, req)
		require.NoError(t, err, tool)
		return res
	}
	read := func(tool string, params map[string]any) map[string]any {
		t.Helper()
		res, err := s.ExecuteTool(ctx, cfg, toolReq(tool, params))
		require.NoError(t, err, tool)
		var out map[string]any
		require.NoError(t, json.Unmarshal(res.Output, &out))
		return out
	}
	waitFor := func(id string, states ...string) map[string]any {
		t.Helper()
		var out map[string]any
		require.Eventually(t, func() bool {
			out = read(toolGetExecution, map[string]any{"execution_id": id})
			for _, st := range states {
				if out["state"] == st {
					return true
				}
			}
			return false
		}, 60*time.Second, time.Second, "execution %s never reached %v", id, states)
		return out
	}
	startedID := func(res *pluginsdk.ToolResult) string {
		var after map[string]any
		require.NoError(t, json.Unmarshal(res.After, &after))
		return after["execution_id"].(string)
	}

	// A typed input the flow does not declare is refused before anything runs.
	_, err := s.PlanTool(ctx, cfg, toolReq(toolTriggerExecution, map[string]any{"namespace": "marmot.ops", "flow_id": "flaky", "inputs": `{"should_fail": "yes"}`}))
	assert.ErrorContains(t, err, "must be true or false")

	// Start a run that fails, read it and its logs, then restart it.
	id := startedID(write(toolTriggerExecution, map[string]any{"namespace": "marmot.ops", "flow_id": "flaky", "inputs": `{"should_fail": true}`}))
	ex := waitFor(id, "FAILED")
	assert.Equal(t, origin, ex["labels"].(map[string]any)["marmot.origin"])
	logs := read(toolExecutionLogs, map[string]any{"execution_id": id, "min_level": "ERROR"})
	assert.NotEmpty(t, logs["lines"])
	listed := read(toolListExecutions, map[string]any{"namespace": "marmot.ops", "flow_id": "flaky", "state": "FAILED"})
	assert.NotEmpty(t, listed["executions"])
	write(toolRestartExecution, map[string]any{"execution_id": id})
	waitFor(id, "FAILED")

	// Start a long run and kill it.
	slow := startedID(write(toolTriggerExecution, map[string]any{"namespace": "marmot.ops", "flow_id": "slow"}))
	waitFor(slow, "RUNNING")
	write(toolKillExecution, map[string]any{"execution_id": slow})
	waitFor(slow, "KILLED")

	// Disable a flow, see a start refused, and undo it.
	res := write(toolDisableFlow, map[string]any{"namespace": "marmot.ops", "flow_id": "slow"})
	_, err = s.PlanTool(ctx, cfg, toolReq(toolTriggerExecution, map[string]any{"namespace": "marmot.ops", "flow_id": "slow"}))
	assert.ErrorContains(t, err, "is disabled")
	write(res.Undo.Tool, res.Undo.Params)
}
