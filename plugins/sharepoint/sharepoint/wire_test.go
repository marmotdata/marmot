package sharepoint

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its tools and triggers over the real wire protocol, and refuses a write that carries no precondition before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	out, err := bin.Validate(ctx, pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "sites": []any{testSite}})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", out["audience"])

	_, err = bin.ExecuteTool(ctx, toolConfig(), toolReq(toolPostMessage, map[string]any{"team_id": testTeam, "channel_id": testChannel, "text": "hi"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	_, err = bin.ExecuteTool(ctx, toolConfig(), toolReq(toolCreateMarkdown, map[string]any{"drive_id": testDrive, "path": "a/../b.md\n", "content": "x"}))
	require.Error(t, err, "a path outside the manifest's pattern is refused by Serve")
}
