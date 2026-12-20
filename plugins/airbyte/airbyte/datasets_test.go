package airbyte

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each destination type's MRN, against the form the owning plugin writes (see datasets.go). The stream is public.orders with prefix shop_ and the destination's own default namespace.
func TestDestinationDataset(t *testing.T) {
	rule := namespaceRule{Definition: "destination", Prefix: "shop_"}
	ref := streamRef{Namespace: "public", Name: "orders"}
	cases := []struct {
		destinationType string
		cfg             configMap
		want            string
	}{
		{"postgres", configMap{"host": "PG.example.com", "port": float64(5433), "database": "dw", "schema": "raw"}, "mrn://asset/table/postgresql@host=pg.example.com:5433/dw.raw.shop_orders"},
		{"redshift", configMap{"host": "rs.example.com", "database": "dw"}, "mrn://asset/table/redshift@host=rs.example.com:5439/dw.public.shop_orders"},
		{"mssql", configMap{"host": "sql.example.com", "database": "dw", "schema": "dbo"}, "mrn://asset/table/sql-server@host=sql.example.com:1433/dw.dbo.shop_orders"},
		{"mssql-v2", configMap{"host": "sql.example.com", "port": float64(1444), "database": "dw", "schema": "dbo"}, "mrn://asset/table/sql-server@host=sql.example.com:1444/dw.dbo.shop_orders"},
		{"mysql", configMap{"host": "my.example.com", "database": "dw"}, "mrn://asset/table/mysql@host=my.example.com:3306/dw.shop_orders"},
		{"clickhouse", configMap{"host": "ch.example.com", "port": "8443", "database": "dw"}, "mrn://asset/table/clickhouse@host=ch.example.com:8443/dw.shop_orders"},
		{"snowflake", configMap{"host": "acme.snowflakecomputing.com", "database": "analytics", "schema": "raw"}, "mrn://asset/table/snowflake/analytics.raw.shop_orders"},
		{"bigquery", configMap{"project_id": "kelp-prod", "dataset_id": "raw"}, "mrn://asset/table/bigquery/kelp-prod.raw.shop_orders"},
		{"databricks", configMap{"database": "main", "schema": "raw"}, "mrn://asset/table/unity-catalog/main.raw.shop_orders"},
		{"databricks", configMap{"database": "main"}, "mrn://asset/table/unity-catalog/main.default.shop_orders"},
		{"s3", configMap{"s3_bucket_name": "kelp-landing", "s3_bucket_path": "airbyte"}, "mrn://asset/bucket/s3/kelp-landing"},
		{"gcs", configMap{"gcs_bucket_name": "kelp-landing"}, "mrn://asset/bucket/gcs/kelp-landing"},
		{"azure-blob-storage", configMap{"azure_blob_storage_container_name": "landing"}, "mrn://asset/container/azureblob/landing"},
	}
	for _, tc := range cases {
		t.Run(tc.destinationType, func(t *testing.T) {
			got, ok := destinationDataset(tc.destinationType, tc.cfg, rule, ref)
			require.True(t, ok)
			assert.Equal(t, tc.want, got.MRN())
		})
	}
}

// Snowflake gets the names as Snowflake stores unquoted identifiers, in upper case; the MRN lowercases them, so the path is checked directly.
func TestDestinationDatasetSnowflakeCase(t *testing.T) {
	got, ok := destinationDataset("snowflake", configMap{"database": "analytics", "schema": "raw"}, namespaceRule{Definition: "destination"}, streamRef{Name: "order-items"})
	require.True(t, ok)
	assert.Equal(t, []string{"ANALYTICS", "RAW", "ORDER_ITEMS"}, got.Path)
	assert.Equal(t, "TOTAL_GBP", got.column("total-gbp"))
}

