package openmetadata

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiscover_MatchesNativePluginsForRenamedProviders checks, for the service types whose provider changed to match the technology's own plugin, that an imported entity lands on the MRN that plugin gives the same object, so the two merge. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z, which the run maps every service onto.
func TestDiscover_MatchesNativePluginsForRenamedProviders(t *testing.T) {
	result := discover(t, newFakeOM().
		with("databases", entity("dbx", "Databricks", "dbx.shop")).
		with("tables",
			tableEntity("dbx", "Databricks", "dbx.shop.sales.customers", "Regular"),
			tableEntity("dbx", "Databricks", "dbx.shop.sales.daily_revenue", "View")).
		with("storedProcedures", entity("dbx", "Databricks", "dbx.shop.sales.mask_email")).
		with("dashboards", entity("pbi", "PowerBI", "pbi.5f0d0a1e-4444-4444-8444-000000000001")).
		with("pipelines", entity("kc", "KafkaConnect", "kc.file-sink-orders")),
		pluginsdk.RawConfig{"service_map": map[string]any{"dbx": "z", "pbi": "z", "kc": "z"}})

	cases := []struct {
		assetType, name, want string
	}{
		// plugins/databricks: test/e2e/plugins/databricks/expected.json files a workspace's catalogs, tables, views and functions under Unity Catalog
		{"Catalog", "shop", "mrn://asset/catalog/unity-catalog@z/shop"},
		{"Table", "customers", "mrn://asset/table/unity-catalog@z/shop.sales.customers"},
		{"View", "daily_revenue", "mrn://asset/view/unity-catalog@z/shop.sales.daily_revenue"},
		{"Function", "mask_email", "mrn://asset/function/unity-catalog@z/shop.sales.mask_email"},
		// plugins/powerbi: test/e2e/plugins/powerbi/expected.json
		{"Dashboard", "5f0d0a1e-4444-4444-8444-000000000001", "mrn://asset/dashboard/power-bi@z/5f0d0a1e-4444-4444-8444-000000000001"},
		// plugins/kafkaconnect: test/e2e/plugins/kafkaconnect/expected.json
		{"Pipeline", "file-sink-orders", "mrn://asset/pipeline/kafka-connect@z/file-sink-orders"},
	}
	for _, tc := range cases {
		asset := findAsset(result, tc.assetType, tc.name)
		require.NotNil(t, asset, tc.want)
		assert.Equal(t, tc.want, *asset.MRN)
	}
}

// OpenMetadata names a dbt Cloud pipeline by its job id alone and types it Pipeline, where plugins/dbtcloud makes a Job named account.job, so only the provider can agree. It has to, or a dbt Cloud job reached both ways sits under two providers.
func TestDiscover_DBTCloudUsesTheDbtCloudPluginsProvider(t *testing.T) {
	result := discover(t, newFakeOM().
		with("pipelines", entity("dbtc", "DBTCloud", "dbtc.4001")),
		pluginsdk.RawConfig{"service_map": map[string]any{"dbtc": "z"}})

	asset := findAsset(result, "Pipeline", "4001")
	require.NotNil(t, asset)
	parsed, err := mrn.ParseMRN(*asset.MRN)
	require.NoError(t, err)
	// plugins/dbtcloud: test/e2e/plugins/dbtcloud/expected.json, mrn://asset/job/dbt-cloud@${ZONE}/1001.4001
	assert.Equal(t, "dbt-cloud", parsed.Provider)
	assert.Equal(t, []string{"dbt Cloud"}, asset.Providers)
}

// An asset an earlier release filed under the old provider is listed in PreviousMRNs, so the server moves it to the new MRN and keeps its id, history and edits instead of withdrawing it.
func TestDiscover_RenamedProvidersListTheMRNTheLastReleaseGave(t *testing.T) {
	result := discover(t, newFakeOM().
		with("tables", tableEntity("dbx", "Databricks", "dbx.shop.sales.customers", "Regular")).
		with("dashboards", entity("pbi", "PowerBIReportServer", "pbi.sales")).
		with("pipelines",
			entity("kc", "KafkaConnect", "kc.file-sink-orders"),
			entity("dbtc", "DBTCloud", "dbtc.4001")),
		pluginsdk.RawConfig{"service_map": map[string]any{"dbx": "z", "pbi": "z", "kc": "z", "dbtc": "z"}})

	assert.Contains(t, findAsset(result, "Table", "customers").PreviousMRNs, "mrn://asset/table/databricks@z/shop.sales.customers")
	assert.Contains(t, findAsset(result, "Dashboard", "sales").PreviousMRNs, "mrn://asset/dashboard/powerbi@z/sales")
	assert.Contains(t, findAsset(result, "Pipeline", "file-sink-orders").PreviousMRNs, "mrn://asset/pipeline/kafka@z/file-sink-orders")
	assert.Contains(t, findAsset(result, "Pipeline", "4001").PreviousMRNs, "mrn://asset/pipeline/dbt@z/4001")
}

// With no service_map entry the asset carries a host hint, which the server resolves and never stores, so the old MRN is also listed without a zone, the form it was stored under when no zone claimed the host.
func TestDiscover_RenamedProvidersListTheOldMRNWithoutAHostHint(t *testing.T) {
	result := discover(t, newFakeOM().
		with("services/pipelineServices", map[string]interface{}{
			"name": "kc", "serviceType": "KafkaConnect",
			"connection": map[string]interface{}{"config": map[string]interface{}{"hostPort": "http://connect:8083"}},
		}).
		with("pipelines", entity("kc", "KafkaConnect", "kc.file-sink-orders")), nil)

	asset := findAsset(result, "Pipeline", "file-sink-orders")
	require.NotNil(t, asset)
	require.Contains(t, *asset.MRN, "@host=", "the service's address is passed on as a host hint")
	assert.Contains(t, asset.PreviousMRNs, "mrn://asset/pipeline/kafka/file-sink-orders")
}

func TestDiscover_UnchangedProvidersListNoOtherProvider(t *testing.T) {
	result := discover(t, newFakeOM().
		with("tables", tableEntity("pg", "Postgres", "pg.shop.public.orders", "Regular")), nil)

	for _, previous := range findAsset(result, "Table", "orders").PreviousMRNs {
		parsed, err := mrn.ParseMRN(previous)
		require.NoError(t, err)
		assert.Equal(t, "postgresql", parsed.Provider, previous)
	}
}
