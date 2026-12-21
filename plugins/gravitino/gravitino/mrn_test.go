package gravitino

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiscover_LandsOnTheNativePluginsMRNs checks, for every catalog provider with a native Marmot plugin, that the objects of a Gravitino catalog land on the MRN that plugin gives the same object, so the two merge. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z, the zone catalog_zones maps the catalog onto.
func TestDiscover_LandsOnTheNativePluginsMRNs(t *testing.T) {
	cases := []struct {
		name       string
		provider   string
		props      map[string]string
		schema     string
		table      string
		wantTable  string
		wantSchema string
	}{
		// test/e2e/plugins/postgresql/expected.json; PostgreSQL has a database level above the schema, which Marmot catalogues as the Database asset, so the schema stays under Gravitino
		{"postgresql", "jdbc-postgresql", map[string]string{"jdbc-url": "jdbc:postgresql://pg:5432/other", "jdbc-database": "pgshop"}, "inventory", "products",
			"mrn://asset/table/postgresql@z/pgshop.inventory.products", "mrn://asset/schema/gravitino/lake.cat.inventory"},
		{"postgresql database from the jdbc-url", "jdbc-postgresql", map[string]string{"jdbc-url": "jdbc:postgresql://pg:5432/pgshop?sslmode=disable"}, "sales", "customers",
			"mrn://asset/table/postgresql@z/pgshop.sales.customers", "mrn://asset/schema/gravitino/lake.cat.sales"},
		// test/e2e/plugins/mysql/expected.json
		{"mysql", "jdbc-mysql", map[string]string{"jdbc-url": "jdbc:mysql://mysql:3306"}, "shop", "customers",
			"mrn://asset/table/mysql@z/shop.customers", "mrn://asset/database/mysql@z/shop"},
		// test/e2e/plugins/hive/expected.json
		{"hive", "hive", map[string]string{"metastore.uris": "thrift://hms:9083"}, "shop", "orders",
			"mrn://asset/table/hive@z/shop.orders", "mrn://asset/database/hive@z/shop"},
		// test/e2e/plugins/iceberg/expected.json
		{"iceberg", "lakehouse-iceberg", map[string]string{"catalog-backend": "rest", "uri": "http://rest:8181"}, "shop", "orders",
			"mrn://asset/table/iceberg@z/shop.orders", "mrn://asset/namespace/iceberg@z/shop"},
		// test/e2e/plugins/doris/expected.json
		{"doris", "jdbc-doris", map[string]string{"jdbc-url": "jdbc:mysql://fe:9030"}, "shop", "orders",
			"mrn://asset/table/doris@z/shop.orders", "mrn://asset/database/doris@z/shop"},
		// test/e2e/plugins/starrocks/expected.json
		{"starrocks", "jdbc-starrocks", map[string]string{"jdbc-url": "jdbc:mysql://fe:9030"}, "shop", "customers",
			"mrn://asset/table/starrocks@z/shop.customers", "mrn://asset/database/starrocks@z/shop"},
		// test/e2e/plugins/glue/expected.json
		{"glue", "glue", nil, "e2e_lake", "orders",
			"mrn://asset/table/glue@z/e2e_lake.orders", "mrn://asset/database/glue@z/e2e_lake"},
		// No native plugin: everything stays under Gravitino, named from the metalake down.
		{"paimon", "lakehouse-paimon", nil, "shop", "orders",
			"mrn://asset/table/gravitino/lake.cat.shop.orders", "mrn://asset/schema/gravitino/lake.cat.shop"},
		// A PostgreSQL catalog that names no database cannot build the native MRN, so it is not guessed.
		{"postgresql with no database", "jdbc-postgresql", map[string]string{"jdbc-url": "jdbc:postgresql://pg:5432"}, "sales", "orders",
			"mrn://asset/table/gravitino/lake.cat.sales.orders", "mrn://asset/schema/gravitino/lake.cat.sales"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake().
				withCatalog("lake", catalogOf("cat", "relational", tc.provider, tc.props), tc.schema).
				withTables("lake", "cat", tc.schema, simpleTable(tc.table))
			result := discover(t, f, pluginsdk.RawConfig{"catalog_zones": map[string]any{"cat": "z"}})

			require.NotNil(t, findAsset(result, tc.wantTable), "no asset %s in %v", tc.wantTable, mrns(result))
			require.NotNil(t, findAsset(result, tc.wantSchema), "no asset %s in %v", tc.wantSchema, mrns(result))
			assert.True(t, hasEdge(result, tc.wantSchema, tc.wantTable, "CONTAINS"))
			assert.True(t, hasEdge(result, "mrn://asset/catalog/gravitino/lake.cat", tc.wantSchema, "CONTAINS"))
			assert.True(t, hasEdge(result, "mrn://asset/metalake/gravitino/lake", "mrn://asset/catalog/gravitino/lake.cat", "CONTAINS"))
		})
	}
}

