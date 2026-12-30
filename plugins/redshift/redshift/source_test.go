package redshift

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	rstypes "github.com/aws/aws-sdk-go-v2/service/redshift/types"
	sltypes "github.com/aws/aws-sdk-go-v2/service/redshiftserverless/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	colsTables   = []string{"database_name", "schema_name", "table_name", "table_type", "remarks"}
	colsColumns  = []string{"database_name", "schema_name", "table_name", "column_name", "ordinal_position", "data_type", "column_default", "is_nullable", "encoding", "distkey", "sortkey", "remarks"}
	colsRels     = []string{"oid", "nspname", "relname", "releffectivediststyle"}
	colsKeys     = []string{"nspname", "relname", "conname", "attname", "nspname", "relname", "attname", "oid"}
	colsMVs      = []string{"schema", "name", "autorefresh", "autorewrite"}
	colsViews    = []string{"schemaname", "viewname", "definition"}
	colsReads    = []string{"nspname", "relname", "nspname", "relname"}
	colsLB       = []string{"view_schema", "view_name", "col_name", "col_type", "col_num"}
	colsExtS     = []string{"schemaname", "databasename", "eskind"}
	colsExtT     = []string{"schemaname", "tablename", "location", "input_format", "serialization_lib"}
	colsExtC     = []string{"schemaname", "tablename", "columnname", "external_type", "columnnum", "part_key", "is_nullable"}
	colsLineage  = []string{"table_id", "table_id"}
	colsDatabase = []string{"database_name", "database_type"}
)

