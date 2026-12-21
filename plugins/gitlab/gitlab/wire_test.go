package gitlab

import (
	"context"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, declares its
// tools and triggers, runs a pipeline read and a planned comment against
// the stub, with the SDK's own checks in between. Each call starts the
// process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	s := newStub(t)
	s.raw("GET /api/v4/projects/7/pipelines/1001", 200, `{"id": 1001, "ref": "main", "status": "failed"}`)
	s.raw("GET /api/v4/projects/7/pipelines/1001/jobs", 200, `[]`)
	s.raw("GET /api/v4/projects/7/merge_requests/8", 200, `{"iid": 8, "state": "opened", "updated_at": "2026-12-01T10:00:00.000Z"}`)
	s.raw("POST /api/v4/projects/7/merge_requests/8/notes", 201, `{"id": 9}`)
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(TriggerSpecs()), meta.TriggersDigest)

	read, err := bin.ExecuteTool(ctx, s.config(nil), request(toolGetPipeline, map[string]any{"project": "acme/data/pipelines", "pipeline_id": int64(1001)}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.Contains(t, string(read.Output), `"status":"failed"`)

	config := s.config(map[string]any{"tools": allowAll})
	req := request(toolCommentMR, map[string]any{"project": "acme/data/pipelines", "iid": int64(8), "body": "Checked"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	assert.Nil(t, done.Undo)
	assert.True(t, s.called("POST /api/v4/projects/7/merge_requests/8/notes"))
}
