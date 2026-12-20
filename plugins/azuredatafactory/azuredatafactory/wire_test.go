package azuredatafactory

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its tools and trigger over the real wire protocol, and refuses a write that carries no precondition before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	out, err := bin.Validate(ctx, pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "subscription_id": testSub})
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", out["audience"])

	_, err = bin.ExecuteTool(ctx, toolConfig(), toolReq(toolRunPipeline, map[string]any{"pipeline": "load_orders"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	// A parameter outside its declared bounds is refused by the SDK before the plugin is called.
	_, err = bin.ExecuteTool(ctx, secretConfig(nil), toolReq(toolGetRun, map[string]any{"run_id": "not-a-uuid"}))
	require.Error(t, err)
}
