package collibra

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPlaceNative_LandsOnTheNativePluginsMRNs checks, for each technology Collibra commonly describes, that an Edge-registered asset lands on the MRN the technology's own Marmot plugin gives the same object, so the two merge. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z, the zone connection_zones maps the system onto.
func TestPlaceNative_LandsOnTheNativePluginsMRNs(t *testing.T) {
	cases := []struct {
		name, technology, fullName string
		k                          kind
		want, wantType, provider   string
	}{
		// test/e2e/plugins/snowflake/expected.json
		{"snowflake table", "snowflake", "snowflake_prod>ANALYTICS>RAW>ORDERS", kindTable, "mrn://asset/table/snowflake@z/analytics.raw.orders", "Table", "Snowflake"},
		{"snowflake view", "Snowflake", "snowflake_prod>ANALYTICS>MART>BIG_ORDERS", kindView, "mrn://asset/view/snowflake@z/analytics.mart.big_orders", "View", "Snowflake"},
		{"snowflake schema", "snowflake", "snowflake_prod>ANALYTICS>RAW", kindSchema, "mrn://asset/schema/snowflake@z/analytics.raw", "Schema", "Snowflake"},
		{"snowflake database", "snowflake", "snowflake_prod>ANALYTICS", kindDatabase, "mrn://asset/database/snowflake@z/analytics", "Database", "Snowflake"},
		{"snowflake table without a system", "snowflake", "ANALYTICS>RAW>ORDERS", kindTable, "mrn://asset/table/snowflake@z/analytics.raw.orders", "Table", "Snowflake"},
		// test/e2e/plugins/postgresql/expected.json
		{"postgresql table", "postgresql", "pg_prod>pgshop>sales>customers", kindTable, "mrn://asset/table/postgresql@z/pgshop.sales.customers", "Table", "PostgreSQL"},
		{"postgres view", "postgres", "pg_prod>pgshop>sales>order_totals", kindView, "mrn://asset/view/postgresql@z/pgshop.sales.order_totals", "View", "PostgreSQL"},
		{"postgresql database", "postgresql", "pg_prod>pgshop", kindDatabase, "mrn://asset/database/postgresql@z/pgshop", "Database", "PostgreSQL"},
		// test/e2e/plugins/mysql/expected.json: MySQL has no level above the schema, which Edge repeats as the database
		{"mysql table", "mysql", "mysql_prod>shop>shop>customers", kindTable, "mrn://asset/table/mysql@z/shop.customers", "Table", "MySQL"},
		{"mysql schema", "mysql", "mysql_prod>shop>shop", kindSchema, "mrn://asset/database/mysql@z/shop", "Database", "MySQL"},
		// test/e2e/plugins/bigquery/expected.json: the project is the database level and the dataset the schema
		{"bigquery table", "bigquery", "bq>e2e-project>sales>customers", kindTable, "mrn://asset/table/bigquery@z/e2e-project.sales.customers", "Table", "BigQuery"},
		{"bigquery dataset", "bigquery", "bq>e2e-project>sales", kindSchema, "mrn://asset/dataset/bigquery@z/e2e-project.sales", "Dataset", "BigQuery"},
		// test/e2e/plugins/redshift/expected.json
		{"redshift table", "redshift", "rs>analytics>public>customers", kindTable, "mrn://asset/table/redshift@z/analytics.public.customers", "Table", "Redshift"},
		{"redshift database", "redshift", "rs>analytics", kindDatabase, "mrn://asset/database/redshift@z/analytics", "Database", "Redshift"},
		// test/e2e/plugins/mssql/expected.json
		{"sql server table", "mssql", "sqlsrv>shop>sales>orders", kindTable, "mrn://asset/table/sql-server@z/shop.sales.orders", "Table", "SQL Server"},
		// test/e2e/plugins/oracle/expected.json: Oracle groups tables by schema, which its plugin types Database
		{"oracle table", "oracle", "ora>freepdb1>shop>customers", kindTable, "mrn://asset/table/oracle@z/freepdb1.shop.customers", "Table", "Oracle"},
		{"oracle schema", "oracle", "ora>freepdb1>shop", kindSchema, "mrn://asset/database/oracle@z/freepdb1.shop", "Database", "Oracle"},
		// test/e2e/plugins/unitycatalog/expected.json
		{"databricks table", "databricks", "dbx>shop>sales>orders", kindTable, "mrn://asset/table/unity-catalog@z/shop.sales.orders", "Table", "Unity Catalog"},
		{"databricks catalog", "databricks", "dbx>shop", kindDatabase, "mrn://asset/catalog/unity-catalog@z/shop", "Catalog", "Unity Catalog"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := placeNative(tc.k, tc.fullName, tc.technology)
			require.True(t, ok)
			assert.False(t, p.skip)
			assert.True(t, p.native)
			assert.Equal(t, tc.want, p.mrn.WithZone("z").String())
			assert.Equal(t, tc.wantType, p.assetType)
			assert.Equal(t, tc.provider, p.provider)
		})
	}
}

// A level that a technology's own plugin catalogues no asset for, such as a PostgreSQL schema or a MySQL database, is not sent, so it cannot become a second asset beside the native ones.
func TestPlaceNative_SkipsLevelsTheNativePluginDoesNotCatalogue(t *testing.T) {
	for _, tc := range []struct {
		technology, fullName string
		k                    kind
	}{
		{"postgresql", "pg_prod>pgshop>sales", kindSchema},
		{"redshift", "rs>analytics>public", kindSchema},
		{"mysql", "mysql_prod>shop", kindDatabase},
		{"bigquery", "bq>e2e-project", kindDatabase},
	} {
		p, ok := placeNative(tc.k, tc.fullName, tc.technology)
		require.True(t, ok, tc.fullName)
		assert.True(t, p.skip, tc.fullName)
	}
}

// An unknown technology, or a full name without the levels a kind needs, is not native and stays under Collibra.
func TestPlaceNative_FallsBack(t *testing.T) {
	for _, tc := range []struct {
		technology, fullName string
		k                    kind
	}{
		{"", "snowflake_prod>ANALYTICS>RAW>ORDERS", kindTable},
		{"teradata-ish", "x>ANALYTICS>RAW>ORDERS", kindTable},
		{"snowflake", "RAW>ORDERS", kindTable},
		{"snowflake", "Revenue Dashboard", kindOther},
	} {
		_, ok := placeNative(tc.k, tc.fullName, tc.technology)
		assert.False(t, ok, tc.fullName)
	}
	p := placeOwn("Report", []string{"Data Office", "Reports"}, "Revenue Dashboard")
	assert.Equal(t, "mrn://asset/report/collibra/data-office.reports.revenue-dashboard", p.mrn.String())
	assert.False(t, p.native)
	assert.Equal(t, "Collibra", p.provider)
}

func TestSystemOf(t *testing.T) {
	assert.Equal(t, "snowflake_prod", systemOf(kindTable, "snowflake_prod>ANALYTICS>RAW>ORDERS"))
	assert.Equal(t, "snowflake_prod", systemOf(kindColumn, "snowflake_prod>ANALYTICS>RAW>ORDERS>ID"))
	assert.Equal(t, "snowflake_prod", systemOf(kindDatabase, "snowflake_prod>ANALYTICS"))
	assert.Equal(t, "", systemOf(kindTable, "ANALYTICS>RAW>ORDERS"))
	assert.Equal(t, "", systemOf(kindOther, "x>y"))
}
