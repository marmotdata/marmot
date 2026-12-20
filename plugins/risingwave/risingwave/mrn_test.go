package risingwave

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAssetMRN(t *testing.T) {
	cfg := &Config{}
	assert.Equal(t, "mrn://asset/database/risingwave/dev", assetMRN(cfg, "Database", "dev"))
	assert.Equal(t, "mrn://asset/materialized-view/risingwave/dev.shop.order_totals", assetMRN(cfg, "Materialized View", "dev", "shop", "order_totals"))
	assert.NotEqual(t, assetMRN(cfg, "Table", "dev", "a", "t"), assetMRN(cfg, "Table", "dev", "b", "t"))

	zoned := &Config{BaseConfig: pluginsdk.BaseConfig{Zone: "prod"}}
	got := assetMRN(zoned, "Sink", "dev", "shop", "to_pg")
	assert.Equal(t, "mrn://asset/sink/risingwave@prod/dev.shop.to_pg", got)
	parsed, err := mrn.ParseMRN(got)
	require.NoError(t, err)
	assert.Equal(t, "prod", parsed.Zone)
}

// A function's MRN carries its argument types, joined without spaces because MRNs turn spaces into hyphens, so overloads stay apart and the MRN still parses.
func TestFunctionMRNParses(t *testing.T) {
	a := assetMRN(&Config{}, "Function", "dev", "shop", "add_tax(numeric,integer)")
	b := assetMRN(&Config{}, "Function", "dev", "shop", "add_tax(numeric)")
	assert.NotEqual(t, a, b)
	parsed, err := mrn.ParseMRN(a)
	require.NoError(t, err)
	assert.Equal(t, []string{"dev", "shop", "add_tax(numeric,integer)"}, parsed.Path())
}
