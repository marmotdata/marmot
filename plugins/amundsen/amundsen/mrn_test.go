package amundsen

import (
	"strings"
	"testing"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These pin the exact strings the Marmot server will store. An asset
// imported from Amundsen has to land on the MRN the technology's own
// plugin produces, or the two runs leave two half populated assets.

func tableMRN(database, cluster, schema, table, assetType string) string {
	p := projectionFor(database)
	return assetMRN(assetType, p.TableProvider, p.TablePath(cluster, schema, table)...)
}

func TestTableMRN_PostgresTableIsDatabaseSchemaTable(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/postgresql/prod.public.orders", tableMRN("postgres", "prod", "public", "orders", "Table"))
}

func TestTableMRN_MySQLTableIsDatabaseTable(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/mysql/shop.orders", tableMRN("mysql", "gold", "shop", "orders", "Table"))
}

func TestTableMRN_HiveTableIsSchemaQualified(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/hive/sales.orders", tableMRN("hive", "gold", "sales", "orders", "Table"))
}

func TestTableMRN_SnowflakeTableKeepsEveryLevel(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/snowflake/analytics.public.orders", tableMRN("snowflake", "analytics", "public", "orders", "Table"))
}

func TestTableMRN_BigQueryTableIsProjectDatasetTable(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/bigquery/acme.sales.orders", tableMRN("bigquery", "acme", "sales", "orders", "Table"))
}

func TestTableMRN_AthenaIsCataloguedAsGlueByDatabaseAndTable(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/glue/sales.orders", tableMRN("athena", "awsdatacatalog", "sales", "orders", "Table"))
}

func TestTableMRN_SameTableNameInTwoSchemasDiffers(t *testing.T) {
	assert.NotEqual(t, tableMRN("postgres", "prod", "public", "orders", "Table"), tableMRN("postgres", "prod", "archive", "orders", "Table"))
}

func TestViewMRN_UsesTheViewType(t *testing.T) {
	assert.Equal(t, "mrn://asset/view/hive/sales.orders_view", tableMRN("hive", "gold", "sales", "orders_view", "View"))
}

func TestDashboardMRN_IsTheGroupAndTheDashboard(t *testing.T) {
	assert.Equal(t, "mrn://asset/dashboard/superset/finance-revenue",
		assetMRN("Dashboard", dashboardProviderFor("superset"), dashboardName("finance", "revenue")))
}

func TestTableMRN_DeltaLakeProviderLosesItsSpace(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/delta-lake/orders", tableMRN("delta", "prod", "sales", "orders", "Table"))
}

func TestAssets_EveryMRNIsKindedAndMatchesItsTypeAndProvider(t *testing.T) {
	c := discover(t, testConfig(), seededGraph())
	require.NotEmpty(t, c.assets)

	for _, asset := range c.assets {
		require.NotNil(t, asset.MRN)
		require.Len(t, asset.Providers, 1)

		parsed, err := mrn.ParseMRN(*asset.MRN)
		require.NoError(t, err)
		assert.False(t, parsed.Legacy, *asset.MRN)
		assert.Equal(t, strings.ToLower(asset.Type), parsed.Type)
		assert.Equal(t, strings.ReplaceAll(strings.ToLower(asset.Providers[0]), " ", "-"), parsed.Provider)
	}
}

func TestAssets_TablesKeepTheirOwnNameAndListTheirOldMRN(t *testing.T) {
	c := discover(t, testConfig(), seededGraph())

	found := false
	for _, asset := range c.assets {
		if asset.Type != "Table" || asset.Providers[0] != "PostgreSQL" {
			continue
		}
		found = true
		assert.NotContains(t, *asset.Name, ".")
		assert.Contains(t, asset.PreviousMRNs, "mrn://asset/table/postgresql/"+*asset.Name)
	}
	assert.True(t, found)
}

func TestLineage_EndpointsArePinnedToTheProjectedMRNs(t *testing.T) {
	c := discover(t, testConfig(), seededGraph())

	assert.True(t, hasEdge(c, "mrn://asset/table/postgresql/prod.public.customers", "mrn://asset/table/postgresql/prod.public.orders", "FEEDS"),
		"customers is upstream of orders")
	assert.True(t, hasEdge(c, "mrn://asset/table/postgresql/prod.public.orders", "mrn://asset/dashboard/superset/finance-revenue", "FEEDS"),
		"orders feeds the revenue dashboard")
	assert.True(t, hasEdge(c, "mrn://asset/dashboard/superset/finance-revenue", "mrn://asset/chart/superset/finance-revenue.revenue-by-region", "CONTAINS"),
		"the dashboard contains its chart")
}

// databricksRows are a Unity Catalog table and view as Amundsen's Databricks extractor stores them, with the catalog in the cluster slot, and a Power BI dashboard.
func databricksGraph() *fakeReader {
	f := newFakeReader()
	f.rows[tableQuery] = []map[string]any{
		{"database": "databricks", "cluster": "shop", "schema": "sales", "name": "customers", "key": "databricks://shop.sales/customers", "is_view": false},
		{"database": "databricks", "cluster": "shop", "schema": "sales", "name": "daily_revenue", "key": "databricks://shop.sales/daily_revenue", "is_view": true},
	}
	f.rows[tableLineageQuery] = []map[string]any{
		{"downstream": "databricks://shop.sales/daily_revenue", "upstream": "databricks://shop.sales/orders"},
	}
	f.rows[dashboardQuery] = []map[string]any{{
		"group_name": "finance", "name": "revenue", "cluster": "prod",
		"key": "powerbi_dashboard://prod.finance/revenue", "product": "powerbi",
		"charts": []any{map[string]any{"name": "Revenue by region", "id": "c1"}},
	}}
	return f
}

// TestDiscover_MatchesNativePluginsForRenamedProviders checks that Databricks tables land on the MRN plugins/databricks gives the same object. Each want is copied from test/e2e/plugins/databricks/expected.json without its ${ZONE}: Amundsen holds no address for the systems it describes, so this plugin never sets a zone.
func TestDiscover_MatchesNativePluginsForRenamedProviders(t *testing.T) {
	c := discover(t, testConfig(), databricksGraph())

	assert.Equal(t, "mrn://asset/table/unity-catalog/shop.sales.customers", *assetNamed(t, c, "Table", "customers").MRN)
	assert.Equal(t, "mrn://asset/view/unity-catalog/shop.sales.daily_revenue", *assetNamed(t, c, "View", "daily_revenue").MRN)
	assert.True(t, hasEdge(c, "mrn://asset/table/unity-catalog/shop.sales.orders", "mrn://asset/view/unity-catalog/shop.sales.daily_revenue", "FEEDS"),
		"a lineage endpoint Amundsen has no table node for is named the same way")
}

// Amundsen names a dashboard by its group and name, where plugins/powerbi names it by its Power BI id, so only the provider can agree with test/e2e/plugins/powerbi/expected.json (mrn://asset/dashboard/power-bi@${ZONE}/<id>).
func TestDiscover_PowerBIUsesThePowerBIPluginsProvider(t *testing.T) {
	c := discover(t, testConfig(), databricksGraph())

	dashboard := assetNamed(t, c, "Dashboard", "finance/revenue")
	assert.Equal(t, []string{"Power BI"}, dashboard.Providers)
	assert.Equal(t, "mrn://asset/dashboard/power-bi/finance-revenue", *dashboard.MRN)
}

// An asset an earlier release filed under the old provider is listed in PreviousMRNs, so the server moves it to the new MRN and keeps its id, history and edits instead of withdrawing it.
func TestDiscover_RenamedProvidersListTheMRNTheLastReleaseGave(t *testing.T) {
	c := discover(t, testConfig(), databricksGraph())

	assert.Contains(t, assetNamed(t, c, "Table", "customers").PreviousMRNs, "mrn://asset/table/databricks/shop.sales.customers")
	assert.Contains(t, assetNamed(t, c, "Dashboard", "finance/revenue").PreviousMRNs, "mrn://asset/dashboard/powerbi/finance-revenue")
	assert.Contains(t, assetNamed(t, c, "Chart", "Revenue by region").PreviousMRNs, "mrn://asset/chart/powerbi/finance-revenue.revenue-by-region")
}

func TestDiscover_UnchangedProvidersListNoOtherProvider(t *testing.T) {
	c := discover(t, testConfig(), seededGraph())

	for _, asset := range c.assets {
		for _, previous := range asset.PreviousMRNs {
			parsed, err := mrn.ParseMRN(previous)
			require.NoError(t, err)
			assert.Equal(t, strings.ReplaceAll(strings.ToLower(asset.Providers[0]), " ", "-"), parsed.Provider, previous)
		}
	}
}
