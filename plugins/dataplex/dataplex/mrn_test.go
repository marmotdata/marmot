package dataplex

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const bq = "projects/dataplex-types/locations/global/entryTypes/bigquery-"

// TestPlace_LandsOnTheNativePluginsMRNs checks, for every system with a native Marmot plugin, that an entry or lineage endpoint lands on the MRN that plugin gives the same object, so the two merge. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z.
func TestPlace_LandsOnTheNativePluginsMRNs(t *testing.T) {
	cases := []struct {
		name, fqn, entryType string
		want                 string
		project              string
	}{
		// test/e2e/plugins/bigquery/expected.json
		{"bigquery dataset", "bigquery:e2e-project.sales", bq + "dataset", "mrn://asset/dataset/bigquery@z/e2e-project.sales", "e2e-project"},
		{"bigquery table", "bigquery:e2e-project.sales.orders", bq + "table", "mrn://asset/table/bigquery@z/e2e-project.sales.orders", "e2e-project"},
		{"bigquery view", "bigquery:e2e-project.sales.big_orders", bq + "view", "mrn://asset/view/bigquery@z/e2e-project.sales.big_orders", "e2e-project"},
		{"bigquery table from lineage", "bigquery:e2e-project.staging.tmp", "", "mrn://asset/table/bigquery@z/e2e-project.staging.tmp", "e2e-project"},
		// test/e2e/plugins/gcs/expected.json
		{"gcs bucket", "gcs:e2e-raw", "projects/dataplex-types/locations/global/entryTypes/storage-bucket", "mrn://asset/bucket/gcs@z/e2e-raw", ""},
		// test/e2e/plugins/pubsub/expected.json
		{"pubsub topic", "pubsub:topic:e2e-project.orders", "", "mrn://asset/topic/googlepubsub@z/orders", "e2e-project"},
		{"pubsub subscription", "pubsub:subscription:e2e-project.orders-push", "", "mrn://asset/subscription/googlepubsub@z/orders-push", "e2e-project"},
		// test/e2e/plugins/bigtable/expected.json
		{"bigtable instance", "bigtable:e2e-project.e2e-inst", "", "mrn://asset/instance/bigtable@z/e2e-inst", "e2e-project"},
		{"bigtable table", "bigtable:e2e-project.e2e-inst.orders", "", "mrn://asset/table/bigtable@z/e2e-inst.orders", "e2e-project"},
		// test/e2e/plugins/spanner/expected.json
		{"spanner instance", "spanner:e2e-project.regional-us-central1.e2e-inst", "", "mrn://asset/instance/spanner@z/e2e-project.e2e-inst", "e2e-project"},
		{"spanner database", "spanner:e2e-project.regional-us-central1.e2e-inst.shop", "", "mrn://asset/database/spanner@z/e2e-project.e2e-inst.shop", "e2e-project"},
		{"spanner table", "spanner:e2e-project.regional-us-central1.e2e-inst.shop.customers", "", "mrn://asset/table/spanner@z/e2e-project.e2e-inst.shop.customers", "e2e-project"},
		{"spanner view", "spanner:e2e-project.regional-us-central1.e2e-inst.shop.bigorders", "projects/dataplex-types/locations/global/entryTypes/spanner-view", "mrn://asset/view/spanner@z/e2e-project.e2e-inst.shop.bigorders", "e2e-project"},
		// test/e2e/plugins/mysql/expected.json
		{"cloud sql mysql schema", "cloudsql_mysql:e2e-project.us-central1.db1.shop", "", "mrn://asset/database/mysql@z/shop", "e2e-project"},
		{"cloud sql mysql table", "cloudsql_mysql:e2e-project.us-central1.db1.shop.customers", "", "mrn://asset/table/mysql@z/shop.customers", "e2e-project"},
		// test/e2e/plugins/postgresql/expected.json
		{"cloud sql postgres database", "cloudsql_postgresql:e2e-project.us-central1.pg1.pgshop", "", "mrn://asset/database/postgresql@z/pgshop", "e2e-project"},
		{"cloud sql postgres table", "cloudsql_postgresql:e2e-project.us-central1.pg1.pgshop.sales.customers", "", "mrn://asset/table/postgresql@z/pgshop.sales.customers", "e2e-project"},
		// test/e2e/plugins/hive/expected.json
		{"dataproc metastore database", "dataproc_metastore:e2e-project.us-central1.ms1.shop", "", "mrn://asset/database/hive@z/shop", "e2e-project"},
		{"dataproc metastore table", "dataproc_metastore:e2e-project.us-central1.ms1.shop.orders", "", "mrn://asset/table/hive@z/shop.orders", "e2e-project"},
		// test/e2e/plugins/s3/expected.json, from lineage
		{"s3 bucket", "s3:e2e-landing", "", "mrn://asset/bucket/s3@z/e2e-landing", ""},
		// test/e2e/plugins/snowflake/expected.json names a table database.schema.table
		{"snowflake table", "snowflake:acct.analytics.public.orders", "", "mrn://asset/table/snowflake@z/analytics.public.orders", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := place(tc.fqn, tc.entryType, false)
			require.True(t, ok)
			assert.True(t, p.native)
			assert.Equal(t, tc.want, p.mrn.WithZone("z").String())
			assert.Equal(t, tc.project, p.project)
		})
	}
}

