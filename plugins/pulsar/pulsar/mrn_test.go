package pulsar

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTopicMRN(t *testing.T) {
	cfg := &Config{}
	topic, _ := parseTopic("persistent://shop/orders/created")
	assert.Equal(t, "mrn://asset/topic/pulsar/shop.orders.created", topicMRN(cfg, topic))
	partition, _ := parseTopic("persistent://shop/orders/events-partition-1")
	cfg.Zone = "prod-eu"
	assert.Equal(t, "mrn://asset/topic/pulsar@prod-eu/shop.orders.events", topicMRN(cfg, partition))
	dotted, _ := parseTopic("shop/orders/orders.v1")
	assert.Equal(t, `mrn://asset/topic/pulsar@prod-eu/shop.orders."orders.v1"`, topicMRN(cfg, dotted))
}

// TestConnectorDatasets has one case per connector type connectorDatasets recognises.
func TestConnectorDatasets(t *testing.T) {
	enriched, _ := parseTopic("persistent://shop/orders/Enriched")
	refunds, _ := parseTopic("persistent://shop/orders/refunds")
	topics := []topicName{enriched, refunds}

	for _, tc := range []struct {
		name      string
		kind      string
		archive   string
		className string
		configs   map[string]any
		want      []string
	}{
		{"jdbc postgres sink, default schema", componentSink, "builtin://jdbc-postgres", "",
			map[string]any{"jdbcUrl": "jdbc:postgresql://pg.example.com/shop", "tableName": "orders"},
			[]string{"mrn://asset/table/postgresql@host=pg.example.com:5432/shop.public.orders"}},
		{"jdbc postgres sink by class, qualified table", componentSink, "", "org.apache.pulsar.io.jdbc.PostgresJdbcAutoSchemaSink",
			map[string]any{"jdbcUrl": "jdbc:postgresql://pg.example.com:6432/shop?currentSchema=sales", "tableName": "billing.orders"},
			[]string{"mrn://asset/table/postgresql@host=pg.example.com:6432/shop.billing.orders"}},
		{"jdbc mariadb sink", componentSink, "builtin://jdbc-mariadb", "",
			map[string]any{"jdbcUrl": "jdbc:mariadb://maria.example.com:3306/shop", "tableName": "orders"},
			[]string{"mrn://asset/table/mariadb@host=maria.example.com:3306/shop.orders"}},
		{"jdbc clickhouse sink", componentSink, "builtin://jdbc-clickhouse", "",
			map[string]any{"jdbcUrl": "jdbc:clickhouse://ch.example.com:8123/", "tableName": "orders"},
			[]string{"mrn://asset/table/clickhouse@host=ch.example.com:8123/default.orders"}},
		{"elasticsearch sink with index", componentSink, "builtin://elastic_search", "",
			map[string]any{"elasticSearchUrl": "https://es.example.com", "indexName": "orders"},
			[]string{"mrn://asset/table/elasticsearch@host=es.example.com:9200/orders"}},
		{"elasticsearch sink, index per topic", componentSink, "", "org.apache.pulsar.io.elasticsearch.ElasticSearchSink",
			map[string]any{"elasticSearchUrl": "http://es.example.com:9201"},
			[]string{"mrn://asset/table/elasticsearch@host=es.example.com:9201/enriched", "mrn://asset/table/elasticsearch@host=es.example.com:9201/refunds"}},
		{"kafka sink", componentSink, "builtin://kafka", "",
			map[string]any{"bootstrapServers": "Broker-1,broker-2:9093", "topic": "orders.v1"},
			[]string{"mrn://asset/topic/kafka@host=broker-1:9092/orders.v1"}},
		{"kafka source", componentSource, "", "org.apache.pulsar.io.kafka.KafkaStringSource",
			map[string]any{"bootstrapServers": "SASL_SSL://broker-1:9093", "topic": "legacy"},
			[]string{"mrn://asset/topic/kafka@host=broker-1:9093/legacy"}},
		{"mongo sink", componentSink, "builtin://mongo", "",
			map[string]any{"mongoUri": "mongodb://writer:pw@mongo.example.com/admin", "database": "shop", "collection": "orders"},
			[]string{"mrn://asset/collection/mongodb@host=mongo.example.com:27017/shop.orders"}},
		{"cassandra sink", componentSink, "builtin://cassandra", "",
			map[string]any{"roots": "cass-1.example.com,cass-2.example.com", "keyspace": "shop", "columnFamily": "orders"},
			[]string{"mrn://asset/table/cassandra@host=cass-1.example.com:9042/shop.orders"}},
		{"kinesis sink", componentSink, "builtin://kinesis", "",
			map[string]any{"awsKinesisStreamName": "orders", "awsRegion": "eu-west-1"},
			[]string{"mrn://asset/stream/kinesis/orders"}},
		{"cloud storage sink to s3", componentSink, "builtin://cloud-storage-sink", "",
			map[string]any{"provider": "s3v2", "bucket": "landing"},
			[]string{"mrn://asset/bucket/s3/landing"}},
		{"cloud storage sink to gcs", componentSink, "", "org.apache.pulsar.io.jcloud.sink.CloudStorageGenericRecordSink",
			map[string]any{"provider": "google-cloud-storage", "bucket": "landing"},
			[]string{"mrn://asset/bucket/gcs/landing"}},
		{"debezium postgres source", componentSource, "builtin://debezium-postgres", "",
			map[string]any{"database.hostname": "pg.example.com", "database.dbname": "shop", "table.include.list": "public.orders, public.customer.*"},
			[]string{"mrn://asset/table/postgresql@host=pg.example.com:5432/shop.public.orders"}},
		{"debezium mysql source", componentSource, "", "org.apache.pulsar.io.debezium.mysql.DebeziumMysqlSource",
			map[string]any{"database.hostname": "mysql.example.com", "database.port": "3307", "table.whitelist": "shop.orders"},
			[]string{"mrn://asset/table/mysql@host=mysql.example.com:3307/shop.orders"}},
		{"debezium sql server source", componentSource, "builtin://debezium-mssql", "",
			map[string]any{"database.hostname": "sql.example.com", "database.names": "shop", "table.include.list": "dbo.orders"},
			[]string{"mrn://asset/table/sql-server@host=sql.example.com:1433/shop.dbo.orders"}},
		{"debezium mongodb source", componentSource, "builtin://debezium-mongodb", "",
			map[string]any{"mongodb.hosts": "rs0/mongo.example.com:27017", "collection.include.list": "shop.orders"},
			[]string{"mrn://asset/collection/mongodb@host=mongo.example.com:27017/shop.orders"}},
		{"unknown connector", componentSink, "builtin://redis", "", map[string]any{"redisHosts": "redis:6379"}, nil},
		{"jdbc sink named as a source", componentSource, "builtin://jdbc-postgres", "",
			map[string]any{"jdbcUrl": "jdbc:postgresql://pg.example.com/shop", "tableName": "orders"}, nil},
		{"jdbc sink without a table", componentSink, "builtin://jdbc-postgres", "", map[string]any{"jdbcUrl": "jdbc:postgresql://pg.example.com/shop"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, d := range connectorDatasets(tc.kind, tc.archive, tc.className, tc.configs, topics) {
				got = append(got, d.MRN())
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
