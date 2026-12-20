package cube

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWarehouseTableFor(t *testing.T) {
	pg := warehouse{Type: "postgres", Host: "PG.internal", Port: "6432", Database: "shop"}
	tests := []struct {
		name  string
		w     warehouse
		table string
		want  string
	}{
		{"snowflake three levels", warehouse{Type: "snowflake", Database: "ANALYTICS"}, "RAW.SALES.ORDERS", "mrn://asset/table/snowflake/raw.sales.orders"},
		{"snowflake schema and table", warehouse{Type: "snowflake", Database: "ANALYTICS"}, "marts.orders", "mrn://asset/table/snowflake/analytics.marts.orders"},
		{"snowflake quoted", warehouse{Type: "snowflake", Database: "ANALYTICS"}, `"MARTS"."Order Lines"`, "mrn://asset/table/snowflake/analytics.marts.order-lines"},
		{"bigquery backticked path", warehouse{Type: "bigquery", Database: "kelp-prod"}, "`kelp-prod.sales.orders`", "mrn://asset/table/bigquery/kelp-prod.sales.orders"},
		{"bigquery dataset and table", warehouse{Type: "bigquery", Database: "kelp-prod"}, "marts.orders", "mrn://asset/table/bigquery/kelp-prod.marts.orders"},
		{"databricks three levels", warehouse{Type: "databricks-jdbc"}, "main.sales.orders", "mrn://asset/table/unity-catalog/main.sales.orders"},
		{"databricks catalog from config", warehouse{Type: "databricks-jdbc", Database: "main"}, "sales.orders", "mrn://asset/table/unity-catalog/main.sales.orders"},
		{"postgres default schema", pg, "orders", "mrn://asset/table/postgresql@host=pg.internal:6432/shop.public.orders"},
		{"postgres schema", pg, "marts.orders", "mrn://asset/table/postgresql@host=pg.internal:6432/shop.marts.orders"},
		{"postgres default port", warehouse{Type: "postgres", Host: "db", Database: "shop"}, "orders", "mrn://asset/table/postgresql@host=db:5432/shop.public.orders"},
		{"postgres no host", warehouse{Type: "postgres", Database: "shop"}, "orders", "mrn://asset/table/postgresql/shop.public.orders"},
		{"redshift default port", warehouse{Type: "redshift", Host: "rs.example.com", Database: "dev"}, "marts.orders", "mrn://asset/table/redshift@host=rs.example.com:5439/dev.marts.orders"},
		{"sql server brackets", warehouse{Type: "mssql", Host: "sql.example.com", Database: "erp"}, "[sales].[orders]", "mrn://asset/table/sql-server@host=sql.example.com:1433/erp.sales.orders"},
		{"sql server default schema", warehouse{Type: "mssql", Host: "sql.example.com", Database: "erp"}, "orders", "mrn://asset/table/sql-server@host=sql.example.com:1433/erp.dbo.orders"},
		{"mysql", warehouse{Type: "mysql", Host: "db.example.com", Database: "shop"}, "orders", "mrn://asset/table/mysql@host=db.example.com:3306/shop.orders"},
		{"mysql database given", warehouse{Type: "mysql", Host: "db.example.com"}, "`crm`.`accounts`", "mrn://asset/table/mysql@host=db.example.com:3306/crm.accounts"},
		{"clickhouse", warehouse{Type: "clickhouse", Host: "ch", Database: "events"}, "clicks", "mrn://asset/table/clickhouse/events.clicks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wt, ok := warehouseTableFor(tt.w, tt.table)
			assert.True(t, ok)
			assert.Equal(t, tt.want, tableMRN(wt, ""))
		})
	}
}

func TestWarehouseTableForRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		w     warehouse
		table string
	}{
		"subquery":               {warehouse{Type: "postgres", Database: "shop"}, "(select * from orders)"},
		"snowflake needs schema": {warehouse{Type: "snowflake", Database: "A"}, "orders"},
		"too many levels":        {warehouse{Type: "postgres", Database: "shop"}, "a.b.c.d"},
		"databricks no catalog":  {warehouse{Type: "databricks-jdbc"}, "sales.orders"},
		"no database":            {warehouse{Type: "postgres"}, "public.orders"},
		"unknown type":           {warehouse{Type: "vertica", Database: "x"}, "a.b"},
		"no type":                {warehouse{Database: "x"}, "a.b"},
		"unbalanced quote":       {warehouse{Type: "snowflake", Database: "A"}, `"MARTS.orders`},
		"empty level":            {warehouse{Type: "snowflake", Database: "A"}, "a..b"},
		"template":               {warehouse{Type: "postgres", Database: "shop"}, "${orders}"},
	} {
		_, ok := warehouseTableFor(c.w, c.table)
		assert.False(t, ok, name)
	}
}

func TestTableMRNZone(t *testing.T) {
	wt := warehouseTable{Provider: "PostgreSQL", Path: []string{"shop", "public", "orders"}, Host: "pg:5432"}
	assert.Equal(t, "mrn://asset/table/postgresql@prod/shop.public.orders", tableMRN(wt, "prod"))
}
