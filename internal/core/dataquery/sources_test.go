package dataquery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuoteIdent(t *testing.T) {
	assert.Equal(t, "orders", quoteIdent("orders"))
	assert.Equal(t, `"Orders"`, quoteIdent("Orders"), "mixed case must be quoted to survive folding")
	assert.Equal(t, `"order lines"`, quoteIdent("order lines"))
	assert.Equal(t, `"a""b"`, quoteIdent(`a"b`), "embedded quotes are doubled")
}

func TestPostgresPreviewStatement(t *testing.T) {
	pg := sourceTableLocators["postgresql"]
	assert.Equal(t, "SELECT *\nFROM orders\nLIMIT 10",
		pg.statement(map[string]any{"schema": "public", "table_name": "orders"}, "orders"),
		"public needs no schema prefix")
	assert.Equal(t, "SELECT *\nFROM staging.\"Orders\"\nLIMIT 10",
		pg.statement(map[string]any{"schema": "staging", "table_name": "Orders"}, "Orders"))
	assert.Equal(t, map[string]string{"database": "shop"}, pg.metadata(map[string]any{"query_database": "shop"}))
	assert.Equal(t, map[string]string{"database": "postgres"}, pg.metadata(map[string]any{}),
		"the plugin queries the postgres database by default")
}

func TestTrinoPreviewStatement(t *testing.T) {
	trino := sourceTableLocators["trino"]
	assert.Equal(t, "SELECT *\nFROM postgresql.public.orders\nLIMIT 10",
		trino.statement(map[string]any{"catalog": "postgresql", "schema": "public", "table_name": "orders"}, "orders"))
}

