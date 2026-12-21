package kafkaconnect

import (
	"strings"
	"testing"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testDiscovery(zone string, servers string, connectorMap map[string]map[string]string) *discovery {
	cfg := &Config{BootstrapServers: servers, ConnectorMap: connectorMap}
	cfg.Zone = zone
	return &discovery{config: cfg}
}

func TestPipelineMRN_IsTheConnectorName(t *testing.T) {
	d := testDiscovery("", "", nil)
	assert.Equal(t, "mrn://asset/pipeline/kafka-connect/orders-file-source", d.config.AssetMRN("Pipeline", provider, "orders-file-source"))
}

func TestMRN_CarriesTheZone(t *testing.T) {
	d := testDiscovery("prod", "", nil)
	assert.Equal(t, "mrn://asset/pipeline/kafka-connect@prod/orders-file-source", d.config.AssetMRN("Pipeline", provider, "orders-file-source"))
}

func TestTaskMRN_IsTheConnectorNameAndTaskId(t *testing.T) {
	src := testDiscovery("", "", nil)
	asset := src.taskAsset("orders-file-source", taskStatus{ID: 0})

	assert.Equal(t, "mrn://asset/task/kafka-connect/orders-file-source.task-0", *asset.MRN)
	assert.Equal(t, "task-0", *asset.Name)
}

func TestTaskMRN_SameTaskIdInDifferentConnectorsDiffers(t *testing.T) {
	d := testDiscovery("", "", nil)
	a := d.taskAsset("a", taskStatus{ID: 0})
	b := d.taskAsset("b", taskStatus{ID: 0})
	assert.NotEqual(t, *a.MRN, *b.MRN)
}

func TestTaskMRN_ADottedConnectorNameChangesTheMRNSoTheOldOneIsKept(t *testing.T) {
	d := testDiscovery("", "", nil)
	asset := d.taskAsset("orders.v1", taskStatus{ID: 2})

	assert.Equal(t, `mrn://asset/task/kafka-connect/"orders.v1".task-2`, *asset.MRN)
	assert.Equal(t, []string{"mrn://asset/task/kafka-connect/orders.v1.task-2"}, asset.PreviousMRNs)
}

func TestTopicMRN_MatchesWhatTheKafkaPluginProduces(t *testing.T) {
	// The Kafka plugin names a topic by its name alone. This has to be byte-identical or a topic both plugins see becomes two assets.
	d := testDiscovery("", "", nil)
	assert.Equal(t, "mrn://asset/topic/kafka/orders-events", d.topicMRN("c", connectorConfig{}, "orders-events"))
	assert.Equal(t, mrn.Asset("Topic", "Kafka", "shop.public.orders").String(), d.topicMRN("c", connectorConfig{}, "shop.public.orders"))
}

func TestTopicMRN_TheConnectClustersBootstrapServersBecomeAHostHint(t *testing.T) {
	d := testDiscovery("", "Broker-1:9093,broker-2:9093", nil)
	assert.Equal(t, "mrn://asset/topic/kafka@host=broker-1:9093/orders", d.topicMRN("c", connectorConfig{}, "orders"))
}

func TestTopicMRN_TheConnectorsOwnBootstrapServersWin(t *testing.T) {
	d := testDiscovery("", "broker-1", nil)
	cfg := connectorConfig{"producer.override.bootstrap.servers": "other:9094"}
	assert.Equal(t, "mrn://asset/topic/kafka@host=other:9094/orders", d.topicMRN("c", cfg, "orders"))
}

func TestTopicMRN_ABootstrapServerWithoutAPortGetsTheDefault(t *testing.T) {
	d := testDiscovery("", "broker-1", nil)
	assert.Equal(t, "mrn://asset/topic/kafka@host=broker-1:9092/orders", d.topicMRN("c", connectorConfig{}, "orders"))
}

func TestConnectorMap_AnExplicitZoneBeatsTheHostHint(t *testing.T) {
	d := testDiscovery("", "broker-1:9092", map[string]map[string]string{"orders-sink": {"kafka": "prod-eu", "PostgreSQL": "warehouse"}})

	assert.Equal(t, "mrn://asset/topic/kafka@prod-eu/orders", d.topicMRN("orders-sink", connectorConfig{}, "orders"))
	assert.Equal(t, "mrn://asset/table/postgresql@warehouse/shop.public.orders",
		d.datasetMRN("orders-sink", dataset{Type: "Table", Provider: "PostgreSQL", Path: []string{"shop", "public", "orders"}, Host: "db:5432"}))
}

func TestConnectorMap_OnlyAppliesToTheNamedConnector(t *testing.T) {
	d := testDiscovery("", "", map[string]map[string]string{"orders-sink": {"PostgreSQL": "warehouse"}})

	assert.Equal(t, "mrn://asset/table/postgresql@host=db:5432/shop.public.orders",
		d.datasetMRN("other-sink", dataset{Type: "Table", Provider: "PostgreSQL", Path: []string{"shop", "public", "orders"}, Host: "db:5432"}))
}

func TestDatasetMRNs_MatchTheOwningPlugins(t *testing.T) {
	// Pinned to the naming table of each plugin the lineage points at.
	d := testDiscovery("", "", nil)
	cases := []struct {
		ds   dataset
		want string
	}{
		{table("PostgreSQL", "shop", "public", "orders"), "mrn://asset/table/postgresql/shop.public.orders"},
		{table("MySQL", "shop", "orders"), "mrn://asset/table/mysql/shop.orders"},
		{table("MariaDB", "shop", "orders"), "mrn://asset/table/mariadb/shop.orders"},
		{table("SQL Server", "shop", "dbo", "orders"), "mrn://asset/table/sql-server/shop.dbo.orders"},
		{table("Oracle", "ORCL", "SHOP", "ORDERS"), "mrn://asset/table/oracle/orcl.shop.orders"},
		{table("Snowflake", "SHOP", "RAW", "ORDERS"), "mrn://asset/table/snowflake/shop.raw.orders"},
		{table("Redshift", "dev", "public", "orders"), "mrn://asset/table/redshift/dev.public.orders"},
		{table("BigQuery", "acme", "raw", "orders"), "mrn://asset/table/bigquery/acme.raw.orders"},
		{table("Elasticsearch", "orders"), "mrn://asset/table/elasticsearch/orders"},
		{collection("", "shop", "orders"), "mrn://asset/collection/mongodb/shop.orders"},
		{dataset{Type: "Bucket", Provider: "S3", Path: []string{"data-lake"}}, "mrn://asset/bucket/s3/data-lake"},
		{dataset{Type: "Bucket", Provider: "GCS", Path: []string{"data-lake"}}, "mrn://asset/bucket/gcs/data-lake"},
		{dataset{Type: "Container", Provider: "AzureBlob", Path: []string{"raw"}}, "mrn://asset/container/azureblob/raw"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, d.datasetMRN("c", tc.ds))
	}
}

func TestEveryAsset_MRNIsKindedAndMatchesItsTypeAndProvider(t *testing.T) {
	result := discover(t, twoFileConnectors().with(brokenSinkFixture), nil)

	require.NotEmpty(t, result.Assets)
	for _, a := range result.Assets {
		require.NotNil(t, a.MRN)
		parsed, err := mrn.ParseMRN(*a.MRN)
		require.NoError(t, err)
		assert.False(t, parsed.Legacy, *a.MRN)
		assert.Equal(t, strings.ToLower(a.Type), parsed.Type)
		assert.Equal(t, strings.ReplaceAll(strings.ToLower(a.Providers[0]), " ", "-"), parsed.Provider)
	}
}

func TestEveryEdge_PointsAtAnAssetFromThisRunOrAnotherPluginsIdentity(t *testing.T) {
	result := discover(t, twoFileConnectors(), nil)

	created := make(map[string]struct{}, len(result.Assets))
	for _, a := range result.Assets {
		created[*a.MRN] = struct{}{}
	}
	for _, edge := range result.Lineage {
		assert.Contains(t, created, edge.Source)
		assert.Contains(t, created, edge.Target)
	}
}

// TestLineage_LandsOnTheNativePluginsMRNs runs each connector class's resolver on a config naming an object the native plugin's end-to-end fixture catalogues, and checks the edge lands on the MRN that plugin gives it, so lineage reaches the asset instead of a stub. Each want is copied from test/e2e/plugins/<name>/expected.json with ${ZONE} as z.
func TestLineage_LandsOnTheNativePluginsMRNs(t *testing.T) {
	cases := []struct {
		name, class string
		sink        bool
		cfg         connectorConfig
		topic       string
		want        string
	}{
		// test/e2e/plugins/postgresql/expected.json
		{"debezium postgres", "io.debezium.connector.postgresql.PostgresConnector", false,
			connectorConfig{"database.hostname": "pg", "database.dbname": "pgshop", "topic.prefix": "cdc", "table.include.list": "sales.customers"}, "", "mrn://asset/table/postgresql@z/pgshop.sales.customers"},
		{"jdbc source postgres", "io.confluent.connect.jdbc.JdbcSourceConnector", false,
			connectorConfig{"connection.url": "jdbc:postgresql://pg:5432/pgshop", "table.whitelist": "inventory.products"}, "", "mrn://asset/table/postgresql@z/pgshop.inventory.products"},
		// test/e2e/plugins/mysql/expected.json
		{"debezium mysql", "io.debezium.connector.mysql.MySqlConnector", false,
			connectorConfig{"database.hostname": "mysql", "topic.prefix": "cdc", "table.include.list": "shop.orders"}, "", "mrn://asset/table/mysql@z/shop.orders"},
		{"jdbc sink mysql", "io.confluent.connect.jdbc.JdbcSinkConnector", true,
			connectorConfig{"connection.url": "jdbc:mysql://mysql:3306/shop"}, "customers", "mrn://asset/table/mysql@z/shop.customers"},
		// test/e2e/plugins/mariadb/expected.json
		{"jdbc sink mariadb", "io.confluent.connect.jdbc.JdbcSinkConnector", true,
			connectorConfig{"connection.url": "jdbc:mariadb://mariadb:3306/shop"}, "order_items", "mrn://asset/table/mariadb@z/shop.order_items"},
		// test/e2e/plugins/mssql/expected.json
		{"debezium sql server", "io.debezium.connector.sqlserver.SqlServerConnector", false,
			connectorConfig{"database.hostname": "mssql", "database.names": "shop", "topic.prefix": "cdc", "table.include.list": "sales.orders"}, "", "mrn://asset/table/sql-server@z/shop.sales.orders"},
		{"jdbc sink sql server", "io.confluent.connect.jdbc.JdbcSinkConnector", true,
			connectorConfig{"connection.url": "jdbc:sqlserver://mssql:1433;databaseName=shop"}, "customers", "mrn://asset/table/sql-server@z/shop.dbo.customers"},
		// test/e2e/plugins/oracle/expected.json
		{"debezium oracle", "io.debezium.connector.oracle.OracleConnector", false,
			connectorConfig{"database.hostname": "oracle", "database.dbname": "FREE", "database.pdb.name": "FREEPDB1", "topic.prefix": "cdc", "table.include.list": "SHOP.ORDERS"}, "", "mrn://asset/table/oracle@z/freepdb1.shop.orders"},
		// test/e2e/plugins/mongodb/expected.json
		{"debezium mongodb", "io.debezium.connector.mongodb.MongoDbConnector", false,
			connectorConfig{"mongodb.connection.string": "mongodb://mongo:27017", "topic.prefix": "cdc", "collection.include.list": "shop.customers"}, "", "mrn://asset/collection/mongodb@z/shop.customers"},
		{"mongodb sink", "com.mongodb.kafka.connect.MongoSinkConnector", true,
			connectorConfig{"connection.uri": "mongodb://mongo:27017", "database": "inventory", "collection": "stock"}, "stock", "mrn://asset/collection/mongodb@z/inventory.stock"},
		// test/e2e/plugins/redshift/expected.json
		{"jdbc source redshift", "io.confluent.connect.jdbc.JdbcSourceConnector", false,
			connectorConfig{"connection.url": "jdbc:redshift://cluster:5439/analytics", "table.whitelist": "orders"}, "", "mrn://asset/table/redshift@z/analytics.public.orders"},
		// test/e2e/plugins/s3/expected.json
		{"s3 sink", "io.confluent.connect.s3.S3SinkConnector", true,
			connectorConfig{"s3.bucket.name": "e2e-landing"}, "orders", "mrn://asset/bucket/s3@z/e2e-landing"},
		// test/e2e/plugins/gcs/expected.json
		{"gcs sink", "io.confluent.connect.gcs.GcsSinkConnector", true,
			connectorConfig{"gcs.bucket.name": "e2e-raw"}, "orders", "mrn://asset/bucket/gcs@z/e2e-raw"},
		// test/e2e/plugins/azureblob/expected.json
		{"azure blob sink", "io.confluent.connect.azure.blob.AzureBlobStorageSinkConnector", true,
			connectorConfig{"azblob.container.name": "landing"}, "orders", "mrn://asset/container/azureblob@z/landing"},
		// test/e2e/plugins/snowflake/expected.json
		{"snowflake sink", "com.snowflake.kafka.connector.SnowflakeSinkConnector", true,
			connectorConfig{"snowflake.database.name": "ANALYTICS", "snowflake.schema.name": "RAW", "snowflake.topic2table.map": "orders-v1:ORDERS"}, "orders-v1", "mrn://asset/table/snowflake@z/analytics.raw.orders"},
		// test/e2e/plugins/bigquery/expected.json
		{"bigquery sink", "com.wepay.kafka.connect.bigquery.BigQuerySinkConnector", true,
			connectorConfig{"project": "e2e-project", "defaultDataset": "sales"}, "orders", "mrn://asset/table/bigquery@z/e2e-project.sales.orders"},
		// test/e2e/plugins/elasticsearch/expected.json
		{"elasticsearch sink", "io.confluent.connect.elasticsearch.ElasticsearchSinkConnector", true,
			connectorConfig{"connection.url": "http://es:9200"}, "products", "mrn://asset/table/elasticsearch@z/products"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := mustResolve(t, tc.class)
			var got []dataset
			if tc.sink {
				got = r.targets(tc.cfg, []string{tc.topic})
			} else {
				got = r.sources(tc.cfg)
			}
			require.Len(t, got, 1)
			ds := got[0]
			assert.Equal(t, tc.want, mrn.Asset(ds.Type, ds.Provider, ds.Path...).WithZone("z").String())
			// With the zone mapped in connector_map the plugin builds the same MRN itself.
			d := testDiscovery("", "", map[string]map[string]string{"c": {ds.Provider: "z"}})
			assert.Equal(t, tc.want, d.datasetMRN("c", ds))
		})
	}
}
