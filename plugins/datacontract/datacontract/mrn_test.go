package datacontract

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolveMatchesNativePlugins checks, for every server type the plugin maps, that a contract dataset lands on the MRN the technology's own plugin gives the same object. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z, and the server describes the same object.
func TestResolveMatchesNativePlugins(t *testing.T) {
	cases := []struct {
		name         string
		server       server
		object       string
		physicalType string
		want         string
		lineageOnly  bool
	}{
		// plugins/postgresql: test/e2e/plugins/postgresql/expected.json
		{"postgres", server{Type: "postgres", Host: "pg", Database: "pgshop", Schema: "sales"}, "customers", "table", "mrn://asset/table/postgresql@z/pgshop.sales.customers", false},
		{"postgresql", server{Type: "postgresql", Host: "pg", Database: "pgshop", Schema: "inventory"}, "products", "", "mrn://asset/table/postgresql@z/pgshop.inventory.products", false},
		// plugins/mysql
		{"mysql", server{Type: "mysql", Host: "my", Database: "shop"}, "orders", "table", "mrn://asset/table/mysql@z/shop.orders", false},
		// plugins/mssql
		{"sqlserver", server{Type: "sqlserver", Host: "ms", Database: "shop", Schema: "sales"}, "orders", "table", "mrn://asset/table/sql-server@z/shop.sales.orders", false},
		// plugins/clickhouse, a view included
		{"clickhouse", server{Type: "clickhouse", Host: "ch", Port: float64(8123), Database: "shop"}, "orders", "", "mrn://asset/table/clickhouse@z/shop.orders", false},
		{"clickhouse view", server{Type: "clickhouse", Host: "ch", Database: "shop"}, "daily_revenue_mv", "view", "mrn://asset/view/clickhouse@z/shop.daily_revenue_mv", false},
		// plugins/redshift
		{"redshift", server{Type: "redshift", Database: "analytics", Schema: "public"}, "customers", "", "mrn://asset/table/redshift@z/analytics.public.customers", false},
		// plugins/snowflake: Snowflake folds unquoted names to upper case, and MRNs are lower case
		{"snowflake", server{Type: "snowflake", Account: "acme", Database: "ANALYTICS", Schema: "RAW"}, "CUSTOMERS", "TABLE", "mrn://asset/table/snowflake@z/analytics.raw.customers", false},
		// plugins/bigquery, a view included
		{"bigquery", server{Type: "bigquery", Project: "e2e-project", Dataset: "sales"}, "orders", "", "mrn://asset/table/bigquery@z/e2e-project.sales.orders", false},
		{"bigquery view", server{Type: "bigquery", Project: "e2e-project", Dataset: "sales"}, "big_orders", "view", "mrn://asset/view/bigquery@z/e2e-project.sales.big_orders", false},
		// plugins/databricks names tables under Unity Catalog
		{"databricks", server{Type: "databricks", Host: "https://dbc.cloud.databricks.com", Catalog: "shop", Schema: "sales"}, "customers", "", "mrn://asset/table/unity-catalog@z/shop.sales.customers", false},
		// plugins/trino and plugins/presto
		{"trino", server{Type: "trino", Host: "trino", Catalog: "lake", Schema: "shop"}, "customers", "", "mrn://asset/table/trino@z/lake.shop.customers", false},
		{"presto", server{Type: "presto", Host: "presto", Catalog: "memory", Schema: "shop"}, "customers", "", "mrn://asset/table/presto@z/memory.shop.customers", false},
		// plugins/athena and plugins/glue both name the table under Glue
		{"athena", server{Type: "athena", Catalog: "awsdatacatalog", Schema: "e2e_lake"}, "orders", "", "mrn://asset/table/glue@z/e2e_lake.orders", false},
		{"glue", server{Type: "glue", Account: "123456789012", Database: "e2e_lake"}, "orders", "", "mrn://asset/table/glue@z/e2e_lake.orders", false},
		// plugins/hive
		{"hive", server{Type: "hive", Host: "hive", Database: "shop"}, "customers", "", "mrn://asset/table/hive@z/shop.customers", false},
		// plugins/iceberg names a table by every level of its namespace
		{"iceberg", server{Type: "iceberg", Catalog: "lake", CatalogURL: "http://rest:8181", Namespace: "shop.archive"}, "old_orders", "", "mrn://asset/table/iceberg@z/shop.archive.old_orders", false},
		// plugins/dremio
		{"dremio", server{Type: "dremio", Host: "dremio", Port: float64(9047), Schema: "shop_pg.sales"}, "customers", "", "mrn://asset/table/dremio@z/shop_pg.sales.customers", false},
		// plugins/kafka keeps a dotted topic name whole
		{"kafka", server{Type: "kafka", Host: "broker:9092"}, "payments.v1", "", "mrn://asset/topic/kafka@z/payments.v1", false},
		// plugins/kinesis
		{"kinesis", server{Type: "kinesis"}, "e2e-clicks", "", "mrn://asset/stream/kinesis@z/e2e-clicks", false},
		// plugins/pubsub
		{"pubsub", server{Type: "pubsub", Project: "e2e-project"}, "orders", "", "mrn://asset/topic/googlepubsub@z/orders", false},
		// plugins/s3 catalogs the bucket
		{"s3", server{Type: "s3", Location: "s3://e2e-landing/orders/"}, "orders", "", "mrn://asset/bucket/s3@z/e2e-landing", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, reason := resolve(tc.server, tc.object, tc.physicalType, "z")
			require.True(t, ok, reason)
			assert.Equal(t, tc.want, got.MRN)
			assert.Equal(t, tc.lineageOnly, got.LineageOnly)
		})
	}
	// Every mapped type is covered above.
	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.server.Type] = true
	}
	for typ := range natives {
		assert.True(t, covered[typ], "no case for server type %s", typ)
	}
}

