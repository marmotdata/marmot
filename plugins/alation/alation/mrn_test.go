package alation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPlacement_LandsOnTheNativePluginsMRNs checks, for every technology with a native Marmot plugin, that a table, its schema and its database land on the MRNs that plugin gives the same objects, so the two merge. Each want is copied from that plugin's test/e2e/plugins/<name>/expected.json with ${ZONE} as z.
func TestPlacement_LandsOnTheNativePluginsMRNs(t *testing.T) {
	cases := []struct {
		name         string
		ds           datasource
		schema, tbl  string
		tableType    string
		wantTable    string
		wantSchema   string // "" when the native plugin makes no asset for the schema
		wantDatabase string // "" when the technology groups tables by schema
		hostHint     string
	}{
		// test/e2e/plugins/snowflake/expected.json: Alation names Snowflake schemas DATABASE.SCHEMA, in upper case.
		{"snowflake", datasource{ID: 7, DBType: "snowflake", Host: "ACME.snowflakecomputing.com"}, "ANALYTICS.RAW", "ORDERS", "TABLE",
			"mrn://asset/table/snowflake@z/analytics.raw.orders", "mrn://asset/schema/snowflake@z/analytics.raw", "mrn://asset/database/snowflake@z/analytics", "acme.snowflakecomputing.com:443"},
		{"snowflake from an OCF uri", datasource{ID: 8, URI: "snowflake://acme.snowflakecomputing.com:443/?warehouse=WH"}, "ANALYTICS.RAW", "CUSTOMERS", "TABLE",
			"mrn://asset/table/snowflake@z/analytics.raw.customers", "mrn://asset/schema/snowflake@z/analytics.raw", "mrn://asset/database/snowflake@z/analytics", "acme.snowflakecomputing.com:443"},
		// test/e2e/plugins/postgresql/expected.json: the database comes from the data source's dbname.
		{"postgresql", datasource{ID: 2, DBType: "postgresql", Host: "pg.internal", Port: 5432, DBName: "pgshop"}, "sales", "customers", "TABLE",
			"mrn://asset/table/postgresql@z/pgshop.sales.customers", "", "mrn://asset/database/postgresql@z/pgshop", "pg.internal:5432"},
		{"postgresql from an OCF uri", datasource{ID: 3, URI: "postgresql://pg.internal:5432/pgshop"}, "inventory", "products", "TABLE",
			"mrn://asset/table/postgresql@z/pgshop.inventory.products", "", "mrn://asset/database/postgresql@z/pgshop", "pg.internal:5432"},
		// test/e2e/plugins/mysql/expected.json: a MySQL schema is the database.
		{"mysql", datasource{ID: 4, DBType: "mysql", Host: "mysql.internal"}, "shop", "customers", "TABLE",
			"mrn://asset/table/mysql@z/shop.customers", "mrn://asset/database/mysql@z/shop", "", "mysql.internal:3306"},
		// test/e2e/plugins/mssql/expected.json
		{"sqlserver", datasource{ID: 5, DBType: "sqlserver", Host: "sql01", Port: 1433}, "shop.dbo", "customer_emails", "VIEW",
			"mrn://asset/view/sql-server@z/shop.dbo.customer_emails", "", "mrn://asset/database/sql-server@z/shop", "sql01:1433"},
		{"sqlserver from an OCF uri", datasource{ID: 6, URI: "sqlserver://sql01:1433;databaseName=shop"}, "sales", "order_items", "TABLE",
			"mrn://asset/table/sql-server@z/shop.sales.order_items", "", "mrn://asset/database/sql-server@z/shop", "sql01:1433"},
		// test/e2e/plugins/redshift/expected.json
		{"redshift", datasource{ID: 9, DBType: "redshift", Host: "cluster.redshift.amazonaws.com", DBName: "analytics"}, "public", "orders", "TABLE",
			"mrn://asset/table/redshift@z/analytics.public.orders", "", "mrn://asset/database/redshift@z/analytics", "cluster.redshift.amazonaws.com:5439"},
		// test/e2e/plugins/bigquery/expected.json: Alation names BigQuery schemas project.dataset.
		{"bigquery", datasource{ID: 10, DBType: "bigquery"}, "e2e-project.sales", "orders", "TABLE",
			"mrn://asset/table/bigquery@z/e2e-project.sales.orders", "mrn://asset/dataset/bigquery@z/e2e-project.sales", "", ""},
		// test/e2e/plugins/oracle/expected.json: the service name is the database.
		{"oracle", datasource{ID: 11, DBType: "oracle", Host: "ora.internal", DBName: "FREEPDB1"}, "SHOP", "CUSTOMERS", "TABLE",
			"mrn://asset/table/oracle@z/freepdb1.shop.customers", "mrn://asset/database/oracle@z/freepdb1.shop", "", "ora.internal:1521"},
		// test/e2e/plugins/unitycatalog/expected.json: Databricks tables are Unity Catalog tables named catalog.schema.table.
		{"databricks", datasource{ID: 12, DBType: "databricks"}, "shop.sales", "orders", "TABLE",
			"mrn://asset/table/unity-catalog@z/shop.sales.orders", "", "mrn://asset/catalog/unity-catalog@z/shop", ""},
		// test/e2e/plugins/hive/expected.json
		{"hive", datasource{ID: 13, DBType: "hive"}, "shop", "orders", "TABLE",
			"mrn://asset/table/hive@z/shop.orders", "mrn://asset/database/hive@z/shop", "", ""},
		// test/e2e/plugins/trino/expected.json
		{"trino", datasource{ID: 14, URI: "trino://trino.internal:8080/lake"}, "lake.shop", "big_orders", "VIEW",
			"mrn://asset/view/trino@z/lake.shop.big_orders", "", "mrn://asset/catalog/trino@z/lake", "trino.internal:8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := resolveSource(tc.ds)
			require.True(t, s.known)
			p := s.tablePlacement(tableObject{DSID: tc.ds.ID, Name: tc.tbl, SchemaName: tc.schema, TableType: tc.tableType, Key: "x"})
			assert.True(t, p.native)
			assert.Equal(t, tc.wantTable, p.mrn.WithZone("z").String())

			sp, ok := s.schemaPlacement(schemaObject{Name: tc.schema})
			if tc.wantSchema == "" {
				assert.False(t, ok)
			} else {
				require.True(t, ok)
				assert.Equal(t, tc.wantSchema, sp.mrn.WithZone("z").String())
			}
			dp, ok := s.databasePlacement(tc.schema)
			if tc.wantDatabase == "" {
				assert.False(t, ok)
			} else {
				require.True(t, ok)
				assert.Equal(t, tc.wantDatabase, dp.mrn.WithZone("z").String())
			}
			assert.Equal(t, tc.hostHint, s.hostHint())

			// The table sits in its schema asset where the native plugin has one, or else in its database or dataset.
			want := firstNonEmpty(tc.wantSchema, tc.wantDatabase)
			assert.Equal(t, want, p.group.WithZone("z").String())
		})
	}
}