// seedWarehouse fills the fake with a cluster holding dev (empty), analytics (tables, a view, a late-binding view, a materialised view and a Spectrum table) and sales_share, a datashare database.
func seedWarehouse(f *fakeRedshift) {
	f.clusters["analytics-prod"] = &rstypes.Cluster{
		ClusterIdentifier: aws.String("analytics-prod"), ClusterStatus: aws.String("available"), NodeType: aws.String("ra3.xlplus"),
		NumberOfNodes: aws.Int32(2), ClusterVersion: aws.String("1.0"), DBName: aws.String("dev"), Encrypted: aws.Bool(true),
		PubliclyAccessible: aws.Bool(false), EnhancedVpcRouting: aws.Bool(false), VpcId: aws.String("vpc-0abc"), AvailabilityZone: aws.String("eu-west-1a"),
		ClusterCreateTime: aws.Time(time.Date(2025, 3, 4, 10, 0, 0, 0, time.UTC)),
		Endpoint:          &rstypes.Endpoint{Address: aws.String("Analytics-Prod.abc123.eu-west-1.redshift.amazonaws.com"), Port: aws.Int32(5439)},
		Tags:              []rstypes.Tag{{Key: aws.String("team"), Value: aws.String("data")}},
	}
	f.set("dev", "databases", colsDatabase, []any{"analytics", "local"}, []any{"awsdatacatalog", "external"}, []any{"dev", "local"}, []any{"sales_share", "shared"})
	f.set("dev", "tables", colsTables,
		[]any{"analytics", "public", "big_orders", "VIEW", nil},
		[]any{"analytics", "public", "customers", "TABLE", ""},
		[]any{"analytics", "public", "daily_sales", "VIEW", nil},
		[]any{"analytics", "public", "mv_tbl__daily_sales__0", "TABLE", nil},
		[]any{"analytics", "public", "orders", "TABLE", "Customer orders"},
		[]any{"analytics", "public", "orders_lb", "VIEW", nil},
		[]any{"analytics", "spectrum", "events", "EXTERNAL TABLE", nil},
		[]any{"sales_share", "public", "products", "TABLE", nil},
	)
	f.set("dev", "columns", colsColumns,
		[]any{"analytics", "public", "big_orders", "order_id", 1, "integer", nil, "YES", "none", false, 0, nil},
		[]any{"analytics", "public", "big_orders", "amount", 2, "numeric(12,2)", nil, "YES", "none", false, 0, nil},
		[]any{"analytics", "public", "customers", "customer_id", 1, "integer", nil, "NO", "az64", true, 0, nil},
		[]any{"analytics", "public", "customers", "name", 2, "character varying(256)", nil, "YES", "lzo", false, 0, nil},
		[]any{"analytics", "public", "daily_sales", "day", 1, "date", nil, "YES", "none", false, 0, nil},
		[]any{"analytics", "public", "daily_sales", "total", 2, "numeric(38,2)", nil, "YES", "none", false, 0, nil},
		[]any{"analytics", "public", "orders", "order_id", 1, "integer", "\"identity\"(100, 0, '1,1'::text)", "NO", "az64", true, 1, "Order key"},
		[]any{"analytics", "public", "orders", "customer_id", 2, "integer", nil, "YES", "az64", false, 0, nil},
		[]any{"analytics", "public", "orders", "amount", 3, "numeric(12,2)", nil, "YES", "az64", false, 0, nil},
		[]any{"analytics", "public", "orders", "ordered_at", 4, "timestamp without time zone", nil, "YES", "raw", false, 2, nil},
		[]any{"sales_share", "public", "products", "sku", 1, "character varying(32)", nil, "NO", "lzo", false, 0, nil},
	)
	f.set("analytics", "relations", colsRels, []any{100101, "public", "customers", 1}, []any{100102, "public", "orders", 12})
	f.set("analytics", "foreign_keys", colsKeys, []any{"public", "orders", "orders_customer", "customer_id", "public", "customers", "customer_id", int64(1)})
	f.set("analytics", "materialized_views", colsMVs, []any{"public", "daily_sales", "t", "f"})
	f.set("analytics", "view_definitions", colsViews,
		[]any{"public", "big_orders", "SELECT orders.order_id, orders.amount FROM orders WHERE orders.amount > 100::numeric;"},
		[]any{"public", "daily_sales", "create materialized view daily_sales auto refresh yes as select trunc(ordered_at) as day, sum(amount) as total from public.orders group by 1;"},
		[]any{"public", "orders_lb", "create view orders_lb as select order_id, customer_id from public.orders with no schema binding;"},
	)
	f.set("analytics", "view_reads", colsReads, []any{"public", "big_orders", "public", "orders"}, []any{"public", "daily_sales", "public", "mv_tbl__daily_sales__0"})
	f.set("analytics", "late_binding_columns", colsLB, []any{"public", "orders_lb", "order_id", "integer", 1}, []any{"public", "orders_lb", "customer_id", "integer", 2})
	f.set("analytics", "external_schemas", colsExtS, []any{"spectrum", "lake", 1})
	f.set("analytics", "external_tables", colsExtT, []any{"spectrum", "events", "s3://e2e-lake/events/", "org.apache.hadoop.hive.ql.io.parquet.MapredParquetInputFormat", "org.apache.hadoop.hive.ql.io.parquet.serde.ParquetHiveSerDe"})
	f.set("analytics", "external_columns", colsExtC,
		[]any{"spectrum", "events", "event_id", "bigint", 1, 0, "true"},
		[]any{"spectrum", "events", "dt", "date", 2, 1, "true"},
	)
	for _, m := range []string{"relations", "foreign_keys", "materialized_views", "view_definitions", "view_reads", "late_binding_columns", "external_schemas", "external_tables", "external_columns"} {
		f.set("dev", m, []string{"x"})
	}
	f.set("analytics", "table_lineage", colsLineage, []any{100101, 100102}, []any{999, 100102})
	f.set("dev", "table_lineage", colsLineage)
}

