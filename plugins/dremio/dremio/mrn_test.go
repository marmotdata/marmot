package dremio

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// One case per source type, so a form changed in a native plugin shows up here as one failing case.
func TestNativeTable(t *testing.T) {
	for _, tc := range []struct {
		sourceType string
		cfg        map[string]any
		rel        []string
		want       string
	}{
		{"POSTGRES", map[string]any{"hostname": "PG.example.com", "port": "6543", "databaseName": "shop"}, []string{"sales", "orders"}, "mrn://asset/table/postgresql@host=pg.example.com:6543/shop.sales.orders"},
		{"MYSQL", map[string]any{"hostname": "my", "port": json.Number("3307")}, []string{"shop", "orders"}, "mrn://asset/table/mysql@host=my:3307/shop.orders"},
		{"MSSQL", map[string]any{"hostname": "mssql"}, []string{"shop", "dbo", "orders"}, "mrn://asset/table/sql-server@host=mssql:1433/shop.dbo.orders"},
		{"ORACLE", map[string]any{"hostname": "ora", "instance": "ORCLPDB1"}, []string{"SALES", "ORDERS"}, "mrn://asset/table/oracle@host=ora:1521/orclpdb1.sales.orders"},
		{"REDSHIFT", map[string]any{"connectionString": "jdbc:redshift://RS.example.com:5439/dev?ssl=true"}, []string{"public", "orders"}, "mrn://asset/table/redshift@host=rs.example.com:5439/dev.public.orders"},
		{"SNOWFLAKE", map[string]any{"hostname": "kelp.snowflakecomputing.com", "database": "ANALYTICS"}, []string{"MARTS", "ORDERS"}, "mrn://asset/table/snowflake/analytics.marts.orders"},
		{"HIVE3", map[string]any{"hostname": "metastore", "port": "9083"}, []string{"lake", "orders"}, "mrn://asset/table/hive@host=metastore:9083/lake.orders"},
		{"HIVE", map[string]any{"hostname": "metastore"}, []string{"lake", "orders"}, "mrn://asset/table/hive@host=metastore:9083/lake.orders"},
		{"AWSGLUE", map[string]any{"regionNameSelection": "eu-west-1"}, []string{"lake", "orders"}, "mrn://asset/table/glue/lake.orders"},
		{"NESSIE", map[string]any{"nessieEndpoint": "http://nessie:19120/api/v2"}, []string{"sales", "raw", "orders"}, "mrn://asset/table/iceberg@host=nessie:19120/sales.raw.orders"},
		{"RESTCATALOG", map[string]any{"restEndpointUri": "https://polaris.example.com/api/catalog"}, []string{"sales", "orders"}, "mrn://asset/table/iceberg@host=polaris.example.com:443/sales.orders"},
		{"UNITY", map[string]any{"unityCatalog": "main"}, []string{"sales", "orders"}, "mrn://asset/table/unity-catalog/main.sales.orders"},
		{"S3", map[string]any{}, []string{"kelp-landing", "orders", "2026.parquet"}, "mrn://asset/bucket/s3/kelp-landing"},
		{"GCS", map[string]any{}, []string{"kelp-landing", "orders"}, "mrn://asset/bucket/gcs/kelp-landing"},
		{"AZURE_STORAGE", map[string]any{"accountName": "kelp"}, []string{"landing", "orders"}, "mrn://asset/container/azureblob/landing"},
		{"ELASTIC", map[string]any{"hostList": []any{map[string]any{"hostname": "es", "port": json.Number("9200")}}}, []string{"orders", "_doc"}, "mrn://asset/table/elasticsearch@host=es:9200/orders"},
		{"MONGO", map[string]any{"hostList": []any{map[string]any{"hostname": "mongo"}}}, []string{"shop", "orders"}, "mrn://asset/collection/mongodb@host=mongo:27017/shop.orders"},
	} {
		t.Run(tc.sourceType, func(t *testing.T) {
			a, ok := nativeTable(tc.sourceType, tc.cfg, tc.rel)
			assert.True(t, ok)
			assert.Equal(t, tc.want, nativeMRN(a, ""))
		})
	}
}

func TestNativeTableRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		sourceType string
		cfg        map[string]any
		rel        []string
	}{
		"unknown type":              {"NAS", map[string]any{"path": "/data"}, []string{"orders.csv"}},
		"postgres without database": {"POSTGRES", map[string]any{"hostname": "pg"}, []string{"sales", "orders"}},
		"postgres wrong depth":      {"POSTGRES", map[string]any{"databaseName": "shop"}, []string{"orders"}},
		"snowflake no database":     {"SNOWFLAKE", map[string]any{}, []string{"MARTS", "ORDERS"}},
		"iceberg table only":        {"NESSIE", map[string]any{}, []string{"orders"}},
		"empty path":                {"S3", map[string]any{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, ok := nativeTable(tc.sourceType, tc.cfg, tc.rel)
			assert.False(t, ok)
		})
	}
}

func TestNativeMRNZoneWinsOverHost(t *testing.T) {
	a, _ := nativeTable("POSTGRES", map[string]any{"hostname": "pg", "databaseName": "shop"}, []string{"sales", "orders"})
	assert.Equal(t, "mrn://asset/table/postgresql@prod-pg/shop.sales.orders", nativeMRN(a, "prod-pg"))
	g, _ := nativeTable("AWSGLUE", nil, []string{"lake", "orders"})
	assert.Equal(t, "mrn://asset/table/glue@lake-prod/lake.orders", nativeMRN(g, "lake-prod"))
}

func TestSourceConfigMetadataDropsCredentials(t *testing.T) {
	got := sourceConfigMetadata(map[string]any{
		"hostname": "pg", "port": "5432", "databaseName": "shop", "username": "shop", "password": "$DREMIO_EXISTING_VALUE$",
		"accessKey": "AKIA", "accessSecret": "x", "rootPath": "$DREMIO_EXISTING_VALUE$",
		"connectionString": "jdbc:redshift://rs:5439/dev;password=hunter2",
		"hostList":         []any{map[string]any{"hostname": "es1", "port": json.Number("9200")}},
	})
	assert.Equal(t, map[string]any{"hostname": "pg", "port": "5432", "databaseName": "shop", "host": "rs:5439", "database": "dev", "hosts": []any{"es1:9200"}}, got)
}
