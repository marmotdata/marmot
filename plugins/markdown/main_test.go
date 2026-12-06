package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, one process per
// call, so the tool manifest, discovery and a read all survive the gRPC
// boundary and the SDK's own checks.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "markdown", meta.ID)
	assert.True(t, meta.SupportsTools)
	require.Len(t, meta.Tools, 2)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	handbook, err := filepath.Abs(filepath.Join("markdown", "testdata", "handbook"))
	require.NoError(t, err)
	config := pluginsdk.RawConfig{
		"path":         handbook,
		"kind_mapping": []any{map[string]any{"pattern": "runbooks/**", "kind": "runbook"}},
	}
	result, err := bin.Discover(ctx, config)
	require.NoError(t, err)
	assert.Len(t, result.Assets, 5)
	assert.Len(t, result.Documentation, 5)

	res, err := bin.ExecuteTool(ctx, config, pluginsdk.ToolRequest{
		Tool: "read_entry_source", Params: map[string]any{"path": "runbooks/restart-kafka.md"},
		Identity: "user:alice@example.com", Origin: "task_run:1",
	})
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "local", out["backend"])
	assert.Equal(t, false, out["editable"], "a local folder is never written")
}
