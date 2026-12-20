package argo

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fixture, runs a read tool and plans and runs a write tool. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/wf/api/v1/cron-workflows/data/nightly-etl-cron", Body: `{"metadata":{"name":"nightly-etl-cron","namespace":"data","uid":"c1"},"spec":{"schedules":["0 2 * * *"],"suspend":false}}`})
	f.override(route{Method: http.MethodPut, Path: "/wf/api/v1/cron-workflows/data/nightly-etl-cron/suspend", Body: `{"metadata":{"name":"nightly-etl-cron"},"spec":{"suspend":true}}`})
	f.override(appRoute("applications.json", "shop-worker"))

	env := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: env})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Len(t, meta.Tools, len(ToolSpecs()))
	assert.Len(t, meta.Triggers, len(TriggerSpecs()))

	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 11)
	assert.Len(t, result.Lineage, 18)

	config := toolConfig(f)
	read, err := bin.ExecuteTool(ctx, config, req(toolGetApplication, map[string]any{"application": "shop-worker"}))
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(read.Output), `"health":"Degraded"`), string(read.Output))

	r := req(toolSuspendCronWorkflow, map[string]any{"namespace": "data", "name": "nightly-etl-cron"})
	plan, err := bin.PlanTool(ctx, config, r)
	require.NoError(t, err)
	r.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, r)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolResumeCronWorkflow, done.Undo.Tool)
	assert.Len(t, f.calls(http.MethodPut, "/wf/api/v1/cron-workflows/data/nightly-etl-cron/suspend"), 1)

	// A parameter outside the manifest's pattern is refused by the SDK before the plugin sees it.
	_, err = bin.PlanTool(ctx, config, req(toolSuspendCronWorkflow, map[string]any{"namespace": "data/../x", "name": "nightly-etl-cron"}))
	assert.Error(t, err)
}