func assetsByMRN(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		_, dup := out[*a.MRN]
		require.False(t, dup, "asset %s sent twice", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.LineageEdge {
	out := map[string]pluginsdk.LineageEdge{}
	for _, e := range res.Lineage {
		out[e.Source+" -"+e.Type+"-> "+e.Target] = e
	}
	return out
}

func columnsOf(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

func TestDiscoverCluster(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	res, err := f.source().Discover(context.Background(), clusterConfig(map[string]any{"zone": "eu-prod", "tags_to_metadata": true}))
	require.NoError(t, err)
	assets := assetsByMRN(t, res)

	cluster := assets["mrn://asset/cluster/redshift@eu-prod/analytics-prod"]
	require.NotNil(t, cluster.MRN)
	assert.Equal(t, map[string]any{
		"cluster_identifier": "analytics-prod", "node_type": "ra3.xlplus", "number_of_nodes": int64(2), "cluster_version": "1.0", "db_name": "dev",
		"encrypted": true, "publicly_accessible": false, "enhanced_vpc_routing": false, "vpc_id": "vpc-0abc", "availability_zone": "eu-west-1a",
		"created_at": "2025-03-04T10:00:00Z", "endpoint": "Analytics-Prod.abc123.eu-west-1.redshift.amazonaws.com", "port": int64(5439), "tag_team": "data",
	}, cluster.Metadata)
	assert.Equal(t, []pluginsdk.ZoneBinding{{Provider: "Redshift", Host: "analytics-prod.abc123.eu-west-1.redshift.amazonaws.com:5439", Zone: "eu-prod"}}, res.ZoneBindings)

	// The table MRN is the form ELT and BI plugins already link to: Redshift, Table, database.schema.name.
	orders := assets["mrn://asset/table/redshift@eu-prod/analytics.public.orders"]
	require.NotNil(t, orders.MRN)
	assert.Equal(t, "Customer orders", *orders.Description)
	assert.Equal(t, map[string]any{
		"database": "analytics", "schema": "public", "table_name": "orders", "object_type": "table", "database_type": "local",
		"comment": "Customer orders", "dist_style": "AUTO(KEY)", "dist_key": "order_id", "sort_keys": []string{"order_id", "ordered_at"}, "sort_key_type": "compound",
		"foreign_keys": []tableKey{{Name: "orders_customer", Columns: []string{"customer_id"}, ReferencedTable: "public.customers", ReferencedColumns: []string{"customer_id"}}},
	}, orders.Metadata)
	cols := columnsOf(t, orders)
	require.Len(t, cols, 4)
	assert.Equal(t, map[string]any{
		"column_name": "order_id", "data_type": "integer", "is_nullable": false, "column_default": "\"identity\"(100, 0, '1,1'::text)",
		"encoding": "az64", "dist_key": true, "sort_key_position": float64(1), "comment": "Order key",
	}, cols[0])
	assert.Equal(t, map[string]any{"column_name": "amount", "data_type": "numeric(12,2)", "is_nullable": true, "encoding": "az64"}, cols[2])

	assert.Nil(t, assets["mrn://asset/table/redshift@eu-prod/analytics.public.customers"].Description, "an empty comment is no description")
	mv := assets["mrn://asset/view/redshift@eu-prod/analytics.public.daily_sales"]
	require.NotNil(t, mv.MRN)
	assert.Equal(t, "materialized_view", mv.Metadata["object_type"])
	assert.Equal(t, true, mv.Metadata["auto_refresh"])
	assert.Equal(t, false, mv.Metadata["auto_rewrite"])
	_, storage := assets["mrn://asset/table/redshift@eu-prod/analytics.public.mv_tbl__daily_sales__0"]
	assert.False(t, storage, "a materialised view's storage table is not catalogued")

	assert.Nil(t, orders.Query, "a table has no SQL")
	require.NotNil(t, mv.Query)
	assert.Equal(t, "create materialized view daily_sales auto refresh yes as select trunc(ordered_at) as day, sum(amount) as total from public.orders group by 1;", *mv.Query)
	assert.Equal(t, "sql", *mv.QueryLanguage)

	lb := assets["mrn://asset/view/redshift@eu-prod/analytics.public.orders_lb"]
	assert.Equal(t, "late_binding_view", lb.Metadata["object_type"])
	assert.Equal(t, []map[string]any{{"column_name": "order_id", "data_type": "integer"}, {"column_name": "customer_id", "data_type": "integer"}}, columnsOf(t, lb))

	events := assets["mrn://asset/table/redshift@eu-prod/analytics.spectrum.events"]
	require.NotNil(t, events.MRN)
	assert.Equal(t, map[string]any{
		"database": "analytics", "schema": "spectrum", "table_name": "events", "object_type": "external_table", "database_type": "local",
		"external_database": "lake", "location": "s3://e2e-lake/events/",
		"input_format":      "org.apache.hadoop.hive.ql.io.parquet.MapredParquetInputFormat",
		"serialization_lib": "org.apache.hadoop.hive.ql.io.parquet.serde.ParquetHiveSerDe", "partition_keys": []string{"dt"},
	}, events.Metadata)

	products := assets["mrn://asset/table/redshift@eu-prod/sales_share.public.products"]
	assert.Equal(t, "shared", products.Metadata["database_type"])
	assert.Equal(t, "shared", assets["mrn://asset/database/redshift@eu-prod/sales_share"].Metadata["database_type"])
	_, external := assets["mrn://asset/database/redshift@eu-prod/awsdatacatalog"]
	assert.False(t, external, "the auto-mounted data catalog is not a database the plugin catalogues")

	assert.Len(t, res.Assets, 1+3+7, "cluster, three databases and seven objects: orders, customers, big_orders, daily_sales, orders_lb, events and products")

	edges := edgeSet(res)
	for _, k := range []string{
		"mrn://asset/cluster/redshift@eu-prod/analytics-prod -CONTAINS-> mrn://asset/database/redshift@eu-prod/analytics",
		"mrn://asset/database/redshift@eu-prod/analytics -CONTAINS-> mrn://asset/table/redshift@eu-prod/analytics.public.orders",
		"mrn://asset/table/redshift@eu-prod/analytics.public.orders -DEPENDS_ON-> mrn://asset/view/redshift@eu-prod/analytics.public.big_orders",
		"mrn://asset/table/redshift@eu-prod/analytics.public.orders -DEPENDS_ON-> mrn://asset/view/redshift@eu-prod/analytics.public.daily_sales",
		"mrn://asset/table/redshift@eu-prod/analytics.public.orders -DEPENDS_ON-> mrn://asset/view/redshift@eu-prod/analytics.public.orders_lb",
		"mrn://asset/bucket/s3/e2e-lake -FEEDS-> mrn://asset/table/redshift@eu-prod/analytics.spectrum.events",
		"mrn://asset/table/glue/lake.events -FEEDS-> mrn://asset/table/redshift@eu-prod/analytics.spectrum.events",
	} {
		assert.Contains(t, edges, k)
	}
	big := edges["mrn://asset/table/redshift@eu-prod/analytics.public.orders -DEPENDS_ON-> mrn://asset/view/redshift@eu-prod/analytics.public.big_orders"]
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"order_id"}, ToColumn: "order_id", Confidence: 1},
		{FromColumns: []string{"amount"}, ToColumn: "amount", Confidence: 1},
	}, big.ColumnLineage)
	for k := range edges {
		assert.NotContains(t, k, "FEEDS-> mrn://asset/table/redshift@eu-prod/analytics.public.orders", "table lineage is off by default")
	}
}

