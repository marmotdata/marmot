package risingwave

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One case per connector, so a form changed in another plugin shows up here as one failing case. Each MRN is the form that plugin gives the object.
func TestConnectorDataset(t *testing.T) {
	for _, tc := range []struct {
		name      string
		connector string
		props     map[string]string
		want      string
	}{
		{"kafka topic, broker without port", "kafka", map[string]string{"topic": "orders", "properties.bootstrap.server": "Kafka-1"}, "mrn://asset/topic/kafka@host=kafka-1:9092/orders"},
		{"kafka topic, first of several brokers", "KAFKA", map[string]string{"topic": "orders", "properties.bootstrap.server": "k1:9093,k2:9093"}, "mrn://asset/topic/kafka@host=k1:9093/orders"},
		{"postgres sink", "postgres", map[string]string{"host": "pg", "database": "warehouse", "schema": "marts", "table": "totals"}, "mrn://asset/table/postgresql@host=pg:5432/warehouse.marts.totals"},
		{"postgres sink, default schema", "postgres", map[string]string{"host": "pg", "port": "6543", "database": "warehouse", "table": "totals"}, "mrn://asset/table/postgresql@host=pg:6543/warehouse.public.totals"},
		{"postgres-cdc source", "postgres-cdc", map[string]string{"hostname": "pg", "database.name": "shop", "schema.name": "sales", "table.name": "orders"}, "mrn://asset/table/postgresql@host=pg:5432/shop.sales.orders"},
		{"mysql-cdc source", "mysql-cdc", map[string]string{"hostname": "my", "port": "3307", "database.name": "shop", "table.name": "orders"}, "mrn://asset/table/mysql@host=my:3307/shop.orders"},
		{"jdbc postgresql sink", "jdbc", map[string]string{"jdbc.url": "jdbc:postgresql://pg:5432/warehouse?user=u&password=p", "schema.name": "marts", "table.name": "totals"}, "mrn://asset/table/postgresql@host=pg:5432/warehouse.marts.totals"},
		{"jdbc mysql sink", "jdbc", map[string]string{"jdbc.url": "jdbc:mysql://my/shop?user=u&password=p", "table.name": "totals"}, "mrn://asset/table/mysql@host=my:3306/shop.totals"},
		{"iceberg rest sink", "iceberg", map[string]string{"catalog.type": "rest", "catalog.uri": "http://polaris:8181/api/catalog", "database.name": "lake.sales", "table.name": "orders"}, "mrn://asset/table/iceberg@host=polaris:8181/lake.sales.orders"},
		{"iceberg storage catalog sink", "iceberg", map[string]string{"catalog.type": "storage", "warehouse.path": "s3://lake/wh", "database.name": "sales", "table.name": "orders"}, "mrn://asset/table/iceberg/sales.orders"},
		{"s3 sink", "s3", map[string]string{"s3.bucket_name": "exports"}, "mrn://asset/bucket/s3/exports"},
		{"snowflake sink writes its stage bucket", "snowflake", map[string]string{"s3.bucket_name": "snow-stage"}, "mrn://asset/bucket/s3/snow-stage"},
		{"snowflake_v2 sink", "snowflake_v2", map[string]string{"database": "analytics", "schema": "marts", "table.name": "totals"}, "mrn://asset/table/snowflake/analytics.marts.totals"},
		{"elasticsearch sink", "elasticsearch", map[string]string{"url": "http://es:9200", "index": "orders"}, "mrn://asset/table/elasticsearch@host=es:9200/orders"},
		{"elasticsearch sink over https without port", "elasticsearch", map[string]string{"url": "https://es.example.com", "index": "orders"}, "mrn://asset/table/elasticsearch@host=es.example.com:443/orders"},
		{"opensearch sink", "opensearch", map[string]string{"url": "http://os:9200", "index": "orders"}, "mrn://asset/table/opensearch@host=os:9200/orders"},
		{"clickhouse sink", "clickhouse", map[string]string{"clickhouse.url": "http://ch", "clickhouse.database": "default", "clickhouse.table": "totals"}, "mrn://asset/table/clickhouse@host=ch:8123/default.totals"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := connectorDataset(tc.connector, tc.props)
			require.True(t, ok)
			assert.Equal(t, tc.want, datasetMRN(d, nil))
		})
	}
}

func TestConnectorDatasetNamesNothingWithoutATarget(t *testing.T) {
	for _, tc := range []struct {
		connector string
		props     map[string]string
	}{
		{"blackhole", nil},
		{"datagen", map[string]string{"fields.a.kind": "sequence"}},
		{"kafka", map[string]string{"properties.bootstrap.server": "k:9092"}},
		{"elasticsearch", map[string]string{"url": "http://es:9200", "index_column": "idx"}},
		{"snowflake", map[string]string{"snowflake.database": "x"}},
		{"jdbc", map[string]string{"jdbc.url": "jdbc:sqlserver://h;databaseName=d", "table.name": "t"}},
		{"postgres-cdc", map[string]string{"hostname": "pg", "database.name": "shop"}},
	} {
		_, ok := connectorDataset(tc.connector, tc.props)
		assert.False(t, ok, tc.connector)
	}
}

func TestDatasetMRNZones(t *testing.T) {
	topic, _ := connectorDataset("kafka", map[string]string{"topic": "orders", "properties.bootstrap.server": "kafka-1:9092"})
	snow, _ := connectorDataset("snowflake_v2", map[string]string{"database": "a", "schema": "b", "table.name": "c"})
	zones := map[string]string{"Kafka-1:9092": "prod", "snowflake": "snow"}
	assert.Equal(t, "mrn://asset/topic/kafka@prod/orders", datasetMRN(topic, zones), "a host maps to its zone")
	assert.Equal(t, "mrn://asset/table/snowflake@snow/a.b.c", datasetMRN(snow, zones), "a hostless system maps by provider")
	assert.Equal(t, "mrn://asset/topic/kafka@host=kafka-1:9092/orders", datasetMRN(topic, map[string]string{"other:9092": "x"}))
}

func TestParsePropertiesKeepsPlainValuesOnly(t *testing.T) {
	props, err := parseProperties(`{"connector": {"type": "plaintext", "value": "postgres"}, "password": {"type": "secret", "value": "pg_pass"}}`)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"connector": "postgres"}, props)

	props, err = parseProperties("null")
	require.NoError(t, err)
	assert.Empty(t, props)
}

// RisingWave stores passwords and keys in plain text among a connector's properties, so only properties known to be safe are recorded, and URLs lose their credentials.
func TestPublicViewDropsCredentials(t *testing.T) {
	got := publicView(map[string]string{
		"connector": "jdbc", "jdbc.url": "jdbc:postgresql://u:p@pg:5432/warehouse?user=u&password=p", "table.name": "t",
		"password": "pg", "user": "postgres", "s3.credentials.secret": "s", "private_key_pem": "k",
		"clickhouse.url": "http://admin:pw@ch:8123?x=1", "url": "::not a url",
	})
	assert.Equal(t, map[string]any{
		"connector": "jdbc", "jdbc.url": "jdbc:postgresql://pg:5432/warehouse", "table.name": "t", "clickhouse.url": "http://ch:8123",
	}, got)
}
