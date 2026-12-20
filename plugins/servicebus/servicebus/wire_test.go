package servicebus

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its tools and trigger over the real wire protocol and refuses a parameter outside its declared bounds before the plugin sees it.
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

	_, err = bin.ExecuteTool(ctx, secretConfig(nil), pluginsdk.ToolRequest{Tool: toolRuntime, Origin: "task_run:1", Params: map[string]any{"namespace": "x", "entity": "orders"}})
	require.Error(t, err)
}