// pg_views leaves out the schemas on the login's search path, so a view of one schema can read the same name in public.
func TestAViewReadsTheTableRedshiftRecorded(t *testing.T) {
	seed := func(f *fakeRedshift) {
		seedWarehouse(f)
		f.set("dev", "tables", colsTables,
			[]any{"analytics", "public", "orders", "TABLE", nil}, []any{"analytics", "a", "orders", "TABLE", nil},
			[]any{"analytics", "a", "of_public", "VIEW", nil}, []any{"analytics", "a", "of_both", "VIEW", nil}, []any{"analytics", "a", "late", "VIEW", nil})
		var columns [][]any
		for _, schema := range []string{"public", "a"} {
			columns = append(columns, []any{"analytics", schema, "orders", "id", 1, "integer", nil, "YES", "none", false, 0, nil}, []any{"analytics", schema, "orders", "amount", 2, "integer", nil, "YES", "none", false, 0, nil})
		}
		f.set("dev", "columns", colsColumns, columns...)
		f.set("analytics", "view_definitions", colsViews,
			[]any{"a", "of_public", "SELECT orders.id FROM orders;"},
			[]any{"a", "of_both", "SELECT x.id, y.amount FROM a.orders x JOIN orders y ON y.id = x.id;"},
			[]any{"a", "late", "create view a.late as select id from a.orders with no schema binding;"})
		f.set("analytics", "view_reads", colsReads, []any{"a", "of_both", "a", "orders"}, []any{"a", "of_both", "public", "orders"}, []any{"a", "of_public", "public", "orders"})
	}
	reads := func(f *fakeRedshift) map[string][]string {
		res, err := f.source().Discover(context.Background(), clusterConfig(nil))
		require.NoError(t, err)
		found := map[string][]string{}
		for _, e := range res.Lineage {
			if e.Type == "DEPENDS_ON" {
				for _, c := range e.ColumnLineage {
					view := strings.TrimPrefix(e.Target, "mrn://asset/view/redshift/analytics.a.")
					found[view] = append(found[view], strings.TrimPrefix(e.Source, "mrn://asset/table/redshift/analytics.")+"."+strings.Join(c.FromColumns, ","))
				}
			}
		}
		for _, columns := range found {
			slices.Sort(columns)
		}
		return found
	}

	f := newFake()
	seed(f)
	assert.Equal(t, map[string][]string{"of_public": {"public.orders.id"}, "of_both": {"a.orders.id", "public.orders.amount"}, "late": {"a.orders.id"}}, reads(f))

	f = newFake()
	seed(f)
	f.setResult("analytics", "view_reads", fakeResult{fail: "ERROR: permission denied for relation pg_depend"})
	_, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.ErrorContains(t, err, "reading view dependencies", "a run that could not read them would take the known links for removed")

	f = newFake()
	seed(f)
	usual := viewLimit
	t.Cleanup(func() { viewLimit = usual })
	viewLimit = time.Nanosecond
	res, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	require.Len(t, res.NotRead, 3)
	assert.Equal(t, "mrn://asset/view/redshift/analytics.a.late", res.NotRead[0].Under)
}

