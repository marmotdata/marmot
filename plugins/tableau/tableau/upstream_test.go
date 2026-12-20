package tableau

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// One case per connection type, each naming the table the way the owning plugin does.
func TestUpstreamTableMRN(t *testing.T) {
	for _, tc := range []struct {
		name, connectionType, database, schema, table, host string
		port                                                int
		want                                                string
	}{
		{"postgres", "postgres", "shop", "public", "orders", "Warehouse.example.com", 5432, "mrn://asset/table/postgresql@host=warehouse.example.com:5432/shop.public.orders"},
		{"postgres default port", "postgres", "shop", "public", "orders", "warehouse.example.com", 0, "mrn://asset/table/postgresql@host=warehouse.example.com:5432/shop.public.orders"},
		{"postgres without host", "postgres", "shop", "public", "orders", "", 0, "mrn://asset/table/postgresql/shop.public.orders"},
		{"sqlserver", "sqlserver", "sales", "dbo", "orders", "sql.example.com", 1433, "mrn://asset/table/sql-server@host=sql.example.com:1433/sales.dbo.orders"},
		{"azure sql", "azure_sql_db", "sales", "dbo", "orders", "", 0, "mrn://asset/table/sql-server/sales.dbo.orders"},
		{"redshift", "redshift", "dev", "public", "events", "cluster.example.com", 5439, "mrn://asset/table/redshift@host=cluster.example.com:5439/dev.public.events"},
		{"mysql database as schema", "mysql", "shop", "", "orders", "", 0, "mrn://asset/table/mysql/shop.orders"},
		{"mysql schema wins", "mysql", "default", "shop", "orders", "", 0, "mrn://asset/table/mysql/shop.orders"},
		{"mariadb", "maria", "shop", "", "orders", "db.example.com", 3306, "mrn://asset/table/mariadb@host=db.example.com:3306/shop.orders"},
		{"oracle", "oracle", "ORCLPDB1", "SALES", "ORDERS", "", 0, "mrn://asset/table/oracle/orclpdb1.sales.orders"},
		{"snowflake", "snowflake", "ANALYTICS", "PUBLIC", "EVENTS", "xy12345.snowflakecomputing.com", 443, "mrn://asset/table/snowflake/analytics.public.events"},
		{"bigquery", "bigquery", "my-project", "sales", "orders", "", 0, "mrn://asset/table/bigquery/my-project.sales.orders"},
		{"databricks", "databricks", "main", "sales", "targets", "adb-1.azuredatabricks.net", 443, "mrn://asset/table/unity-catalog/main.sales.targets"},
		{"athena", "athena", "AwsDataCatalog", "logs", "requests", "", 0, "mrn://asset/table/glue/logs.requests"},
		{"unknown type", "excel-direct", "book", "", "Sheet1", "", 0, ""},
		{"no table", "postgres", "shop", "public", "", "", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, upstreamTableMRN(tc.connectionType, tc.database, tc.schema, tc.table, tc.host, tc.port))
		})
	}
}

func TestTableMRNUnbracketsAndFallsBackToDatabaseType(t *testing.T) {
	port := 1433
	got := tableMRN(gqlTable{Name: "[orders]", Schema: "[dbo]", Database: &gqlDatabase{Name: "sales", ConnectionType: "sqlserver", HostName: "sql.example.com", Port: &port}})
	assert.Equal(t, "mrn://asset/table/sql-server@host=sql.example.com:1433/sales.dbo.orders", got)
}
