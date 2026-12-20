package tableau

import (
	"testing"

	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary over the gRPC protocol the Marmot host uses: its metadata, a discovery and a read and a write tool against the fake, so Serve's own request checks sit in front of the plugin.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	bin := plugintest.Build(t, "..")

	meta, err := bin.Meta(t.Context())
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, len(ToolSpecs()))

	result, err := bin.Discover(t.Context(), f.config())
	require.NoError(t, err)
	assert.Len(t, result.Assets, 5)

	res, err := bin.ExecuteTool(t.Context(), f.config(), toolReq(toolGetJob, map[string]any{"job_id": jobID}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), "RefreshExtract")

	req := toolReq(toolAddWorkbookTag, map[string]any{"workbook_id": wbID, "tag": "reviewed"})
	plan, err := bin.PlanTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err = bin.ExecuteTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveWorkbookTag, res.Undo.Tool)
	assert.Contains(t, f.tags[wbID], "reviewed")
}