func TestDiscoverTableLineageAndZones(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	res, err := f.source().Discover(context.Background(), clusterConfig(map[string]any{
		"table_lineage": true, "table_lineage_days": 3, "glue_zone": "lake", "s3_zone": "lake",
	}))
	require.NoError(t, err)
	edges := edgeSet(res)
	assert.Contains(t, edges, "mrn://asset/table/redshift/analytics.public.customers -FEEDS-> mrn://asset/table/redshift/analytics.public.orders")
	assert.Contains(t, edges, "mrn://asset/table/glue@lake/lake.events -FEEDS-> mrn://asset/table/redshift/analytics.spectrum.events")
	assert.Contains(t, edges, "mrn://asset/bucket/s3@lake/e2e-lake -FEEDS-> mrn://asset/table/redshift/analytics.spectrum.events")
	var lineageSQL string
	for _, in := range f.ran {
		if markerPattern.FindStringSubmatch(aws.ToString(in.Sql))[1] == "table_lineage" && aws.ToString(in.Database) == "analytics" {
			lineageSQL = aws.ToString(in.Sql)
		}
	}
	assert.Contains(t, lineageSQL, "DATEADD(day, -3, GETDATE())")
}

func TestDiscoverFiltersAndOptions(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	res, err := f.source().Discover(context.Background(), clusterConfig(map[string]any{
		"databases": []any{"analytics", "sales_share"}, "exclude_schemas": []any{"spectrum"},
		"include_columns": false, "discover_view_lineage": false, "include_external_tables": false,
	}))
	require.NoError(t, err)
	assets := assetsByMRN(t, res)
	_, dev := assets["mrn://asset/database/redshift/dev"]
	assert.False(t, dev)
	_, events := assets["mrn://asset/table/redshift/analytics.spectrum.events"]
	assert.False(t, events)
	assert.Empty(t, assets["mrn://asset/table/redshift/analytics.public.orders"].Schema)
	for _, e := range res.Lineage {
		assert.Equal(t, "CONTAINS", e.Type)
	}
	for _, m := range f.markers() {
		assert.NotContains(t, []string{"dev/columns", "analytics/view_definitions", "analytics/external_schemas", "analytics/late_binding_columns", "dev/relations"}, m)
	}
}

// R-PLUGIN-8: one read that fails fails the run, so no object is sent with fields missing.
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, marker := range []string{"columns", "relations", "materialized_views", "view_definitions", "external_tables"} {
		t.Run(marker, func(t *testing.T) {
			f := newFake()
			seedWarehouse(f)
			db := "analytics"
			if marker == "columns" {
				db = "dev"
			}
			f.setResult(db, marker, fakeResult{fail: "permission denied for relation"})
			_, err := f.source().Discover(context.Background(), clusterConfig(nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "permission denied")
		})
	}
	t.Run("cluster", func(t *testing.T) {
		f := newFake()
		seedWarehouse(f)
		_, err := f.source().Discover(context.Background(), clusterConfig(map[string]any{"cluster_identifier": "missing"}))
		require.Error(t, err)
	})
}

