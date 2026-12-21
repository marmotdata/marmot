package main

import (
	"context"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the metadata, assets and lineage of a discovery survive the gRPC boundary and the SDK's own checks.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "datacontract", meta.ID)
	assert.True(t, meta.Federates)
	assert.False(t, meta.SupportsTools)
	assert.Len(t, meta.AssetSchemas, 3)

	dir, err := filepath.Abs(filepath.Join("datacontract", "testdata", "contracts"))
	require.NoError(t, err)
	result, err := bin.Discover(ctx, pluginsdk.RawConfig{"path": dir, "server_zones": map[string]any{"production": "prod-eu"}})
	require.NoError(t, err)
	require.Len(t, result.Assets, 10)
	require.Len(t, result.Lineage, 9)

	var orders *pluginsdk.Asset
	for i, a := range result.Assets {
		if *a.MRN == "mrn://asset/table/postgresql@prod-eu/shop.sales.orders" {
			orders = &result.Assets[i]
		}
	}
	require.NotNil(t, orders)
	assert.Equal(t, []any{"Orders team"}, orders.Metadata["owners"])
	assert.Equal(t, "One row per order.", *orders.Description)

	_, err = bin.Discover(ctx, pluginsdk.RawConfig{"path": filepath.Join(dir, "missing")})
	assert.Error(t, err)
}
