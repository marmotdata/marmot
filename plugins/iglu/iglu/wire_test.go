package iglu

import (
	"context"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, passes the SDK's start-up checks, refuses a bad config and discovers the fake server.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	srv := newServer(t)
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "iglu", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.False(t, meta.SupportsTools)
	assert.False(t, meta.SupportsTriggers)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"registry_type": "static"})
	assert.Error(t, err)

	found, err := bin.Discover(ctx, pluginsdk.RawConfig{"url": srv.URL, "api_key": testKey})
	require.NoError(t, err)
	assert.Len(t, found.Assets, 4)
	assert.Len(t, found.Lineage, 2)
}
