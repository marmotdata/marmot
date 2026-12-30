package dbt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testdata/facts and testdata/facts_dbt15 are what dbt 1.12.8 and 1.5.12 wrote for one project built in PostgreSQL, trimmed. In it accepted_values on orders.status and unique on orders.amount fail, and accepted_values on orders.amount is switched off.
const pgTable = "mrn://asset/table/postgresql/dbt_witness."

// discover runs the plugin over a folder of artifacts and gives the metadata of each asset.
func discover(t *testing.T, path string, config pluginsdk.RawConfig) map[string]map[string]any {
	t.Helper()
	raw := pluginsdk.RawConfig{"target_path": path, "project_name": "shop"}
	for k, v := range config {
		raw[k] = v
	}
	result, err := (&Source{}).Discover(context.Background(), raw)
	require.NoError(t, err)
	out := map[string]map[string]any{}
	for _, a := range result.Assets {
		require.NotContains(t, out, *a.MRN, "a run takes one asset for each MRN")
		wire, err := json.Marshal(a.Metadata)
		require.NoError(t, err)
		var metadata map[string]any
		require.NoError(t, json.Unmarshal(wire, &metadata))
		out[*a.MRN] = metadata
	}
	return out
}

// TestTablesLandOnTheWarehousesOwnAssets holds the MRNs dbt gives its tables against those the PostgreSQL plugin gave the same database.
func TestTablesLandOnTheWarehousesOwnAssets(t *testing.T) {
	raw, err := os.ReadFile("testdata/facts/postgresql_mrns.json")
	require.NoError(t, err)
	var native []string
	require.NoError(t, json.Unmarshal(raw, &native))

	tables := 0
	for mrn, metadata := range discover(t, "testdata/facts", nil) {
		if _, model := metadata["dbt_materialized"]; model {
			continue
		}
		tables++
		assert.Contains(t, native, mrn)
	}
	assert.Equal(t, 11, tables)
}

// project writes a project's artifacts, given as JSON, to a folder. Without results or a catalog the file is left out.
func project(t *testing.T, adapter, nodes, sources, results, catalog string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		require.True(t, json.Valid([]byte(content)), name)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	write("manifest.json", `{"metadata":{"adapter_type":"`+adapter+`"},"nodes":{`+nodes+`},"sources":{`+sources+`}}`)
	if results != "" {
		write("run_results.json", `{"metadata":{"generated_at":"2026-12-01T10:00:00Z"},"results":[`+results+`]}`)
	}
	if catalog != "" {
		write("catalog.json", catalog)
	}
	return dir
}

func model(name, more string) string {
	return `"model.shop.` + name + `":{"unique_id":"model.shop.` + name + `","name":"` + name + `","resource_type":"model","package_name":"shop","database":"wh","schema":"marts","config":{"materialized":"table"}` + more + `}`
}

// The types are those the warehouse plugins give, read in their code: plugins/snowflake discover.go, plugins/bigquery source.go, plugins/postgresql source.go, plugins/redshift discover.go.
func TestTypesAreTheWarehousePlugins(t *testing.T) {
	for _, c := range []struct{ adapter, materialized, want, before string }{
		{"snowflake", "dynamic_table", "table/snowflake", "dynamic-table/snowflake"},
		{"snowflake", "materialized_view", "view/snowflake", "materialized-view/snowflake"},
		{"bigquery", "materialized_view", "table/bigquery", "materialized-view/bigquery"},
		{"postgres", "materialized_view", "view/postgresql", "materialized-view/postgresql"},
		{"redshift", "materialized_view", "view/redshift", "materialized-view/redshift"},
	} {
		dir := project(t, c.adapter, `"model.shop.m":{"unique_id":"model.shop.m","name":"m","resource_type":"model","package_name":"shop","database":"wh","schema":"marts","config":{"materialized":"`+c.materialized+`"}}`, "", "", "")
		result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"target_path": dir, "project_name": "shop"})
		require.NoError(t, err)
		require.Len(t, result.Assets, 2)
		table := result.Assets[1]
		assert.Equal(t, "mrn://asset/"+c.want+"/wh.marts.m", *table.MRN, c.adapter)
		assert.Contains(t, table.PreviousMRNs, "mrn://asset/"+c.before+"/wh.marts.m", "an asset filed under dbt's own type is moved")
		assertLineageOnlyReferencesDiscoveredAssets(t, result.Assets, result.Lineage)
	}
}

func TestTwoSourcesOfOneTableAreOneAsset(t *testing.T) {
	source := func(name string) string {
		return `"source.shop.` + name + `.orders":{"unique_id":"source.shop.` + name + `.orders","name":"orders","source_name":"` + name + `","resource_type":"source","package_name":"shop","database":"wh","schema":"raw"}`
	}
	assert.Len(t, discover(t, project(t, "postgres", "", source("app")+","+source("legacy"), "", ""), nil), 1)
}

// A snapshot's table is the asset the warehouse's own plugin files, whichever way each spells the name. The paths are those plugins/postgresql assetMRN, plugins/snowflake assetMRN and plugins/bigquery tableMRN build, from names as each warehouse stores them.
func TestASnapshotIsTheAssetOfTheWarehousePlugin(t *testing.T) {
	for _, c := range []struct {
		adapter, provider       string
		database, schema, table string
		stored                  []string
	}{
		{"postgres", "PostgreSQL", "wh", "Snapshots", "Customers_Snap", []string{"wh", "Snapshots", "Customers_Snap"}},
		{"snowflake", "Snowflake", "analytics", "snapshots", "customers_snap", []string{"ANALYTICS", "SNAPSHOTS", "CUSTOMERS_SNAP"}},
		{"bigquery", "BigQuery", "my-project-1", "Snapshots", "Customers_Snap", []string{"my-project-1", "Snapshots", "Customers_Snap"}},
	} {
		dir := project(t, c.adapter, `"snapshot.shop.s":{"unique_id":"snapshot.shop.s","name":"s","alias":"`+c.table+`","resource_type":"snapshot","package_name":"shop","database":"`+c.database+`","schema":"`+c.schema+`","config":{"materialized":"snapshot"}}`, "", "", "")
		result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"target_path": dir, "project_name": "shop", "target_zone": "Prod"})
		require.NoError(t, err)
		require.Len(t, result.Assets, 1)
		assert.Equal(t, pluginsdk.BaseConfig{Zone: "Prod"}.AssetMRN("Table", c.provider, c.stored...), *result.Assets[0].MRN)
		assert.Equal(t, "Table", result.Assets[0].Type)
		assert.Equal(t, []string{c.provider}, result.Assets[0].Providers)
	}
}
