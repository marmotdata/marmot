package dbt

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiscoverAppliesDocumentedDefaults checks a config with only the required options catalogues models, sources and seeds from the manifest and catalog in the production environment, as the defaults document, and that explicit values are kept.
func TestDiscoverAppliesDocumentedDefaults(t *testing.T) {
	var s Source
	result, err := s.Discover(context.Background(), pluginsdk.RawConfig{
		"target_path":  "testdata/column_lineage",
		"project_name": "shop",
	})
	require.NoError(t, err)

	byMRN := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		byMRN[*a.MRN] = a
	}
	for _, mrn := range []string{stgOrdersModelMRN, customerOrdersMRN, rawOrdersMRN, rawCustomersMRN, countryCodesMRN} {
		require.Contains(t, byMRN, mrn)
		assert.Equal(t, "production", byMRN[mrn].Metadata["environment"], mrn)
	}

	result, err = s.Discover(context.Background(), pluginsdk.RawConfig{
		"target_path":     "testdata/column_lineage",
		"project_name":    "shop",
		"environment":     "staging",
		"discover_models": false, "discover_sources": false,
	})
	require.NoError(t, err)
	for _, a := range result.Assets {
		assert.NotEqual(t, "Model", a.Type, "discover_models false should find no models")
		assert.Equal(t, "staging", a.Metadata["environment"], *a.MRN)
	}
}

// TestDiscoverColumnOrderIsStable checks schema.dbt lists columns in the catalog's ordinal order on every run, so an unchanged project never rewrites the stored schema.
func TestDiscoverColumnOrderIsStable(t *testing.T) {
	want := map[string][]string{
		stgOrdersViewMRN: {"order_id", "customer_id", "amount"},
		"mrn://asset/table/postgresql/analytics.marts.customer_orders": {"customer_id", "customer_name", "country_name", "total_amount"},
		countryCodesMRN: {"code", "country_name"},
	}
	for i := 0; i < 20; i++ {
		result := discoverFixture(t)
		seen := 0
		for _, a := range result.Assets {
			names, ok := want[*a.MRN]
			if !ok {
				continue
			}
			seen++
			var cols []DbtSchemaColumn
			require.NoError(t, json.Unmarshal([]byte(a.Schema["dbt"]), &cols), *a.MRN)
			got := make([]string, len(cols))
			for j, c := range cols {
				got[j] = c.Name
			}
			require.Equal(t, names, got, "run %d: %s", i, *a.MRN)
		}
		require.Equal(t, len(want), seen, "run %d: every asset checked should be discovered", i)
	}
}

// TestSourceAndSeedColumnsFollowTheCatalog checks a source's and a seed's columns follow the catalog's ordinal order, as a model's do, rather than name order.
func TestSourceAndSeedColumnsFollowTheCatalog(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"target_path": "testdata/column_lineage", "project_name": "shop"})
	require.NoError(t, err)
	columns := map[string]NodeColumn{"id": {Name: "id"}, "customer_id": {Name: "customer_id"}, "amount": {Name: "amount"}}
	catalogCols := map[string]CatalogColumn{"id": {Name: "id", Index: 1}, "customer_id": {Name: "customer_id", Index: 2}, "amount": {Name: "amount", Index: 3}}
	s := &Source{
		config: cfg,
		catalog: &DBTCatalog{
			Sources: map[string]CatalogNode{"source.shop.raw.orders": {Columns: catalogCols}},
			Nodes:   map[string]CatalogNode{"seed.shop.orders_seed": {Columns: catalogCols}},
		},
	}
	names := func(a pluginsdk.Asset) []string {
		var cols []DbtSchemaColumn
		require.NoError(t, json.Unmarshal([]byte(a.Schema["dbt"]), &cols))
		out := make([]string, len(cols))
		for i, c := range cols {
			out[i] = c.Name
		}
		return out
	}
	want := []string{"id", "customer_id", "amount"}

	source := s.createSourceAsset(ManifestNode{UniqueID: "source.shop.raw.orders", Name: "orders", Database: "analytics", Schema: "raw", Columns: columns})
	assert.Equal(t, want, names(source), "source columns")

	seed := s.createSeedAsset(ManifestNode{UniqueID: "seed.shop.orders_seed", Name: "orders_seed", Database: "analytics", Schema: "seeds", Columns: columns}, "seed.shop.orders_seed")
	assert.Equal(t, want, names(seed), "seed columns")
}