func TestDiscoverIsStable(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	first, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	again, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		b, _ := json.Marshal(r)
		return string(b)
	}
	assert.Equal(t, strip(first), strip(again))
}

func TestDiscoverWorkgroup(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	f.workgroup = &sltypes.Workgroup{
		WorkgroupName: aws.String("reporting"), WorkgroupId: aws.String("wg-1"), NamespaceName: aws.String("reporting-ns"),
		BaseCapacity: aws.Int32(8), MaxCapacity: aws.Int32(64), WorkgroupArn: aws.String("arn:aws:redshift-serverless:eu-west-1:123456789012:workgroup/wg-1"),
		Endpoint: &sltypes.Endpoint{Address: aws.String("reporting.123456789012.eu-west-1.redshift-serverless.amazonaws.com"), Port: aws.Int32(5439)},
		Status:   sltypes.WorkgroupStatusAvailable,
	}
	f.namespace = &sltypes.Namespace{NamespaceName: aws.String("reporting-ns"), NamespaceId: aws.String("ns-1"), DbName: aws.String("dev")}
	f.tags = []sltypes.Tag{{Key: aws.String("env"), Value: aws.String("prod")}}
	raw := clusterConfig(map[string]any{"workgroup_name": "reporting", "tags_to_metadata": true, "include_tags": []any{"env"}})
	delete(raw, "cluster_identifier")
	res, err := f.source().Discover(context.Background(), raw)
	require.NoError(t, err)
	assets := assetsByMRN(t, res)
	wg := assets["mrn://asset/workgroup/redshift/reporting"]
	require.NotNil(t, wg.MRN)
	assert.Equal(t, map[string]any{
		"workgroup_name": "reporting", "workgroup_id": "wg-1", "namespace_name": "reporting-ns", "namespace_id": "ns-1", "db_name": "dev",
		"base_capacity": int64(8), "max_capacity": int64(64), "endpoint": "reporting.123456789012.eu-west-1.redshift-serverless.amazonaws.com", "port": int64(5439), "tag_env": "prod",
	}, wg.Metadata)
	assert.Contains(t, edgeSet(res), "mrn://asset/workgroup/redshift/reporting -CONTAINS-> mrn://asset/database/redshift/analytics")
	for _, in := range f.ran {
		assert.Equal(t, "reporting", aws.ToString(in.WorkgroupName))
		assert.Nil(t, in.ClusterIdentifier)
	}
}

