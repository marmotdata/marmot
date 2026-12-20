package looker

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWarehouseTableFor(t *testing.T) {
	snow := dbConnection{Database: "ANALYTICS", Schema: "PUBLIC"}
	bq := dbConnection{Host: "kelp-prod", Database: "sales"}
	pg := dbConnection{Host: "PG.internal", Port: "6432", Database: "shop"}
	tests := []struct {
		name, dialect string
		conn          dbConnection
		table         string
		want          string
	}{
		{"snowflake three levels", "snowflake", snow, "RAW.SALES.ORDERS", "mrn://asset/table/snowflake/raw.sales.orders"},
		{"snowflake schema and table", "snowflake", snow, "marts.orders", "mrn://asset/table/snowflake/analytics.marts.orders"},
		{"snowflake table only", "snowflake", snow, "orders", "mrn://asset/table/snowflake/analytics.public.orders"},
		{"snowflake quoted", "snowflake", snow, `"MARTS"."Order Lines"`, "mrn://asset/table/snowflake/analytics.marts.order-lines"},
		{"bigquery backticked path", "bigquery_standard_sql", bq, "`kelp-prod.sales.orders`", "mrn://asset/table/bigquery/kelp-prod.sales.orders"},
		{"bigquery dataset and table", "bigquery_standard_sql", bq, "marts.orders", "mrn://asset/table/bigquery/kelp-prod.marts.orders"},
		{"bigquery table only", "bigquery_standard_sql", bq, "orders", "mrn://asset/table/bigquery/kelp-prod.sales.orders"},
		{"bigquery legacy", "bigquery_legacy_sql", bq, "[other:marts.orders]", "mrn://asset/table/bigquery/other.marts.orders"},
		{"databricks", "databricks", dbConnection{}, "main.sales.orders", "mrn://asset/table/unity-catalog/main.sales.orders"},
		{"postgres default schema", "postgres", pg, "orders", "mrn://asset/table/postgresql@host=pg.internal:6432/shop.public.orders"},
		{"postgres schema", "postgres", pg, "marts.orders", "mrn://asset/table/postgresql@host=pg.internal:6432/shop.marts.orders"},
		{"redshift default port", "redshift", dbConnection{Host: "rs.example.com", Database: "dev"}, "marts.orders", "mrn://asset/table/redshift@host=rs.example.com:5439/dev.marts.orders"},
		{"sql server brackets", "mssql_2008", dbConnection{Host: "sql.example.com", Database: "erp"}, "[sales].[orders]", "mrn://asset/table/sql-server@host=sql.example.com:1433/erp.sales.orders"},
		{"sql server default schema", "mssql", dbConnection{Host: "sql.example.com", Database: "erp"}, "orders", "mrn://asset/table/sql-server@host=sql.example.com:1433/erp.dbo.orders"},
		{"mysql", "mysql_8", dbConnection{Host: "db.example.com", Database: "shop"}, "orders", "mrn://asset/table/mysql@host=db.example.com:3306/shop.orders"},
		{"mysql database given", "mysql", dbConnection{Host: "db.example.com"}, "crm.accounts", "mrn://asset/table/mysql@host=db.example.com:3306/crm.accounts"},
		{"mariadb", "mariadb", dbConnection{Host: "db.example.com", Database: "shop"}, "orders", "mrn://asset/table/mariadb@host=db.example.com:3306/shop.orders"},
		{"clickhouse", "clickhouse", dbConnection{Host: "ch", Database: "events"}, "clicks", "mrn://asset/table/clickhouse/events.clicks"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wt, ok := warehouseTableFor(tt.dialect, tt.conn, tt.table)
			assert.True(t, ok)
			assert.Equal(t, tt.want, tableMRN(wt, ""))
		})
	}
}

func TestWarehouseTableForRefuses(t *testing.T) {
	snow := dbConnection{Database: "ANALYTICS"}
	for name, c := range map[string]struct {
		dialect, table string
		conn           dbConnection
	}{
		"liquid":                 {"snowflake", "{{ _user_attributes['schema'] }}.orders", snow},
		"substitution":           {"snowflake", "${orders.SQL_TABLE_NAME}", snow},
		"subquery":               {"postgres", "(select * from orders)", dbConnection{Database: "shop"}},
		"snowflake needs schema": {"snowflake", "orders", snow},
		"too many levels":        {"postgres", "a.b.c.d", dbConnection{Database: "shop"}},
		"databricks two levels":  {"databricks", "sales.orders", dbConnection{Database: "x"}},
		"no database":            {"postgres", "public.orders", dbConnection{}},
		"unknown dialect":        {"vertica", "a.b", dbConnection{Database: "x"}},
		"unbalanced quote":       {"snowflake", `"MARTS.orders`, snow},
		"empty level":            {"snowflake", "a..b", snow},
	} {
		_, ok := warehouseTableFor(c.dialect, c.conn, c.table)
		assert.False(t, ok, name)
	}
}

func TestTableMRNZone(t *testing.T) {
	wt := warehouseTable{Provider: "PostgreSQL", Path: []string{"shop", "public", "orders"}, Host: "pg:5432"}
	assert.Equal(t, "mrn://asset/table/postgresql@prod/shop.public.orders", tableMRN(wt, "prod"))
}
