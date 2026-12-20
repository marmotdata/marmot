package main_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveTools runs the built plugin's tools against a real Jenkins seeded from test/e2e/plugins/jenkins/fixture, whose address is in JENKINS_E2E_URL; it is skipped without one. It queues a parameterised build of deploy-api, reads it and its console log, aborts it, and disables and re-enables the job. Each run leaves an aborted build on deploy-api, so point it at a stack the end-to-end test is not using.
func TestLiveTools(t *testing.T) {
	base := os.Getenv("JENKINS_E2E_URL")
	if base == "" {
		t.Skip("JENKINS_E2E_URL is not set")
	}
	bin := plugintest.Build(t, ".")
	ctx := context.Background()
	config := pluginsdk.RawConfig{"url": base, "username": "admin", "api_token": "admin", "tools": map[string]any{"jobs": []any{"deploy-api"}}}
	req := func(tool string, params map[string]any) pluginsdk.ToolRequest {
		return pluginsdk.ToolRequest{Tool: tool, Params: params, Origin: "task_run:6f1c1a3e-0000-4000-8000-000000000002", Identity: "user:ada@example.com"}
	}
	write := func(r pluginsdk.ToolRequest) *pluginsdk.ToolResult {
		t.Helper()
		plan, err := bin.PlanTool(ctx, config, r)
		require.NoError(t, err)
		r.Precondition = plan.Precondition
		result, err := bin.ExecuteTool(ctx, config, r)
		require.NoError(t, err)
		return result
	}
	readBuild := func() map[string]any {
		t.Helper()
		result, err := bin.ExecuteTool(ctx, config, req("get_build", map[string]any{"job": "deploy-api"}))
		require.NoError(t, err)
		var out map[string]any
		require.NoError(t, json.Unmarshal(result.Output, &out))
		return out
	}

	_, err := bin.PlanTool(ctx, config, req("trigger_build", map[string]any{"job": "deploy-api", "param_1_name": "ENVIRONMENT", "param_1_value": "prod"}))
	require.Error(t, err, "a value outside the choices is refused")

	queued := write(req("trigger_build", map[string]any{"job": "deploy-api", "param_1_name": "ENVIRONMENT", "param_1_value": "staging", "param_2_name": "VERSION", "param_2_value": "e2e-live"}))
	assert.Contains(t, string(queued.After), "queue_item")

	var running map[string]any
	require.Eventually(t, func() bool {
		result, err := bin.ExecuteTool(ctx, config, req("get_build", map[string]any{"job": "deploy-api"}))
		if err != nil {
			return false
		}
		var out map[string]any
		if json.Unmarshal(result.Output, &out) != nil {
			return false
		}
		running = out
		return out["building"] == true && strings.Contains(string(result.Output), `"value":"e2e-live"`)
	}, 90*time.Second, time.Second, "the queued build starts with the given parameters")
	number := int64(running["number"].(float64))

	require.Eventually(t, func() bool {
		tail, err := bin.ExecuteTool(ctx, config, req("get_console_tail", map[string]any{"job": "deploy-api", "build": number}))
		return err == nil && tail.Untrusted && strings.Contains(string(tail.Output), "deploying e2e-live to staging")
	}, 30*time.Second, time.Second)

	write(req("abort_build", map[string]any{"job": "deploy-api", "build": number}))
	require.Eventually(t, func() bool { return readBuild()["result"] == "ABORTED" }, 60*time.Second, time.Second)

	disabled := write(req("disable_job", map[string]any{"job": "deploy-api"}))
	require.NotNil(t, disabled.Undo)
	write(req(disabled.Undo.Tool, disabled.Undo.Params))

	result, err := bin.Discover(ctx, config)
	require.NoError(t, err)
	for _, a := range result.Assets {
		if *a.Name == "deploy-api" {
			assert.Equal(t, false, a.Metadata["disabled"])
			assert.Equal(t, "ABORTED", a.Metadata["last_build_result"])
		}
	}
}