// A backticked segment may hold dots, and a doubled backtick is a literal one.
func TestSplitFQN_Backticks(t *testing.T) {
	system, kind, seg, ok := splitFQN("bigquery:`example.com:proj`.sales.`odd``name`")
	require.True(t, ok)
	assert.Equal(t, "bigquery", system)
	assert.Empty(t, kind)
	assert.Equal(t, []string{"example.com:proj", "sales", "odd`name"}, seg)

	p, ok := place("gcs:`logs.example.com`", "", false)
	require.True(t, ok)
	assert.Equal(t, "mrn://asset/bucket/gcs/logs.example.com", p.mrn.String())

	_, _, _, ok = splitFQN("bigquery:`unterminated.x")
	assert.False(t, ok)
	_, _, _, ok = splitFQN("no-system")
	assert.False(t, ok)
}

// A Cloud Storage path is not a native asset as an entry, but lineage to it lands on its bucket.
func TestPlace_CloudStoragePath(t *testing.T) {
	_, ok := place("gcs:e2e-raw.landing/orders.csv", "projects/dataplex-types/locations/global/entryTypes/storage-folder", false)
	assert.False(t, ok)
	p, ok := place("gcs:e2e-raw.landing/orders.csv", "", true)
	require.True(t, ok)
	assert.Equal(t, "mrn://asset/bucket/gcs/e2e-raw", p.mrn.String())
}

// What has no native plugin, or does not parse, is not placed and keeps Dataplex's naming.
func TestPlace_NoNativeCounterpart(t *testing.T) {
	for _, fqn := range []string{
		"custom:crm.accounts",
		"bigquery:routine:p.d.fn",
		"bigquery:sharded:p.d.events_",
		"bigquery:p",
		"vertex_ai:model:p.us-central1.123.1",
		"looker:dashboard:inst.folder.7",
		"spanner:p.cfg",
		"cloudsql_postgresql:p.l.i.db.schema",
	} {
		_, ok := place(fqn, "", false)
		assert.False(t, ok, fqn)
	}
}

func TestPlace_HostHints(t *testing.T) {
	// A DNS name holds dots, so Dataplex writes it in backticks; without them the levels do not add up and nothing is placed.
	_, ok := place("postgresql:PG.internal.shop.sales.orders", "", true)
	assert.False(t, ok)

	p, ok := place("postgresql:`PG.internal`.shop.sales.orders", "", true)
	require.True(t, ok)
	assert.Equal(t, "pg.internal:5432", p.host)
	assert.Equal(t, "mrn://asset/table/postgresql/shop.sales.orders", p.mrn.String())

	p, ok = place("kafka:`broker:9093`.orders", "", true)
	require.True(t, ok)
	assert.Equal(t, "broker:9093", p.host)
	assert.Equal(t, "mrn://asset/topic/kafka/orders", p.mrn.String())
}

func TestNativeMRN_SystemZones(t *testing.T) {
	c := newCollector(&Config{SystemZones: map[string]string{"e2e-project": "prod", "gcs": "lake"}}, nil)
	p, _ := place("bigquery:e2e-project.sales.orders", "", false)
	assert.Equal(t, "mrn://asset/table/bigquery@prod/e2e-project.sales.orders", c.nativeMRN(p))
	p, _ = place("gcs:e2e-raw", "", false)
	assert.Equal(t, "mrn://asset/bucket/gcs@lake/e2e-raw", c.nativeMRN(p))
	p, _ = place("bigquery:other.sales.orders", "", false)
	assert.Equal(t, "mrn://asset/table/bigquery/other.sales.orders", c.nativeMRN(p))
}