// TestResolveHostHints checks the host each server carries when no zone is configured, in the form the technology's plugin binds its zone to.
func TestResolveHostHints(t *testing.T) {
	cases := []struct {
		name   string
		server server
		want   string
	}{
		{"postgres with port", server{Type: "postgres", Host: "DB.internal", Port: float64(6432), Database: "shop", Schema: "sales"}, "mrn://asset/table/postgresql@host=db.internal:6432/shop.sales.orders"},
		{"postgres default port", server{Type: "postgres", Host: "db.internal", Database: "shop", Schema: "sales"}, "mrn://asset/table/postgresql@host=db.internal:5432/shop.sales.orders"},
		{"mysql default port", server{Type: "mysql", Host: "my", Database: "shop"}, "mrn://asset/table/mysql@host=my:3306/shop.orders"},
		{"trino without port", server{Type: "trino", Host: "trino", Catalog: "lake", Schema: "shop"}, "mrn://asset/table/trino@host=trino/lake.shop.orders"},
		{"snowflake account", server{Type: "snowflake", Account: "Acme-EU", Database: "a", Schema: "b"}, "mrn://asset/table/snowflake@host=acme-eu.snowflakecomputing.com:443/a.b.orders"},
		{"databricks url", server{Type: "databricks", Host: "https://dbc.cloud.databricks.com/", Catalog: "a", Schema: "b"}, "mrn://asset/table/unity-catalog@host=dbc.cloud.databricks.com:443/a.b.orders"},
		{"iceberg catalog url", server{Type: "iceberg", CatalogURL: "http://rest:8181/catalog", Namespace: "shop"}, "mrn://asset/table/iceberg@host=rest:8181/shop.orders"},
		{"kafka first broker", server{Type: "kafka", Host: "Broker1:9092, broker2:9092"}, "mrn://asset/topic/kafka@host=broker1:9092/orders"},
		{"bigquery has no host", server{Type: "bigquery", Project: "p", Dataset: "d"}, "mrn://asset/table/bigquery/p.d.orders"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, reason := resolve(tc.server, "orders", "", "")
			require.True(t, ok, reason)
			assert.Equal(t, tc.want, got.MRN)
		})
	}
}

func TestResolveUnmapped(t *testing.T) {
	_, ok, reason := resolve(server{Type: "teradata", Host: "td", Database: "x"}, "orders", "", "")
	assert.False(t, ok)
	assert.Contains(t, reason, `no plugin for "teradata" servers`)

	_, ok, reason = resolve(server{Type: "postgres", Host: "pg", Database: "shop"}, "orders", "", "")
	assert.False(t, ok)
	assert.Contains(t, reason, "gives no schema")

	_, ok, reason = resolve(server{Type: "s3", Location: "/local/path"}, "orders", "", "")
	assert.False(t, ok)
	assert.Contains(t, reason, "not an s3:// URL")
}
