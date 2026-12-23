package snowflake

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const created = "1700000000.000000000"

// seedAccount gives the fake an account with one catalogued database, SHOP, a system database and a database outside scope.
func seedAccount(f *fakeSnowflake) {
	f.results["databases"] = tbl("created_on:timestamp_ltz,name,owner,comment,kind,origin,retention_time",
		r(created, "SHOP", "SYSADMIN", "Web shop", "STANDARD", "", "1"),
		r(created, "SNOWFLAKE", "", "", "APPLICATION", "SNOWFLAKE.ACCOUNT_USAGE", "1"),
		r(created, "SCRATCH", "SYSADMIN", "", "STANDARD", "", "1"),
	)
	f.results["schemata@SHOP"] = tbl("SCHEMA_NAME,SCHEMA_OWNER,IS_TRANSIENT,IS_MANAGED_ACCESS,CREATED:timestamp_ltz,COMMENT",
		r("SALES", "SYSADMIN", "NO", "NO", created, "Orders and customers"),
	)
	f.results["tables@SHOP"] = tbl("TABLE_SCHEMA,TABLE_NAME,TABLE_OWNER,TABLE_TYPE,IS_TRANSIENT,IS_DYNAMIC,IS_ICEBERG,CLUSTERING_KEY,ROW_COUNT:fixed,BYTES:fixed,RETENTION_TIME:fixed,CREATED:timestamp_ltz,COMMENT",
		r("SALES", "ORDERS", "SYSADMIN", "BASE TABLE", "NO", "NO", "NO", null, "42", "4096", "1", created, "One row per order"),
		r("SALES", "DAILY", "SYSADMIN", "BASE TABLE", "NO", "YES", "NO", null, "3", "512", "1", created, null),
		r("SALES", "ORDER_TOTALS", "SYSADMIN", "MATERIALIZED VIEW", "NO", "NO", "NO", null, "3", "512", "1", created, null),
	)
	f.results["views@SHOP"] = tbl("TABLE_SCHEMA,TABLE_NAME,TABLE_OWNER,VIEW_DEFINITION,IS_SECURE,CREATED:timestamp_ltz,COMMENT",
		r("SALES", "BIG_ORDERS", "SYSADMIN", "create view BIG_ORDERS as select * from ORDERS where AMOUNT > 100", "NO", created, "Orders over 100"),
	)
	f.results["columns@SHOP"] = tbl("TABLE_SCHEMA,TABLE_NAME,COLUMN_NAME,ORDINAL_POSITION:fixed,DATA_TYPE,CHARACTER_MAXIMUM_LENGTH:fixed,NUMERIC_PRECISION:fixed,NUMERIC_SCALE:fixed,IS_NULLABLE,COLUMN_DEFAULT,COMMENT",
		r("SALES", "ORDERS", "ID", "1", "NUMBER", null, "38", "0", "NO", null, "Order id"),
		r("SALES", "ORDERS", "EMAIL", "2", "TEXT", "200", null, null, "YES", null, null),
		r("SALES", "ORDERS", "AMOUNT", "3", "NUMBER", null, "10", "2", "YES", null, null),
		r("SALES", "DAILY", "DAY", "1", "DATE", null, null, null, "YES", null, null),
		r("SALES", "BIG_ORDERS", "ID", "1", "NUMBER", null, "38", "0", "YES", null, null),
	)
	f.results["primary_keys@SHOP"] = tbl("database_name,schema_name,table_name,column_name", r("SHOP", "SALES", "ORDERS", "ID"))
	f.results["dynamic_tables@SHOP"] = tbl("name,database_name,schema_name,target_lag,refresh_mode,warehouse,scheduling_state,text",
		r("DAILY", "SHOP", "SALES", "1 hour", "INCREMENTAL", "ETL_WH", "RUNNING", "create dynamic table DAILY as select ..."),
	)
	f.results["stages@SHOP"] = tbl("created_on:timestamp_ltz,name,database_name,schema_name,url,type,cloud,region,storage_integration,owner,comment",
		r(created, "LANDING", "SHOP", "SALES", "s3://shop-landing/", "EXTERNAL", "AWS", "eu-west-1", "S3_INT", "SYSADMIN", null),
	)
	f.results["pipes@SHOP"] = tbl("PIPE_SCHEMA,PIPE_NAME,PIPE_OWNER,DEFINITION,IS_AUTOINGEST_ENABLED,NOTIFICATION_CHANNEL_NAME,PATTERN,CREATED:timestamp_ltz,COMMENT",
		r("SALES", "LOAD_ORDERS", "SYSADMIN", "COPY INTO orders FROM @landing/orders/ FILE_FORMAT = (TYPE = JSON)", "YES", null, null, created, null),
	)
	f.results["streams@SHOP"] = tbl("created_on:timestamp_ltz,name,database_name,schema_name,owner,comment,table_name,source_type,type,mode",
		r(created, "ORDERS_CHANGES", "SHOP", "SALES", "SYSADMIN", null, "SHOP.SALES.ORDERS", "Table", "DELTA", "DEFAULT"),
	)
	f.results["tasks@SHOP"] = tbl("created_on:timestamp_ltz,name,database_name,schema_name,owner,comment,warehouse,schedule,predecessors,state,definition,condition",
		r(created, "ROLLUP", "SHOP", "SALES", "SYSADMIN", null, "ETL_WH", "USING CRON 0 * * * * UTC", "[]", "started", "insert into DAILY select ...", null),
		r(created, "NOTIFY", "SHOP", "SALES", "SYSADMIN", null, "ETL_WH", null, `["SHOP.SALES.ROLLUP"]`, "started", "call notify()", null),
	)
	f.results["functions@SHOP"] = tbl("ROUTINE_SCHEMA,ROUTINE_NAME,ARGUMENT_SIGNATURE,DATA_TYPE,ROUTINE_LANGUAGE,ROUTINE_OWNER,IS_SECURE,IS_EXTERNAL,CREATED:timestamp_ltz,COMMENT",
		r("SALES", "TAX", "(AMOUNT NUMBER)", "NUMBER(38,2)", "SQL", "SYSADMIN", "NO", "NO", created, null),
	)
	f.results["warehouses"] = tbl("name,state,type,size,min_cluster_count,max_cluster_count,running,queued,auto_suspend,auto_resume,resource_monitor,scaling_policy,owner,comment,created_on:timestamp_ltz",
		r("ETL_WH", "STARTED", "STANDARD", "X-Small", "1", "1", "2", "0", "60", "true", "null", "STANDARD", "SYSADMIN", null, created),
	)
	f.results["tag_references"] = tbl("TAG_DATABASE,TAG_SCHEMA,TAG_NAME,TAG_VALUE,OBJECT_DATABASE,OBJECT_SCHEMA,OBJECT_NAME,DOMAIN,COLUMN_NAME",
		r("GOV", "TAGS", "PII", "email", "SHOP", "SALES", "ORDERS", "COLUMN", "EMAIL"),
		r("GOV", "TAGS", "DOMAIN", "sales", "SHOP", "SALES", "ORDERS", "TABLE", null),
		r("GOV", "TAGS", "COST_CENTRE", "data", null, null, "ETL_WH", "WAREHOUSE", null),
		r("GOV", "TAGS", "DOMAIN", "other", "SCRATCH", "X", "Y", "TABLE", null),
	)
	f.results["object_dependencies"] = tbl("REFERENCED_DATABASE,REFERENCED_SCHEMA,REFERENCED_OBJECT_NAME,REFERENCING_DATABASE,REFERENCING_SCHEMA,REFERENCING_OBJECT_NAME",
		r("SHOP", "SALES", "ORDERS", "SHOP", "SALES", "BIG_ORDERS"),
		r("SHOP", "SALES", "ORDERS", "SHOP", "SALES", "ORDER_TOTALS"),
		r("SCRATCH", "X", "Y", "SHOP", "SALES", "BIG_ORDERS"),
	)
	f.results["access_history"] = tbl("SOURCE_NAME,TARGET_NAME,TASK_DATABASE,TASK_SCHEMA,TASK_NAME",
		r("SHOP.SALES.BIG_ORDERS", "SHOP.SALES.ORDERS", null, null, null),
		r("SHOP.SALES.ORDERS", "SHOP.SALES.DAILY", "SHOP", "SALES", "ROLLUP"),
		r("SHOP.SALES.ORDERS", "SHOP.SALES.ORDERS", null, null, null),
		r("SCRATCH.X.Y", "SHOP.SALES.ORDERS", null, null, null),
	)
	f.results["column_lineage"] = tbl("TARGET_NAME,TARGET_COLUMN,SOURCE_NAME,SOURCE_COLUMN",
		r("SHOP.SALES.ORDERS", "AMOUNT", "SHOP.SALES.BIG_ORDERS", "ID"),
		r("SHOP.SALES.ORDERS", "ID", "SHOP.SALES.BIG_ORDERS", "ID"),
	)
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestDiscoverCataloguesTheAccount(t *testing.T) {
	f := newFake(t)
	seedAccount(f)

	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}))
	require.NoError(t, err)

	const p = "mrn://asset/"
	assets := byMRN(res)
	var names []string
	for m := range assets {
		names = append(names, m)
	}
	sort.Strings(names)
	assert.Equal(t, []string{
		p + "database/snowflake/shop",
		p + "function/snowflake/shop.sales.tax(amount-number)",
		p + "pipe/snowflake/shop.sales.load_orders",
		p + "schema/snowflake/shop.sales",
		p + "stage/snowflake/shop.sales.landing",
		p + "stream/snowflake/shop.sales.orders_changes",
		p + "table/snowflake/shop.sales.daily",
		p + "table/snowflake/shop.sales.orders",
		p + "task/snowflake/shop.sales.notify",
		p + "task/snowflake/shop.sales.rollup",
		p + "view/snowflake/shop.sales.big_orders",
		p + "view/snowflake/shop.sales.order_totals",
		p + "warehouse/snowflake/etl_wh",
	}, names)

	orders := assets[p+"table/snowflake/shop.sales.orders"]
	assert.Equal(t, "ORDERS", *orders.Name)
	assert.Equal(t, "One row per order", *orders.Description)
	assert.Equal(t, "table", orders.Metadata["object_type"])
	assert.Equal(t, map[string]any{"GOV.TAGS.DOMAIN": "sales"}, orders.Metadata["tags"])
	assert.Equal(t, "2023-11-14T22:13:20Z", orders.Metadata["created"])
	assert.NotContains(t, orders.Metadata, "row_count", "row counts drift, so they are statistics")

	cols := orders.Schema["columns"]
	assert.JSONEq(t, `[
		{"column_name":"ID","data_type":"NUMBER(38,0)","is_nullable":false,"is_primary_key":true,"description":"Order id"},
		{"column_name":"EMAIL","data_type":"VARCHAR(200)","is_nullable":true,"tags":{"GOV.TAGS.PII":"email"}},
		{"column_name":"AMOUNT","data_type":"NUMBER(10,2)","is_nullable":true}
	]`, cols)

	daily := assets[p+"table/snowflake/shop.sales.daily"]
	assert.Equal(t, "dynamic_table", daily.Metadata["object_type"])
	assert.Equal(t, "1 hour", daily.Metadata["target_lag"])
	assert.Equal(t, "ETL_WH", daily.Metadata["warehouse"])

	assert.Equal(t, "materialized_view", assets[p+"view/snowflake/shop.sales.order_totals"].Metadata["object_type"])
	big := assets[p+"view/snowflake/shop.sales.big_orders"]
	assert.Equal(t, "view", big.Metadata["object_type"])
	assert.Equal(t, "sql", *big.QueryLanguage)

	wh := assets[p+"warehouse/snowflake/etl_wh"]
	assert.Equal(t, "X-Small", wh.Metadata["size"])
	assert.Equal(t, map[string]any{"GOV.TAGS.COST_CENTRE": "data"}, wh.Metadata["tags"])
	assert.NotContains(t, wh.Metadata, "state", "a warehouse's state changes all the time")
	assert.NotContains(t, wh.Metadata, "resource_monitor")

	fn := assets[p+"function/snowflake/shop.sales.tax(amount-number)"]
	assert.Equal(t, "TAX(AMOUNT NUMBER)", *fn.Name)
	assert.Equal(t, "TAX", fn.Metadata["routine_name"])

	tables := p + "table/snowflake/shop.sales."
	views := p + "view/snowflake/shop.sales."
	assert.Equal(t, []string{
		p + "database/snowflake/shop -CONTAINS-> " + p + "schema/snowflake/shop.sales",
		p + "pipe/snowflake/shop.sales.load_orders -PRODUCES-> " + tables + "orders",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + p + "function/snowflake/shop.sales.tax(amount-number)",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + p + "pipe/snowflake/shop.sales.load_orders",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + p + "stage/snowflake/shop.sales.landing",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + p + "stream/snowflake/shop.sales.orders_changes",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + tables + "daily",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + tables + "orders",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + p + "task/snowflake/shop.sales.notify",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + p + "task/snowflake/shop.sales.rollup",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + views + "big_orders",
		p + "schema/snowflake/shop.sales -CONTAINS-> " + views + "order_totals",
		p + "stage/snowflake/shop.sales.landing -FEEDS-> " + p + "pipe/snowflake/shop.sales.load_orders",
		tables + "orders -DEPENDS_ON-> " + views + "big_orders",
		tables + "orders -DEPENDS_ON-> " + views + "order_totals",
		tables + "orders -FEEDS-> " + p + "stream/snowflake/shop.sales.orders_changes",
		tables + "orders -FEEDS-> " + p + "task/snowflake/shop.sales.rollup",
		p + "task/snowflake/shop.sales.rollup -DEPENDS_ON-> " + p + "task/snowflake/shop.sales.notify",
		p + "task/snowflake/shop.sales.rollup -PRODUCES-> " + tables + "daily",
		views + "big_orders -FEEDS-> " + tables + "orders",
	}, edgeSet(res))

	for _, e := range res.Lineage {
		if e.Type == "FEEDS" && e.Source == views+"big_orders" {
			assert.Equal(t, []pluginsdk.ColumnEdge{
				{FromColumns: []string{"ID"}, ToColumn: "AMOUNT"},
				{FromColumns: []string{"ID"}, ToColumn: "ID"},
			}, e.ColumnLineage)
		}
	}

	assert.Contains(t, res.Statistics, pluginsdk.Statistic{AssetMRN: tables + "orders", MetricName: "asset.row_count", Value: 42})
	assert.Contains(t, res.Statistics, pluginsdk.Statistic{AssetMRN: tables + "orders", MetricName: "asset.size_bytes", Value: 4096})
	require.Len(t, res.ZoneBindings, 1)
	assert.Equal(t, "Snowflake", res.ZoneBindings[0].Provider)

	for _, req := range f.requests() {
		assert.NotEqual(t, "SCRATCH", req.Database, "databases outside the list are not read")
		assert.Equal(t, "PROGRAMMATIC_ACCESS_TOKEN", req.Header.Get("X-Snowflake-Authorization-Token-Type"))
		assert.Equal(t, "Bearer pat-secret", req.Header.Get("Authorization"))
		assert.Equal(t, "MARMOT_WH", req.Body.Warehouse)
		assert.Equal(t, "MARMOT_READER", req.Body.Role)
		assert.True(t, strings.HasPrefix(req.SQL, "/* marmot:"), "every statement carries a marker: %s", req.SQL)
	}
}