// Each preview is written the way that engine names a table, checked against what the plugin's discovery records.
func TestPreviewStatementsPerDialect(t *testing.T) {
	cases := []struct {
		plugin string
		meta   map[string]any
		want   string
	}{
		{"timescale", map[string]any{"schema": "metrics", "table_name": "cpu"}, "SELECT *\nFROM metrics.cpu\nLIMIT 10"},
		{"cockroachdb", map[string]any{"schema": "public", "table_name": "orders"}, "SELECT *\nFROM orders\nLIMIT 10"},
		{"risingwave", map[string]any{"schema": "shop", "table_name": "order_totals"}, "SELECT *\nFROM shop.order_totals\nLIMIT 10"},
		{"redshift", map[string]any{"database": "analytics", "schema": "Sales", "table_name": "orders"}, "SELECT *\nFROM \"Sales\".orders\nLIMIT 10"},
		{"mysql", map[string]any{"database": "shop", "table_name": "order"}, "SELECT *\nFROM `shop`.`order`\nLIMIT 10"},
		{"mariadb", map[string]any{"database": "shop", "table_name": "we`ird"}, "SELECT *\nFROM `shop`.`we``ird`\nLIMIT 10"},
		{"clickhouse", map[string]any{"database": "analytics", "table_name": "Events"}, "SELECT *\nFROM analytics.\"Events\"\nLIMIT 10"},
		{"oracle", map[string]any{"schema": "HR", "table_name": "EMPLOYEES"}, "SELECT *\nFROM \"HR\".\"EMPLOYEES\"\nFETCH FIRST 10 ROWS ONLY"},
		{"oracle", map[string]any{"schema": "hr", "table_name": "orders"}, "SELECT *\nFROM \"hr\".\"orders\"\nFETCH FIRST 10 ROWS ONLY"},
		{"mssql", map[string]any{"database": "shop", "schema": "sales", "table_name": "orders"}, "SELECT TOP 10 *\nFROM [shop].[sales].[orders]"},
		{"mssql", map[string]any{"database": "shop", "schema": "dbo", "table_name": "we]ird"}, "SELECT TOP 10 *\nFROM [shop].[dbo].[we]]ird]"},
		{"sqlite", map[string]any{"table_name": "orders"}, "SELECT *\nFROM orders\nLIMIT 10"},
		{"duckdb", map[string]any{"schema": "main", "table_name": "orders"}, "SELECT *\nFROM orders\nLIMIT 10"},
		{"duckdb", map[string]any{"schema": "sales", "table_name": "revenue_by_country"}, "SELECT *\nFROM sales.revenue_by_country\nLIMIT 10"},
		{"bigquery", map[string]any{"project_id": "p-41j1", "dataset_id": "telemetry", "table_id": "tenants_daily"}, "SELECT *\nFROM `p-41j1.telemetry.tenants_daily`\nLIMIT 10"},
		{"bigquery", map[string]any{"project_id": "p", "dataset_id": "d", "table_id": "a`b"}, "SELECT *\nFROM `p.d.a\\`b`\nLIMIT 10"},
		{"databricks", map[string]any{"catalog": "shop", "schema": "sales", "table_name": "or`ders"}, "SELECT *\nFROM `shop`.`sales`.`or``ders`\nLIMIT 10"},
		{"salesforce", map[string]any{"object_name": "Invoice__c"}, "SELECT FIELDS(STANDARD)\nFROM Invoice__c\nLIMIT 10"},
		{"snowflake", map[string]any{"database": "ANALYTICS", "schema": "RAW", "table_name": "ORDERS"}, "SELECT *\nFROM \"ANALYTICS\".\"RAW\".\"ORDERS\"\nLIMIT 10"},
		{"snowflake", map[string]any{"database": "ANALYTICS", "schema": "raw", "table_name": "My \"T\""}, "SELECT *\nFROM \"ANALYTICS\".\"raw\".\"My \"\"T\"\"\"\nLIMIT 10"},
		{"dremio", map[string]any{"qualified_name": `"shop_pg"."sales"."orders"`}, "SELECT *\nFROM \"shop_pg\".\"sales\".\"orders\"\nLIMIT 10"},
		{"dremio", map[string]any{"qualified_name": `"s3"."a ""b"".csv"`}, "SELECT *\nFROM \"s3\".\"a \"\"b\"\".csv\"\nLIMIT 10"},
		{"dremio", map[string]any{"qualified_name": `"a"; DROP TABLE x; --"b"`}, ""},
		{"dremio", map[string]any{"qualified_name": "orders"}, ""},
		{"spanner", map[string]any{"table_name": "Orders", "dialect": "GOOGLE_STANDARD_SQL"}, "SELECT *\nFROM `Orders`\nLIMIT 10"},
		{"spanner", map[string]any{"schema": "billing", "table_name": "a`b", "dialect": "GOOGLE_STANDARD_SQL"}, "SELECT *\nFROM `billing`.`a\\`b`\nLIMIT 10"},
		{"spanner", map[string]any{"schema": "billing", "table_name": "entries", "dialect": "POSTGRESQL"}, "SELECT *\nFROM \"billing\".\"entries\"\nLIMIT 10"},
		{"neo4j", map[string]any{"database": "movies", "label": "Person"}, "USE `movies`\nMATCH (n:`Person`)\nRETURN n\nLIMIT 10"},
		{"neo4j", map[string]any{"database": "neo4j", "label": "Odd`Label"}, "USE `neo4j`\nMATCH (n:`Odd``Label`)\nRETURN n\nLIMIT 10"},
	}
	for _, c := range cases {
		locator, ok := sourceTableLocators[c.plugin]
		if assert.True(t, ok, c.plugin) {
			assert.Equal(t, c.want, locator.statement(c.meta, "ignored"), c.plugin)
		}
	}
}

// Sources only list the tables their queries can reach, defaulting the database as each plugin does.
func TestPreviewMetadataPins(t *testing.T) {
	assert.Equal(t, map[string]string{"database": "shop"}, sourceTableLocators["timescale"].metadata(map[string]any{"database": "shop"}),
		"timescale queries the discovered database when no query database is set")
	assert.Equal(t, map[string]string{"database": "postgres"}, sourceTableLocators["postgresql"].metadata(map[string]any{"database": "shop"}),
		"postgresql does not")
	assert.Equal(t, map[string]string{"database": "defaultdb"}, sourceTableLocators["cockroachdb"].metadata(map[string]any{}))
	assert.Equal(t, map[string]string{"database": "dev"}, sourceTableLocators["risingwave"].metadata(map[string]any{"database": "analytics"}),
		"risingwave queries query_database, else dev, never the discovery database")
	assert.Equal(t, map[string]string{"database": "reporting"}, sourceTableLocators["mariadb"].metadata(map[string]any{"database": "shop", "query_database": "reporting"}))
	assert.Equal(t, map[string]string{"database": "analytics"}, sourceTableLocators["redshift"].metadata(map[string]any{"database": "analytics"}),
		"redshift queries the database it connects to when no query database is set")
	assert.Equal(t, map[string]string{"database": "dev"}, sourceTableLocators["redshift"].metadata(map[string]any{}))
	assert.Equal(t, map[string]string{"project_id": "p-41j1"}, sourceTableLocators["bigquery"].metadata(map[string]any{"project_id": "p-41j1"}))
	assert.Equal(t, map[string]string{"instance_id": "orders", "database_id": "shop"}, sourceTableLocators["spanner"].metadata(map[string]any{"instances": []any{"orders"}, "databases": []any{"shop"}}),
		"spanner queries the only configured instance and database when no query target is set")
	assert.Equal(t, map[string]string{"instance_id": "orders", "database_id": "ledger"}, sourceTableLocators["spanner"].metadata(map[string]any{"query_instance": "orders", "query_database": "ledger", "databases": []any{"shop", "ledger"}}))
}