// What has no native plugin, or lacks a level the native MRN needs, stays under Alation, named by its Alation key.
func TestPlacement_FallsBackToAlationsOwnNaming(t *testing.T) {
	cases := []struct {
		name string
		ds   datasource
		tbl  tableObject
		want string
	}{
		{"unknown dbtype", datasource{ID: 20, DBType: "sybase"}, tableObject{Name: "orders", SchemaName: "dbo", Key: "20.dbo.orders"}, "mrn://asset/table/alation/20.dbo.orders"},
		{"no dbtype or uri", datasource{ID: 21}, tableObject{Name: "orders", SchemaName: "dbo", Key: "21.dbo.orders"}, "mrn://asset/table/alation/21.dbo.orders"},
		{"postgresql without a database", datasource{ID: 22, DBType: "postgresql", Host: "pg"}, tableObject{Name: "orders", SchemaName: "public", Key: "22.public.orders"}, "mrn://asset/table/alation/22.public.orders"},
		{"unknown view", datasource{ID: 23, DBType: "sybase"}, tableObject{Name: "v", SchemaName: "dbo", Key: "23.dbo.v", TableType: "VIEW"}, "mrn://asset/view/alation/23.dbo.v"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := resolveSource(tc.ds).tablePlacement(tc.tbl)
			assert.False(t, p.native)
			assert.Equal(t, tc.want, p.mrn.String())
		})
	}
	sp, ok := resolveSource(datasource{ID: 20, DBType: "sybase"}).schemaPlacement(schemaObject{Name: "dbo", Key: "20.dbo"})
	require.True(t, ok)
	assert.False(t, sp.native)
	assert.Equal(t, "mrn://asset/schema/alation/20.dbo", sp.mrn.String())
}

func TestParseURI(t *testing.T) {
	cases := []struct{ uri, scheme, host, port, db string }{
		{"snowflake://acme.snowflakecomputing.com:443/?warehouse=WH", "snowflake", "acme.snowflakecomputing.com", "443", ""},
		{"jdbc:postgresql://PG.internal:5432/shop?ssl=true", "postgresql", "pg.internal", "5432", "shop"},
		{"sqlserver://sql01:1433;databaseName=shop;encrypt=true", "sqlserver", "sql01", "1433", "shop"},
		{"mysql://db.internal:3306/shop", "mysql", "db.internal", "3306", "shop"},
		{"oracle:thin:@//ora:1521/FREEPDB1", "oracle", "", "", ""},
		{"", "", "", "", ""},
	}
	for _, tc := range cases {
		scheme, host, port, db := parseURI(tc.uri)
		assert.Equal(t, []string{tc.scheme, tc.host, tc.port, tc.db}, []string{scheme, host, port, db}, tc.uri)
	}
}

func TestSplitSchema(t *testing.T) {
	db, schema := splitSchema("example.com:shop.sales", "")
	assert.Equal(t, []string{"example.com:shop", "sales"}, []string{db, schema})
	db, schema = splitSchema("public", "pgshop")
	assert.Equal(t, []string{"pgshop", "public"}, []string{db, schema})
}
