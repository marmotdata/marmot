package fivetran

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// One case per destination service, so a form changed in a warehouse plugin shows up here as one failing case.
func TestDestinationTable(t *testing.T) {
	db := map[string]any{"host": "WH.example.com", "port": float64(6543), "database": "analytics"}
	for _, tc := range []struct {
		service string
		cfg     map[string]any
		want    string
	}{
		{"snowflake", map[string]any{"host": "kelp.snowflakecomputing.com", "database": "analytics"}, "mrn://asset/table/snowflake/analytics.marts.orders"},
		{"big_query", map[string]any{"project_id": "kelp-prod"}, "mrn://asset/table/bigquery/kelp-prod.marts.orders"},
		{"managed_big_query", map[string]any{"project_id": "kelp-prod"}, "mrn://asset/table/bigquery/kelp-prod.marts.orders"},
		{"databricks", map[string]any{"catalog": "main", "server_host_name": "x.cloud.databricks.com"}, "mrn://asset/table/unity-catalog/main.marts.orders"},
		{"postgres_warehouse", db, "mrn://asset/table/postgresql@host=wh.example.com:6543/analytics.marts.orders"},
		{"postgres_rds_warehouse", map[string]any{"host": "wh", "database": "analytics"}, "mrn://asset/table/postgresql@host=wh:5432/analytics.marts.orders"},
		{"postgres_gcp_warehouse", db, "mrn://asset/table/postgresql@host=wh.example.com:6543/analytics.marts.orders"},
		{"aurora_postgres_warehouse", db, "mrn://asset/table/postgresql@host=wh.example.com:6543/analytics.marts.orders"},
		{"azure_postgres_warehouse", db, "mrn://asset/table/postgresql@host=wh.example.com:6543/analytics.marts.orders"},
		{"redshift", map[string]any{"host": "rs", "database": "analytics"}, "mrn://asset/table/redshift@host=rs:5439/analytics.marts.orders"},
		{"sql_server_warehouse", map[string]any{"host": "mssql", "database": "analytics"}, "mrn://asset/table/sql-server@host=mssql:1433/analytics.marts.orders"},
		{"sql_server_rds_warehouse", db, "mrn://asset/table/sql-server@host=wh.example.com:6543/analytics.marts.orders"},
		{"azure_sql_database", db, "mrn://asset/table/sql-server@host=wh.example.com:6543/analytics.marts.orders"},
		{"azure_sql_managed_db_warehouse", db, "mrn://asset/table/sql-server@host=wh.example.com:6543/analytics.marts.orders"},
		{"mysql_warehouse", map[string]any{"host": "my", "database": "ignored"}, "mrn://asset/table/mysql@host=my:3306/marts.orders"},
		{"mysql_rds_warehouse", map[string]any{"host": "my"}, "mrn://asset/table/mysql@host=my:3306/marts.orders"},
		{"aurora_warehouse", map[string]any{"host": "my"}, "mrn://asset/table/mysql@host=my:3306/marts.orders"},
		{"maria_warehouse", map[string]any{"host": "maria"}, "mrn://asset/table/mariadb@host=maria:3306/marts.orders"},
		{"maria_rds_warehouse", map[string]any{"host": "maria"}, "mrn://asset/table/mariadb@host=maria:3306/marts.orders"},
		{"clickhouse", map[string]any{}, "mrn://asset/table/clickhouse/marts.orders"},
	} {
		t.Run(tc.service, func(t *testing.T) {
			wt, ok := destinationTable(tc.service, tc.cfg, "marts", "orders")
			assert.True(t, ok)
			assert.Equal(t, tc.want, tableMRN(wt, ""))
		})
	}

	_, ok := destinationTable("snowflake", map[string]any{}, "marts", "orders")
	assert.False(t, ok, "without a database the table cannot be named")
	_, ok = destinationTable("milvus", map[string]any{}, "marts", "orders")
	assert.False(t, ok, "a destination Marmot has no plugin for gets no table")
}

func TestDestinationTableSnowflakeCase(t *testing.T) {
	wt, _ := destinationTable("snowflake", map[string]any{"database": "analytics"}, "marts", "orders")
	assert.Equal(t, []string{"ANALYTICS", "MARTS", "ORDERS"}, wt.Path, "Snowflake stores unquoted identifiers upper-case")
	assert.Equal(t, "mrn://asset/table/snowflake@snow-prod/analytics.marts.orders", tableMRN(wt, "snow-prod"))
}

func TestSourceTable(t *testing.T) {
	db := map[string]any{"host": "db", "database": "shop"}
	for _, tc := range []struct {
		service string
		want    string
	}{
		{"postgres", "mrn://asset/table/postgresql@host=db:5432/shop.public.orders"},
		{"postgres_rds", "mrn://asset/table/postgresql@host=db:5432/shop.public.orders"},
		{"aurora_postgres", "mrn://asset/table/postgresql@host=db:5432/shop.public.orders"},
		{"google_cloud_postgresql", "mrn://asset/table/postgresql@host=db:5432/shop.public.orders"},
		{"azure_postgres", "mrn://asset/table/postgresql@host=db:5432/shop.public.orders"},
		{"heroku_postgres", "mrn://asset/table/postgresql@host=db:5432/shop.public.orders"},
		{"mysql", "mrn://asset/table/mysql@host=db:3306/public.orders"},
		{"mysql_rds", "mrn://asset/table/mysql@host=db:3306/public.orders"},
		{"aurora", "mrn://asset/table/mysql@host=db:3306/public.orders"},
		{"google_cloud_mysql", "mrn://asset/table/mysql@host=db:3306/public.orders"},
		{"mysql_azure", "mrn://asset/table/mysql@host=db:3306/public.orders"},
		{"maria", "mrn://asset/table/mariadb@host=db:3306/public.orders"},
		{"sql_server", "mrn://asset/table/sql-server@host=db:1433/shop.public.orders"},
		{"azure_sql_db", "mrn://asset/table/sql-server@host=db:1433/shop.public.orders"},
		{"snowflake_db", "mrn://asset/table/snowflake/shop.public.orders"},
	} {
		t.Run(tc.service, func(t *testing.T) {
			st, ok := sourceTable(tc.service, db, "public", "orders")
			assert.True(t, ok)
			assert.Equal(t, tc.want, tableMRN(st, ""))
		})
	}
	_, ok := sourceTable("salesforce", map[string]any{}, "salesforce", "account")
	assert.False(t, ok, "a SaaS source has no table in Marmot")
}
