package ga4

import (
	"context"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its metadata and validates a config over the gRPC protocol Marmot speaks. It has no endpoint setting, so discovery over the wire is covered by the e2e suite.
func TestBinaryOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "ga4", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.False(t, meta.SupportsTools)
	assert.False(t, meta.SupportsTriggers)
	assert.Len(t, meta.AssetSchemas, 5)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"account_ids": []any{"100"}, "bigquery_projects": map[string]any{"987654321012": "kelp-analytics"}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"property_ids": []any{"G-KELP12345"}})
	assert.Error(t, err)
}