func TestDestinationDatasetUnmapped(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  string
		cfg  configMap
	}{
		{"unknown type", "google-sheets", configMap{}},
		{"no database", "postgres", configMap{"host": "pg"}},
		{"no dataset", "bigquery", configMap{"project_id": "p"}},
		{"no bucket", "s3", configMap{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := destinationDataset(tc.typ, tc.cfg, namespaceRule{}, streamRef{Name: "orders"})
			assert.False(t, ok)
		})
	}
}

func TestNamespaceRule(t *testing.T) {
	assert.Equal(t, "raw", namespaceRule{Definition: "destination"}.resolve("public", "raw"))
	assert.Equal(t, "raw", namespaceRule{}.resolve("public", "raw"))
	assert.Equal(t, "public", namespaceRule{Definition: "source"}.resolve("public", "raw"))
	assert.Equal(t, "raw", namespaceRule{Definition: "source"}.resolve("", "raw"))
	assert.Equal(t, "shop_public", namespaceRule{Definition: "custom_format", Format: "shop_${SOURCE_NAMESPACE}"}.resolve("public", "raw"))
	assert.Equal(t, "raw", namespaceRule{Definition: "custom_format"}.resolve("public", "raw"))
}

func TestSourceDataset(t *testing.T) {
	ref := streamRef{Namespace: "public", Name: "orders"}
	cases := []struct {
		sourceType string
		cfg        configMap
		ref        streamRef
		want       string
	}{
		{"postgres", configMap{"host": "shop-db", "port": float64(5432), "database": "shop"}, ref, "mrn://asset/table/postgresql@host=shop-db:5432/shop.public.orders"},
		{"mysql", configMap{"host": "my", "database": "shop"}, streamRef{Namespace: "shop", Name: "orders"}, "mrn://asset/table/mysql@host=my:3306/shop.orders"},
		{"mssql", configMap{"host": "sql", "database": "shop"}, streamRef{Namespace: "dbo", Name: "orders"}, "mrn://asset/table/sql-server@host=sql:1433/shop.dbo.orders"},
		{"clickhouse", configMap{"host": "ch", "database": "shop"}, streamRef{Name: "orders"}, "mrn://asset/table/clickhouse@host=ch:8123/shop.orders"},
		{"snowflake", configMap{"database": "SHOP"}, streamRef{Namespace: "PUBLIC", Name: "ORDERS"}, "mrn://asset/table/snowflake/shop.public.orders"},
		{"bigquery", configMap{"project_id": "kelp-prod"}, streamRef{Namespace: "sales", Name: "orders"}, "mrn://asset/table/bigquery/kelp-prod.sales.orders"},
		{"mongodb-v2", configMap{"database_config": map[string]any{"database": "shop"}}, streamRef{Name: "orders"}, "mrn://asset/collection/mongodb/shop.orders"},
		{"s3", configMap{"bucket": "kelp-landing"}, streamRef{Name: "orders"}, "mrn://asset/bucket/s3/kelp-landing"},
		{"gcs", configMap{"bucket": "kelp-landing"}, streamRef{Name: "orders"}, "mrn://asset/bucket/gcs/kelp-landing"},
	}
	for _, tc := range cases {
		t.Run(tc.sourceType, func(t *testing.T) {
			got, ok := sourceDataset(tc.sourceType, tc.cfg, tc.ref)
			require.True(t, ok)
			assert.Equal(t, tc.want, got.MRN())
		})
	}
	_, ok := sourceDataset("stripe", configMap{}, ref)
	assert.False(t, ok, "a SaaS source has no catalogued table")
	_, ok = sourceDataset("postgres", configMap{"database": "shop"}, streamRef{Name: "orders"})
	assert.False(t, ok, "a Postgres stream without a schema cannot be named")
}

func TestIdentifier(t *testing.T) {
	assert.Equal(t, "order_items", identifier("order-items"))
	assert.Equal(t, "cafe_menu", identifier("café menu"))
	assert.Equal(t, "a_b", identifier("a.b"))
}
