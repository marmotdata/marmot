package dbtcloud

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each table is filed under the name and type the PostgreSQL plugin gives it. One that had another type before names the MRN it had, so the server moves the asset with what people wrote on it.
func TestTablesLandOnTheWarehousesOwnAssets(t *testing.T) {
	f := newShopCloud(t)
	f.artifacts = map[string][]byte{"5001/manifest.json": readTestdata(t, "relations/manifest.json"), "5001/catalog.json": readTestdata(t, "relations/catalog.json")}
	f.runs = f.runs[:1]
	var s Source
	result, err := s.Discover(context.Background(), f.config(map[string]any{"target_zone": "wh"}))
	require.NoError(t, err)

	const table, view, matview = "mrn://asset/table/postgresql@wh/wh.", "mrn://asset/view/postgresql@wh/wh.", "mrn://asset/materialized-view/postgresql@wh/wh."
	for mrn, was := range map[string]string{
		table + "raw.customers_v2":       "",
		table + "raw.aliased_t":          "",
		table + "raw.this_one":           "",
		table + "raw.shared":             "",
		table + "raw.hidden":             "",
		table + "marts.orders":           "",
		table + "seeds.renamed_t":        "",
		table + "snap.customers_history": "",
		view + "raw.v_countries":         table + "raw.v_countries",
		view + "raw.mv_daily":            table + "raw.mv_daily",
		view + "raw.mv_weekly":           table + "raw.mv_weekly",
		view + "marts.a_matview":         matview + "marts.a_matview",
	} {
		a := assetByMRN(result.Assets, mrn)
		if !assert.NotNil(t, a, mrn) {
			continue
		}
		if was != "" {
			assert.Equal(t, "View", a.Type, mrn)
			assert.Contains(t, a.PreviousMRNs, was)
		}
	}

	assertLineageOnlyReferencesDiscoveredAssets(t, result.Assets, result.Lineage)

	// The warehouse may have another table under a source's dbt name, so that name is neither used nor claimed.
	old := table + "raw.customers"
	assert.Nil(t, assetByMRN(result.Assets, old))
	for _, a := range result.Assets {
		assert.NotContains(t, a.PreviousMRNs, old)
	}

	shared := assetByMRN(result.Assets, table+"raw.shared")
	require.NotNil(t, shared.Description)
	assert.Equal(t, "Only the second source describes it", *shared.Description)
	assert.Equal(t, "A text with a  in it", *assetByMRN(result.Assets, table+"raw.hidden").Description, "a catalog can't store a NUL")
}

func TestWithoutNUL(t *testing.T) {
	assert.Equal(t, `{"a":"xy","b":"\\u0000","c":"\"\\"}`, string(withoutNUL([]byte(`{"a":"x\u0000y","b":"\\u0000","c":"\"\\\u0000"}`))))
}