func TestRunnerPollsAndPages(t *testing.T) {
	f := newFake()
	f.pendingPolls = 2
	f.pageSize = 2
	f.set("dev", "query", []string{"n"}, []any{1}, []any{2}, []any{3}, []any{4}, []any{5})
	r := f.source().runner(f, target{cluster: "c1", secretARN: "arn:aws:secretsmanager:eu-west-1:123456789012:secret:x"})
	res, err := r.query(context.Background(), "dev", "SELECT n FROM t", map[string]string{"b": "2", "a": "1"}, 4)
	require.NoError(t, err)
	assert.Equal(t, [][]any{{int64(1)}, {int64(2)}, {int64(3)}, {int64(4)}}, res.rows)
	assert.True(t, res.truncated)
	in := f.ran[0]
	assert.Equal(t, "marmot", aws.ToString(in.StatementName))
	assert.Equal(t, "arn:aws:secretsmanager:eu-west-1:123456789012:secret:x", aws.ToString(in.SecretArn))
	require.Len(t, in.Parameters, 2)
	assert.Equal(t, "a", aws.ToString(in.Parameters[0].Name), "parameters go in name order")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	cases := []struct {
		name  string
		extra map[string]any
		drop  string
		ok    bool
	}{
		{name: "cluster", ok: true},
		{name: "neither", drop: "cluster_identifier"},
		{name: "both", extra: map[string]any{"workgroup_name": "reporting"}},
		{name: "bad cluster id", extra: map[string]any{"cluster_identifier": "Analytics_Prod"}},
		{name: "db user", extra: map[string]any{"db_user": "marmot"}, ok: true},
		{name: "db user and secret", extra: map[string]any{"db_user": "marmot", "secret_arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:x"}},
		{name: "secret", extra: map[string]any{"secret_arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:x"}, ok: true},
		{name: "bad secret", extra: map[string]any{"secret_arn": "arn:aws:s3:::bucket"}},
		{name: "bad database", extra: map[string]any{"database": "dev; drop"}},
		{name: "lineage days", extra: map[string]any{"table_lineage_days": 31}},
		{name: "tools cluster", extra: map[string]any{"tools": map[string]any{"clusters": []any{"Bad_Id"}}}},
		{name: "tools schema", extra: map[string]any{"tools": map[string]any{"schemas": []any{"analytics"}}}},
		{name: "tools ok", extra: map[string]any{"tools": map[string]any{"clusters": []any{"analytics-prod"}, "schemas": []any{"analytics.public"}}}, ok: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := clusterConfig(c.extra)
			if c.drop != "" {
				delete(raw, c.drop)
			}
			_, err := s.Validate(raw)
			if c.ok {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
	wg := clusterConfig(map[string]any{"workgroup_name": "reporting", "db_user": "marmot"})
	delete(wg, "cluster_identifier")
	_, err := s.Validate(wg)
	assert.Error(t, err, "a database user is for provisioned clusters only")
}

func TestLoadConfigDefaults(t *testing.T) {
	c, err := loadConfig(clusterConfig(map[string]any{"database": "", "include_columns": false}))
	require.NoError(t, err)
	assert.Equal(t, "dev", c.Database)
	assert.Equal(t, "dev", c.QueryDatabase)
	assert.Equal(t, 7, c.TableLineageDays)
	assert.False(t, c.IncludeColumns)
	assert.True(t, c.IncludeExternalTables)
	assert.True(t, c.DiscoverViewLineage)
	assert.False(t, c.TableLineage)
}

func TestFederatedSignIn(t *testing.T) {
	raw := pluginsdk.RawConfig{
		"cluster_identifier": "analytics-prod",
		"credentials":        map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1"},
	}
	out, err := (&Source{}).Validate(raw)
	require.NoError(t, err)
	assert.Equal(t, "sts.amazonaws.com", pluginsdk.Audience(out))

	raw["credentials"] = map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1", "id": "AKID", "secret": "s"}
	_, err = (&Source{}).Validate(raw)
	assert.Error(t, err, "a role excludes static keys")
}

func TestViewQuery(t *testing.T) {
	assert.Equal(t, "select a from public.t", viewQuery("create view v as select a from public.t with no schema binding;"))
	assert.Equal(t, "select day from t group by 1", viewQuery("CREATE MATERIALIZED VIEW mv BACKUP NO AUTO REFRESH YES AS select day from t group by 1;"))
	assert.Equal(t, "SELECT t.a FROM t;"[:len("SELECT t.a FROM t")], viewQuery(" SELECT t.a FROM t;"))
	assert.Equal(t, "e2e-lake", s3Bucket("s3://e2e-lake/events/"))
	assert.Equal(t, "", s3Bucket("https://example.com/x"))
}

// The materialised view aggregates, so its columns are expressions; the late-binding view passes columns through.
func TestViewColumnLineage(t *testing.T) {
	f := newFake()
	seedWarehouse(f)
	res, err := f.source().Discover(context.Background(), clusterConfig(nil))
	require.NoError(t, err)
	edges := edgeSet(res)
	mv := edges["mrn://asset/table/redshift/analytics.public.orders -DEPENDS_ON-> mrn://asset/view/redshift/analytics.public.daily_sales"]
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"ordered_at"}, ToColumn: "day", Transform: "expression", Confidence: 1},
		{FromColumns: []string{"amount"}, ToColumn: "total", Transform: "expression", Confidence: 1},
	}, mv.ColumnLineage)
	lb := edges["mrn://asset/table/redshift/analytics.public.orders -DEPENDS_ON-> mrn://asset/view/redshift/analytics.public.orders_lb"]
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"order_id"}, ToColumn: "order_id", Confidence: 1},
		{FromColumns: []string{"customer_id"}, ToColumn: "customer_id", Confidence: 1},
	}, lb.ColumnLineage)
}
