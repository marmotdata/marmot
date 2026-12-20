package powerbi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each upstream kind is named the way its own plugin names it; see the comment on tableMRN.
func TestTableMRNPerKind(t *testing.T) {
	cases := []struct {
		name string
		ref  tableRef
		want string
	}{
		{"SQL Server: database.schema.table with the server's host and default port", tableRef{Kind: kindSQLServer, Server: "SQL01.example.net", Database: "Sales", Schema: "dbo", Name: "Orders"},
			"mrn://asset/table/sql-server@host=sql01.example.net:1433/sales.dbo.orders"},
		{"SQL Server: a comma port is kept", tableRef{Kind: kindSQLServer, Server: "tcp:sql01,1435", Database: "Sales", Schema: "dbo", Name: "Orders"},
			"mrn://asset/table/sql-server@host=sql01:1435/sales.dbo.orders"},
		{"SQL Server: a named instance gives no host hint", tableRef{Kind: kindSQLServer, Server: `sql01\BI`, Database: "Sales", Schema: "dbo", Name: "Orders"},
			"mrn://asset/table/sql-server/sales.dbo.orders"},
		{"PostgreSQL: database.schema.table", tableRef{Kind: kindPostgreSQL, Server: "pg.example.net:5433", Database: "shop", Schema: "public", Name: "orders"},
			"mrn://asset/table/postgresql@host=pg.example.net:5433/shop.public.orders"},
		{"MySQL: database.table, the navigator's schema being the database", tableRef{Kind: kindMySQL, Server: "mysql.example.net", Database: "shop", Schema: "shop", Name: "orders"},
			"mrn://asset/table/mysql@host=mysql.example.net:3306/shop.orders"},
		{"Snowflake: database.schema.table as Snowflake stores it", tableRef{Kind: kindSnowflake, Server: "xy12345.snowflakecomputing.com", Database: "ANALYTICS", Schema: "PUBLIC", Name: "ORDERS"},
			"mrn://asset/table/snowflake/analytics.public.orders"},
		{"Databricks: Unity Catalog's catalog.schema.table", tableRef{Kind: kindDatabricks, Server: "adb-1.azuredatabricks.net", Database: "main", Schema: "sales", Name: "orders"},
			"mrn://asset/table/unity-catalog/main.sales.orders"},
		{"BigQuery: project.dataset.table", tableRef{Kind: kindBigQuery, Database: "kelp-prod", Schema: "sales", Name: "orders"},
			"mrn://asset/table/bigquery/kelp-prod.sales.orders"},
	}
	for _, c := range cases {
		got, ok := tableMRN(c.ref)
		assert.True(t, ok, c.name)
		assert.Equal(t, c.want, got, c.name)
	}
	_, ok := tableMRN(tableRef{Kind: "oracle", Database: "x", Schema: "y", Name: "z"})
	assert.False(t, ok, "a kind with no mapping is not named")
	_, ok = tableMRN(tableRef{Kind: kindSnowflake, Name: "ORDERS"})
	assert.False(t, ok, "a reference missing levels is not named")
}

func TestDatabaseMRNPerType(t *testing.T) {
	for typ, want := range map[string]string{
		"Sql":        "mrn://asset/database/sql-server@host=db.example.net:1433/sales",
		"PostgreSql": "mrn://asset/database/postgresql@host=db.example.net:5432/sales",
		"MySql":      "mrn://asset/database/mysql@host=db.example.net:3306/sales",
	} {
		got, ok := databaseMRN(typ, connectionDetails{Server: "db.example.net", Database: "Sales"})
		assert.True(t, ok, typ)
		assert.Equal(t, want, got, typ)
	}
	for _, typ := range []string{"Snowflake", "Databricks", "GoogleBigQuery", "Web", "File"} {
		_, ok := databaseMRN(typ, connectionDetails{Server: "x", Database: "y"})
		assert.False(t, ok, typ)
	}
	_, ok := databaseMRN("Sql", connectionDetails{Server: "x"})
	assert.False(t, ok, "no database, no asset")
}

