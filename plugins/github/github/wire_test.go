package github

import (
	"context"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, declares its triggers, runs an Actions read and a planned label change against the stub, with the SDK's own checks in between. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ts := newTriageStub(t)
	ts.json("GET /repos/acme/ci/actions/runs/1", 200, runJSON(1, ".github/workflows/ci.yml", "completed", "failure", 1, "2026-12-01T10:05:00Z"))
	ts.json("GET /repos/acme/ci/actions/runs/1/jobs", 200, map[string]any{"total_count": 0, "jobs": []any{}})
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.TriggersDigest(TriggerSpecs()), meta.TriggersDigest)

	read, err := bin.ExecuteTool(ctx, ts.config(nil), request(toolGetWorkflowRun, map[string]any{"repo": "ci", "run_id": int64(1)}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.Contains(t, string(read.Output), `"workflow":".github/workflows/ci.yml"`)

	config := ts.config(map[string]any{"tools": allowRepo})
	req := request(toolAddLabel, map[string]any{"repo": "ci", "number": int64(5), "label": "Needs Triage"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolRemoveLabel, done.Undo.Tool)
	assert.Contains(t, ts.labels, "needs triage")
}
