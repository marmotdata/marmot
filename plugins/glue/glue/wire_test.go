package glue

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its tools and triggers over the real wire protocol, refuses a write without a precondition before the plugin sees it, and runs a read and a planned write against the fake.
func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	f := newFakeGlue(t)
	f.answer("GetJobRun", map[string]any{"JobRun": map[string]any{"Id": runA, "JobName": "load_orders", "JobRunState": "RUNNING", "Arguments": map[string]any{"--db_password": trapText}}})
	f.answer("BatchStopJobRun", map[string]any{})

	_, err = bin.ExecuteTool(ctx, toolsConfig(f), toolReq(toolStopJobRun, map[string]any{"job_name": "load_orders", "run_id": runA}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	// A run ID outside its declared shape is refused by the SDK before the plugin is called.
	_, err = bin.ExecuteTool(ctx, f.config(nil), toolReq(toolGetJobRun, map[string]any{"job_name": "load_orders", "run_id": "../etc"}))
	require.Error(t, err)

	read, err := bin.ExecuteTool(ctx, f.config(nil), toolReq(toolGetJobRun, map[string]any{"job_name": "load_orders", "run_id": runA}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.NotContains(t, string(read.Output), trapText)

	req := toolReq(toolStopJobRun, map[string]any{"job_name": "load_orders", "run_id": runA})
	plan, err := bin.PlanTool(ctx, toolsConfig(f), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, toolsConfig(f), req)
	require.NoError(t, err)
	assert.Len(t, f.called("BatchStopJobRun"), 1)
}