func TestParseExpression(t *testing.T) {
	cases := map[string]tableRef{
		"let\n Source = Sql.Database(\"srv\", \"Sales\"),\n dbo_Orders = Source{[Schema=\"dbo\",Item=\"Orders\"]}[Data]\nin\n dbo_Orders":                                                                                                             {Kind: kindSQLServer, Server: "srv", Database: "Sales", Schema: "dbo", Name: "Orders"},
		"let Source = PostgreSQL.Database(\"pg:5432\", \"shop\"), t = Source{[Schema=\"public\", Item=\"order \"\"lines\"\"\"]}[Data] in t":                                                                                                           {Kind: kindPostgreSQL, Server: "pg:5432", Database: "shop", Schema: "public", Name: `order "lines"`},
		"let Source = MySQL.Database(\"mysql\", \"shop\", [ReturnSingleDatabase=true]), t = Source{[Schema=\"shop\",Item=\"orders\"]}[Data] in t":                                                                                                     {Kind: kindMySQL, Server: "mysql", Database: "shop", Schema: "shop", Name: "orders"},
		"let Source = GoogleBigQuery.Database(), #\"kelp-prod\" = Source{[Name=\"kelp-prod\"]}[Data], s = #\"kelp-prod\"{[Name=\"sales\",Kind=\"Schema\"]}[Data], t = s{[Name=\"orders\",Kind=\"Table\"]}[Data] in t":                                 {Kind: kindBigQuery, Database: "kelp-prod", Schema: "sales", Name: "orders"},
		"let Source = DatabricksMultiCloud.Catalogs(\"host\", \"/sql/1.0/warehouses/a\", []), c = Source{[Name=\"main\",Kind=\"Database\"]}[Data], s = c{[Name=\"sales\",Kind=\"Schema\"]}[Data], t = s{[Name=\"orders\",Kind=\"Table\"]}[Data] in t": {Kind: kindDatabricks, Server: "host", Database: "main", Schema: "sales", Name: "orders"},
	}
	for expr, want := range cases {
		got, ok := parseExpression(expr)
		require.True(t, ok, expr)
		assert.Equal(t, want, got, expr)
	}
	for _, expr := range []string{
		"let Source = Sql.Database(\"srv\", \"Sales\", [Query=\"select * from orders\"]) in Source",
		"let Source = Excel.Workbook(File.Contents(\"C:\\sales.xlsx\")) in Source",
		"let Source = Snowflake.Databases(\"acct\", \"wh\"), d = Source{[Name=\"SALES\",Kind=\"Database\"]}[Data] in d",
	} {
		_, ok := parseExpression(expr)
		assert.False(t, ok, expr)
	}
}

func TestResolveTableThroughASharedExpression(t *testing.T) {
	shared := map[string]string{
		"Revenues":      "let\n    Source = Sql.Database(\"sqlserver.database.windows.net\", \"DB\"),\n    RevenuesTable = Source{[Schema=\"DB_SCHEMA\",Item=\"DB_SCHEMA_ITEM\"]}[Data]\nin\n    RevenuesTable",
		"Quoted name":   "let Source = Snowflake.Databases(\"a\",\"w\"), d = Source{[Name=\"D\",Kind=\"Database\"]}[Data], s = d{[Name=\"S\",Kind=\"Schema\"]}[Data], t = s{[Name=\"T\",Kind=\"Table\"]}[Data] in t",
		"RevenuesParam": "\"value\" meta [IsParameterQuery=true]",
	}
	ref, ok := resolveTable("let\n    Source = Revenues,\n    Param = RevenuesParam\nin\n    Source", shared)
	require.True(t, ok)
	assert.Equal(t, tableRef{Kind: kindSQLServer, Server: "sqlserver.database.windows.net", Database: "DB", Schema: "DB_SCHEMA", Name: "DB_SCHEMA_ITEM"}, ref)

	ref, ok = resolveTable("let Source = #\"Quoted name\" in Source", shared)
	require.True(t, ok)
	assert.Equal(t, "T", ref.Name)

	_, ok = resolveTable("let Source = RevenuesParam in Source", shared)
	assert.False(t, ok)
}