func TestDiscoverSkipsSystemDatabasesByDefault(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	res, err := testSource().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assets := byMRN(res)
	assert.Contains(t, assets, "mrn://asset/database/snowflake/scratch")
	assert.NotContains(t, assets, "mrn://asset/database/snowflake/snowflake")

	f2 := newFake(t)
	seedAccount(f2)
	res, err = testSource().Discover(context.Background(), f2.config(map[string]any{"exclude_system_databases": false}))
	require.NoError(t, err)
	assert.Contains(t, byMRN(res), "mrn://asset/database/snowflake/snowflake")
}

func TestDiscoverHonoursIncludeSwitches(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	_, err := testSource().Discover(context.Background(), f.config(map[string]any{
		"databases": []string{"SHOP"}, "include_stages": false, "include_pipes": false, "include_streams": false, "include_tasks": false,
		"include_dynamic_tables": false, "include_functions": false, "include_warehouses": false, "include_tags": false, "include_lineage": false,
	}))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"databases", "schemata", "tables", "views", "columns", "primary_keys", "foreign_keys"}, f.markers())
}

func TestDiscoverZonedMRNs(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}, "zone": "prod"}))
	require.NoError(t, err)
	assert.Contains(t, byMRN(res), "mrn://asset/table/snowflake@prod/shop.sales.orders")
	assert.Equal(t, "prod", res.ZoneBindings[0].Zone)
}

