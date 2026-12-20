package posthog

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// One case per source type, so a form changed in another plugin shows up here as one failing case.
func TestSourceTable(t *testing.T) {
	db := map[string]any{"host": "DB.example.com", "port": float64(6543), "database": "shop", "schema": "sales", "user": "posthog", "password": "secret"}
	for _, tc := range []struct {
		sourceType string
		inputs     map[string]any
		want       string
	}{
		{"Postgres", db, "mrn://asset/table/postgresql@host=db.example.com:6543/shop.sales.orders"},
		{"Postgres", map[string]any{"host": "pg", "database": "shop"}, "mrn://asset/table/postgresql@host=pg:5432/shop.public.orders"},
		{"MySQL", map[string]any{"host": "my", "port": "3307", "database": "shop"}, "mrn://asset/table/mysql@host=my:3307/shop.orders"},
		{"MSSQL", map[string]any{"host": "ms", "database": "shop"}, "mrn://asset/table/sql-server@host=ms:1433/shop.dbo.orders"},
		{"Redshift", map[string]any{"host": "rs", "database": "dev"}, "mrn://asset/table/redshift@host=rs:5439/dev.public.orders"},
		{"Snowflake", map[string]any{"account_id": "kelp", "database": "raw", "schema": "shop"}, "mrn://asset/table/snowflake/raw.shop.orders"},
		{"Postgres", map[string]any{"database": "shop"}, "mrn://asset/table/postgresql/shop.public.orders"},
	} {
		t.Run(tc.sourceType, func(t *testing.T) {
			a, ok := sourceTable(tc.sourceType, tc.inputs, "orders")
			assert.True(t, ok)
			assert.Equal(t, tc.want, a.MRN())
		})
	}
	for _, tc := range []struct {
		sourceType string
		inputs     map[string]any
	}{
		{"Stripe", map[string]any{"stripe_account_id": "acct_1"}},
		{"Hubspot", map[string]any{}},
		{"Postgres", map[string]any{"host": "pg"}},
		{"Snowflake", map[string]any{"database": "raw"}},
	} {
		_, ok := sourceTable(tc.sourceType, tc.inputs, "orders")
		assert.False(t, ok, "%s %v has no table Marmot can name", tc.sourceType, tc.inputs)
	}
	_, ok := sourceTable("Postgres", db, "")
	assert.False(t, ok)
}

func TestBucketFromURL(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want string
	}{
		{"https://kelp-raw.s3.eu-west-1.amazonaws.com/clicks/*.parquet", "mrn://asset/bucket/s3/kelp-raw"},
		{"https://kelp-raw.s3.amazonaws.com/clicks/*.parquet", "mrn://asset/bucket/s3/kelp-raw"},
		{"https://kelp-raw.s3-us-west-2.amazonaws.com/x.csv", "mrn://asset/bucket/s3/kelp-raw"},
		{"https://s3.eu-west-1.amazonaws.com/kelp-raw/clicks/*.parquet", "mrn://asset/bucket/s3/kelp-raw"},
		{"https://KELP-raw.S3.us-east-1.amazonaws.com/a", "mrn://asset/bucket/s3/kelp-raw"},
	} {
		a, ok := bucketFromURL(tc.url)
		if assert.True(t, ok, tc.url) {
			assert.Equal(t, tc.want, a.MRN())
		}
	}
	for _, u := range []string{
		"https://storage.googleapis.com/kelp/x.parquet",
		"https://acct.r2.cloudflarestorage.com/kelp/x.parquet",
		"http://kelp.s3.amazonaws.com/x",
		"https://s3.amazonaws.com/",
		"not a url",
	} {
		_, ok := bucketFromURL(u)
		assert.False(t, ok, u)
	}
}

func TestExportDestination(t *testing.T) {
	for _, tc := range []struct {
		destType string
		cfg      map[string]any
		want     string
	}{
		{"Snowflake", map[string]any{"database": "analytics", "schema": "posthog", "table_name": "events", "warehouse": "wh"}, "mrn://asset/table/snowflake/analytics.posthog.events"},
		{"Postgres", map[string]any{"database": "dw", "schema": "ph", "table_name": "events", "host": "PG", "port": float64(5433)}, "mrn://asset/table/postgresql@host=pg:5433/dw.ph.events"},
		{"Postgres", map[string]any{"database": "dw", "table_name": "events"}, "mrn://asset/table/postgresql/dw.public.events"},
		{"Redshift", map[string]any{"database": "dev", "schema": "ph", "table_name": "events", "host": "rs.example.com"}, "mrn://asset/table/redshift@host=rs.example.com:5439/dev.ph.events"},
		{"BigQuery", map[string]any{"project_id": "kelp-prod", "dataset_id": "posthog", "table_id": "events"}, "mrn://asset/table/bigquery/kelp-prod.posthog.events"},
		{"Databricks", map[string]any{"catalog": "main", "schema": "posthog", "table_name": "events", "http_path": "/sql"}, "mrn://asset/table/unity-catalog/main.posthog.events"},
		{"AwsS3", map[string]any{"bucket_name": "kelp-exports", "region": "eu-west-1", "prefix": "events/"}, "mrn://asset/bucket/s3/kelp-exports"},
	} {
		t.Run(tc.destType, func(t *testing.T) {
			a, ok := exportDestination(tc.destType, tc.cfg)
			assert.True(t, ok)
			assert.Equal(t, tc.want, a.MRN())
		})
	}
	for _, tc := range []struct {
		destType string
		cfg      map[string]any
	}{
		{"BigQuery", map[string]any{"dataset_id": "posthog", "table_id": "events"}},
		{"Snowflake", map[string]any{"database": "analytics", "schema": "posthog"}},
		{"S3Compatible", map[string]any{"bucket_name": "minio"}},
		{"AzureBlob", map[string]any{"container_name": "c"}},
		{"HTTP", map[string]any{"url": "https://hooks.example"}},
	} {
		_, ok := exportDestination(tc.destType, tc.cfg)
		assert.False(t, ok, tc.destType)
	}
}