// test/e2e/plugins/kafka/expected.json names a topic by its bare name.
func TestDiscover_KafkaTopicsLandOnTheKafkaPluginsTopics(t *testing.T) {
	f := newFake().withCatalog("lake", catalogOf("events", "messaging", "kafka", map[string]string{"bootstrap.servers": "broker:9092"}), "default")
	f.on("/metalakes/lake/catalogs/events/schemas/default/topics", idents([]string{"lake", "events", "default"}, "payments.v1"))
	f.on("/metalakes/lake/catalogs/events/schemas/default/topics/payments.v1", map[string]any{"code": 0, "topic": map[string]any{"name": "payments.v1", "comment": "Card payments", "properties": map[string]string{"partition-count": "3"}}})
	f.withObject("lake", objTopic, "events.default.payments.v1")

	result := discover(t, f, pluginsdk.RawConfig{"catalog_zones": map[string]any{"lake.events": "z"}})

	topic := findAsset(result, "mrn://asset/topic/kafka@z/payments.v1")
	require.NotNil(t, topic, "%v", mrns(result))
	assert.Equal(t, "Topic", topic.Type)
	assert.Equal(t, []string{"Kafka"}, topic.Providers)
	assert.Equal(t, "Card payments", *topic.Description)
}

// A fileset references the bucket or container its files live in, named as plugins/s3, plugins/gcs and plugins/azureblob name them (test/e2e/plugins/{s3,gcs,azureblob}/expected.json), and a location in HDFS or on local disk references nothing.
func TestDiscover_FilesetsReferenceTheirStorage(t *testing.T) {
	f := newFake().withCatalog("lake", catalogOf("files", "fileset", "fileset", nil), "landing")
	f.on("/metalakes/lake/catalogs/files/schemas/landing/filesets", idents([]string{"lake", "files", "landing"}, "orders", "raw", "lakehouse", "local"))
	filesets := map[string]map[string]any{
		"orders":    {"name": "orders", "type": "external", "storageLocation": "s3a://e2e-landing/orders"},
		"raw":       {"name": "raw", "type": "managed", "storageLocation": "gs://e2e-raw/drops", "storageLocations": map[string]string{"backup": "s3://e2e-landing/backup/raw"}},
		"lakehouse": {"name": "lakehouse", "type": "external", "storageLocation": "abfss://landing@acct.dfs.core.windows.net/data"},
		"local":     {"name": "local", "type": "external", "storageLocation": "hdfs://namenode:8020/data", "storageLocations": map[string]string{"scratch": "file:/tmp/x"}},
	}
	for name, body := range filesets {
		f.on("/metalakes/lake/catalogs/files/schemas/landing/filesets/"+name, map[string]any{"code": 0, "fileset": body})
		f.withObject("lake", objFileset, "files.landing."+name)
	}

	result := discover(t, f, pluginsdk.RawConfig{"catalog_zones": map[string]any{"files": "z"}})

	fs := func(n string) string { return "mrn://asset/fileset/gravitino/lake.files.landing." + n }
	assert.True(t, hasEdge(result, fs("orders"), "mrn://asset/bucket/s3@z/e2e-landing", "REFERENCES"))
	assert.True(t, hasEdge(result, fs("raw"), "mrn://asset/bucket/gcs@z/e2e-raw", "REFERENCES"))
	assert.True(t, hasEdge(result, fs("raw"), "mrn://asset/bucket/s3@z/e2e-landing", "REFERENCES"))
	assert.True(t, hasEdge(result, fs("lakehouse"), "mrn://asset/container/azureblob@z/landing", "REFERENCES"))
	for _, l := range result.Lineage {
		assert.NotEqual(t, fs("local"), l.Source, "a local or HDFS fileset references nothing: %v", l)
	}

	raw := findAsset(result, fs("raw"))
	require.NotNil(t, raw)
	assert.Equal(t, "managed", raw.Metadata["fileset_type"])
	assert.Equal(t, []string{"gs://e2e-raw/drops", "s3://e2e-landing/backup/raw"}, raw.Metadata["storage_locations"])
}

// Without a catalog_zones entry, a native MRN carries the address the catalog connects to as a host hint, the form Marmot resolves through the native plugin's zone binding.
func TestDiscover_HostHintWithoutACatalogZone(t *testing.T) {
	cases := []struct {
		provider string
		props    map[string]string
		want     string
	}{
		{"jdbc-postgresql", map[string]string{"jdbc-url": "jdbc:postgresql://db.internal/shop"}, "mrn://asset/table/postgresql@host=db.internal:5432/shop.sales.orders"},
		{"jdbc-mysql", map[string]string{"jdbc-url": "jdbc:mysql://mysql.internal:3307"}, "mrn://asset/table/mysql@host=mysql.internal:3307/sales.orders"},
		{"hive", map[string]string{"metastore.uris": "thrift://hms-1:9083,thrift://hms-2:9083"}, "mrn://asset/table/hive@host=hms-1:9083/sales.orders"},
		{"glue", nil, "mrn://asset/table/glue/sales.orders"},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			f := newFake().
				withCatalog("lake", catalogOf("cat", "relational", tc.provider, tc.props), "sales").
				withTables("lake", "cat", "sales", simpleTable("orders"))
			result := discover(t, f, nil)
			assert.NotNil(t, findAsset(result, tc.want), "%v", mrns(result))
		})
	}
}

func mrns(r *pluginsdk.DiscoveryResult) []string {
	out := make([]string, 0, len(r.Assets))
	for _, a := range r.Assets {
		out = append(out, *a.MRN)
	}
	return out
}