// A read that fails must fail the run, so a partial catalogue never withdraws what the failed read would have found.
func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, m := range []string{"databases", "tables", "columns", "tasks", "warehouses", "tag_references", "object_dependencies", "access_history", "column_lineage"} {
		t.Run(m, func(t *testing.T) {
			f := newFake(t)
			seedAccount(f)
			f.errors[m] = http.StatusUnprocessableEntity
			_, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "canned failure")
		})
	}
}

func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	cfg := f.config(map[string]any{"databases": []string{"SHOP"}})
	a, err := testSource().Discover(context.Background(), cfg)
	require.NoError(t, err)
	b, err := testSource().Discover(context.Background(), cfg)
	require.NoError(t, err)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	assert.JSONEq(t, string(ja), string(jb))
}

func TestCopyIntoParsing(t *testing.T) {
	cases := map[string][2]string{
		`COPY INTO orders FROM @landing/orders/`:                                                    {objectKey("DB", "S", "ORDERS"), objectKey("DB", "S", "LANDING")},
		`copy into RAW."Events" from (select $1 from @other.stg)`:                                   {objectKey("DB", "RAW", "Events"), objectKey("DB", "OTHER", "STG")},
		"copy into ETL.LOADED (PAYLOAD) from (select $1 from @ETL.STG) file_format = (type = json)": {objectKey("DB", "ETL", "LOADED"), objectKey("DB", "ETL", "STG")},
		"COPY INTO a.b.c\nFROM @x.y.z FILE_FORMAT = (TYPE = CSV)":                                   {objectKey("A", "B", "C"), objectKey("X", "Y", "Z")},
		`COPY INTO "My DB"."S"."T" FROM @"My DB"."S"."Stage One" PATTERN = '.*[.]csv'`:              {objectKey("My DB", "S", "T"), objectKey("My DB", "S", "Stage One")},
	}
	for def, want := range cases {
		g := copyInto.FindStringSubmatch(def)
		require.NotNil(t, g, def)
		assert.Equal(t, want[0], resolveSQLName(g[1]+g[2], "DB", "S"), def)
		assert.Equal(t, want[1], resolveSQLName(g[3]+g[4], "DB", "S"), def)
	}
}
