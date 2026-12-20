package lightdash

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWarehouseTableFor(t *testing.T) {
	pg := warehouseConnection{Type: "postgres", Host: "PG.internal", Port: float64(6432)}
	rs := warehouseConnection{Type: "redshift", Host: "rs.example.com"}
	rel := relation{Database: "analytics", Schema: "marts", Name: "orders"}
	tests := []struct {
		name, warehouse string
		conn            warehouseConnection
		rel             relation
		want            string
	}{
		{"snowflake", "snowflake", warehouseConnection{}, relation{"ANALYTICS", "MARTS", "ORDERS"}, "mrn://asset/table/snowflake/analytics.marts.orders"},
		{"bigquery", "bigquery", warehouseConnection{}, relation{"kelp-prod", "sales", "orders"}, "mrn://asset/table/bigquery/kelp-prod.sales.orders"},
		{"databricks", "databricks", warehouseConnection{}, relation{"main", "sales", "orders"}, "mrn://asset/table/unity-catalog/main.sales.orders"},
		{"postgres", "postgres", pg, rel, "mrn://asset/table/postgresql@host=pg.internal:6432/analytics.marts.orders"},
		{"postgres default port", "postgres", warehouseConnection{Host: "db"}, rel, "mrn://asset/table/postgresql@host=db:5432/analytics.marts.orders"},
		{"postgres no host", "postgres", warehouseConnection{}, rel, "mrn://asset/table/postgresql/analytics.marts.orders"},
		{"redshift", "redshift", rs, rel, "mrn://asset/table/redshift@host=rs.example.com:5439/analytics.marts.orders"},
		{"trino", "trino", warehouseConnection{Host: "trino"}, relation{"hive", "sales", "orders"}, "mrn://asset/table/trino/hive.sales.orders"},
		{"clickhouse", "clickhouse", warehouseConnection{Host: "ch"}, relation{"", "events", "clicks"}, "mrn://asset/table/clickhouse/events.clicks"},
		{"athena default catalog", "athena", warehouseConnection{}, relation{"awsdatacatalog", "shop", "orders"}, "mrn://asset/table/glue/shop.orders"},
		{"athena other catalog", "athena", warehouseConnection{}, relation{"lake", "shop", "orders"}, "mrn://asset/table/glue/lake.shop.orders"},
		{"duckdb", "duckdb", warehouseConnection{}, relation{"jaffle", "main", "orders"}, "mrn://asset/table/duckdb/jaffle.main.orders"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wt, ok := warehouseTableFor(tt.warehouse, tt.conn, tt.rel)
			assert.True(t, ok)
			assert.Equal(t, tt.want, tableMRN(wt, ""))
		})
	}
}

func TestWarehouseTableForRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		warehouse string
		rel       relation
	}{
		"snowflake needs a database": {"snowflake", relation{"", "marts", "orders"}},
		"bigquery needs a dataset":   {"bigquery", relation{"p", "", "orders"}},
		"no name":                    {"postgres", relation{"a", "b", ""}},
		"clickhouse needs a db":      {"clickhouse", relation{"", "", "clicks"}},
		"unknown warehouse":          {"spark", relation{"a", "b", "c"}},
	} {
		_, ok := warehouseTableFor(c.warehouse, warehouseConnection{}, c.rel)
		assert.False(t, ok, name)
	}
}

func TestTableMRNZone(t *testing.T) {
	wt := warehouseTable{Provider: "PostgreSQL", Path: []string{"shop", "public", "orders"}, Host: "pg:5432"}
	assert.Equal(t, "mrn://asset/table/postgresql@prod/shop.public.orders", tableMRN(wt, "prod"))
}

func TestDBTModelMRN(t *testing.T) {
	assert.Equal(t, "mrn://asset/model/dbt/jaffle.marts.orders", dbtModelMRN(relation{"jaffle", "marts", "orders"}, ""))
	assert.Equal(t, "mrn://asset/model/dbt@dbt/events.clicks", dbtModelMRN(relation{"", "events", "clicks"}, "dbt"))
}

func TestTableRelation(t *testing.T) {
	r, ok := tableRelation(compiledTable{Name: "orders", Database: "jaffle", Schema: "marts", SQLTable: `"jaffle"."marts"."fct_orders"`}, false)
	assert.True(t, ok)
	assert.Equal(t, relation{"jaffle", "marts", "fct_orders"}, r)

	r, ok = tableRelation(compiledTable{Name: "orders", SQLTable: "`kelp-prod.sales.orders_v2`"}, true)
	assert.True(t, ok)
	assert.Equal(t, relation{"kelp-prod", "sales", "orders_v2"}, r)

	r, ok = tableRelation(compiledTable{Name: "orders", Database: "a", Schema: "b"}, false)
	assert.True(t, ok)
	assert.Equal(t, relation{"a", "b", "orders"}, r)

	_, ok = tableRelation(compiledTable{Name: "v", SQLTable: "(select 1)"}, false)
	assert.False(t, ok, "a virtual explore's subquery is not a table")
	_, ok = tableRelation(compiledTable{Name: "v", SQLTable: `"a"."b"."c"."d"`}, false)
	assert.False(t, ok)
}