// Each plugin's choice of database, given the databases its tables are in, mirrors the one the plugin makes on the server.
func TestDatabaseChoice(t *testing.T) {
	for _, c := range []struct {
		plugin string
		config map[string]any
		found  []string
		want   string
	}{
		{"postgresql", nil, []string{"shop"}, "shop"},
		{"postgresql", nil, []string{"postgres", "shop"}, "postgres"},
		{"postgresql", nil, []string{"billing", "shop"}, "postgres"},
		{"postgresql", nil, nil, "postgres"},
		{"postgresql", map[string]any{"query_database": "postgres"}, []string{"shop"}, "postgres"},
		{"timescale", map[string]any{"database": "metrics"}, []string{"metrics"}, "metrics"},
		{"timescale", nil, []string{"metrics"}, "metrics"},
		{"cockroachdb", nil, []string{"shop"}, "shop"},
		{"cockroachdb", nil, []string{"defaultdb", "shop"}, "defaultdb"},
		{"risingwave", map[string]any{"database": "analytics"}, []string{"analytics", "billing"}, "analytics"},
		{"risingwave", map[string]any{"database": "analytics"}, []string{"analytics", "dev"}, "dev"},
		{"risingwave", map[string]any{"database": "dev"}, []string{"analytics"}, "analytics"},
	} {
		assert.Equal(t, c.want, sourceTableLocators[c.plugin].database.choose(c.config, c.found), "%s %v %v", c.plugin, c.config, c.found)
	}
}

func TestQueryDatabaseWarning(t *testing.T) {
	assert.Equal(t, "Tables were found in several databases: billing, shop. Queries run in dev unless you set Query Database.",
		QueryDatabaseWarning("risingwave", map[string]any{}, []string{"shop", "billing"}))
	assert.Empty(t, QueryDatabaseWarning("risingwave", map[string]any{}, []string{"shop", "rdsadmin"}), "one database needs no choice")
	assert.Empty(t, QueryDatabaseWarning("risingwave", map[string]any{"query_database": "shop"}, []string{"shop", "billing"}))
	assert.Empty(t, QueryDatabaseWarning("postgresql", map[string]any{}, []string{"shop", "billing"}), "a query runs in the database its tables are in")
	assert.Empty(t, QueryDatabaseWarning("timescale", map[string]any{"database": "shop"}, []string{"shop", "billing"}))
	assert.Empty(t, QueryDatabaseWarning("clickhouse", map[string]any{}, []string{"shop", "billing"}), "ClickHouse queries reach every database")
}

// Every plugin that answers queries needs a locator, or its tables fall back to a bare name its engine may not resolve.
func TestEveryQueryablePluginHasALocator(t *testing.T) {
	files, err := filepath.Glob("../../../plugins/*/*/query.go")
	require.NoError(t, err)
	if len(files) == 0 {
		t.Skip("plugins are not in this tree")
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		if !strings.Contains(string(src), ") PlanQuery(") {
			continue
		}
		id := filepath.Base(filepath.Dir(filepath.Dir(f)))
		_, ok := sourceTableLocators[id]
		assert.True(t, ok, "plugin %s answers queries but has no preview locator", id)
	}
}

func TestAReservedWordIsQuoted(t *testing.T) {
	assert.Equal(t, `"user"`, quoteIdent("user"), "a bare user reads as the person signed in")
	assert.Equal(t, `"order"`, quoteIdent("order"))
}
