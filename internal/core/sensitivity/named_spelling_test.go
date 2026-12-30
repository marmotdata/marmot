package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Beside the database Shop there can be one named shop, whose open is a view that reads any table. An MRN holds both as shop.
func TestNamesAllAsksForADatabaseAsItsSourceWritesIt(t *testing.T) {
	const at = "mrn://asset/table/"
	for _, c := range []struct {
		table, from string
		// database is what the catalogue says of the table and set what the source is set up with
		database string
		set      map[string]string
		want     bool
	}{
		{"mysql/shop.open", "Shop.open", "", map[string]string{"database": "Shop"}, true},
		{"mysql/shop.open", "shop.open", "", map[string]string{"database": "Shop"}, false},
		{"mysql/shop.open", "SHOP.open", "", map[string]string{"database": "Shop"}, false},
		{"mysql/shop.open", "open", "", map[string]string{"database": "Shop"}, true},
		{"mysql/shop.open", "`Shop`.open", "Shop", map[string]string{"database": "Shop"}, true},
		{"mysql/shop.open", "open", "shop", map[string]string{"database": "Shop"}, false},
		{"mysql/shop.open", "shop.open", "shop", map[string]string{"database": "Shop"}, false},
		{"mysql/raw.open", "Raw.open", "Raw", map[string]string{"database": "Shop"}, true},
		{"mysql/raw.open", "raw.open", "Raw", map[string]string{"database": "Shop"}, false},
		{"clickhouse/shop.open", "Shop.open", "", map[string]string{"database": "Shop"}, true},
		{"clickhouse/shop.open", "shop.open", "", map[string]string{"database": "Shop"}, false},
		{"mariadb/shop.open", "open", "", map[string]string{"database": "Shop", "query_database": "shop"}, false},
		{"mariadb/shop.open", "shop.open", "", map[string]string{"database": "Shop", "query_database": "shop"}, false},
		{"mariadb/shop.open", "Shop.open", "", map[string]string{"database": "Shop", "query_database": "reporting"}, true},
		{"cockroachdb/shop.public.open", `"Shop".public.open`, "", map[string]string{"database": "Shop"}, true},
		{"cockroachdb/shop.public.open", "Shop.public.open", "", map[string]string{"database": "Shop"}, false},
		{"cockroachdb/shop.public.open", "Shop.public.open", "", map[string]string{"database": "shop"}, true},
	} {
		setting := func(key string) (string, bool) { return c.set[key], true }
		tables := []Asset{{MRN: at + c.table, Name: "open", Database: c.database}}
		assert.Equal(t, c.want, namesAll("SELECT v FROM "+c.from, tables, setting), "%s from %s of %q with %v", c.from, c.table, c.database, c.set)
	}
}

// In Snowflake small letters may be dbt's way of writing RAW, so neither spelling is certain then.
func TestNamesAllKnowsASchemaAsItsSourceWritesIt(t *testing.T) {
	for _, c := range []struct {
		table, schema, from string
		want                bool
	}{
		{"snowflake/shop.raw.open", "raw", `shop."raw"."open"`, false},
		{"snowflake/shop.raw.open", "raw", `shop.raw."open"`, false},
		{"snowflake/shop.raw.open", "RAW", `shop.raw."open"`, true},
		{"bigquery/acme.raw.open", "Raw", "acme.Raw.open", true},
		{"bigquery/acme.raw.open", "Raw", "acme.raw.open", false},
	} {
		tables := []Asset{{MRN: "mrn://asset/table/" + c.table, Name: "open", Schema: c.schema}}
		assert.Equal(t, c.want, namesAll("SELECT v FROM "+c.from, tables, unset), "%s in %s", c.from, c.schema)
	}
}

func TestNamesAllReadsSQLServersNamesByItsCollation(t *testing.T) {
	setting := func(key string) (string, bool) { return map[string]string{"query_database": "Shop"}[key], true }
	for _, c := range []struct {
		collation, from string
		want            bool
	}{
		{"SQL_Latin1_General_CP1_CI_AS", "sales.ITEMS", true},
		{"SQL_Latin1_General_CP1_CI_AS", "Sales.Items", true},
		{"SQL_Latin1_General_CP1_CI_AS", "Shop.sales.items", true},
		{"SQL_Latin1_General_CP1_CI_AS", "shop.sales.items", false},
		{"Latin1_General_100_CI_AS_SC_UTF8", "Sales.items", true},
		{"SQL_Latin1_General_CP1_CS_AS", "Sales.Items", true},
		{"SQL_Latin1_General_CP1_CS_AS", "Sales.items", false},
		{"SQL_Latin1_General_CP1_CS_AS", "sales.Items", false},
		{"Latin1_General_BIN2", "Sales.items", false},
		{"Turkish_CI_AS", "Sales.ITEMS", false},
		{"Turkish_CI_AS", "Sales.Items", true},
		{"", "Sales.items", false},
		{"", "Sales.Items", true},
	} {
		tables := []Asset{{MRN: "mrn://asset/table/sql-server/shop.sales.items", Name: "Items", Database: "Shop", Schema: "Sales", Collation: c.collation}}
		assert.Equal(t, c.want, namesAll("SELECT v FROM "+c.from, tables, setting), "%s under %q", c.from, c.collation)
	}
}

// The collation is that of the table's own database, in its own zone.
func TestRowsOfSQLServerAreJudgedByTheCollationOfTheirDatabase(t *testing.T) {
	const table, database = "mrn://asset/table/sql-server@eu/shop.dbo.items", "mrn://asset/database/sql-server@eu/shop"
	items := Asset{MRN: table, Name: "Items", Database: "Shop", Schema: "dbo", Columns: []Column{{Name: "sku"}}}
	read := rows("SELECT sku FROM Shop.dbo.items", []string{"sku"}, table)
	for name, c := range map[string]struct {
		catalog fakeCatalog
		want    Class
	}{
		"takes any capitals": {fakeCatalog{assets: map[string]Asset{table: items, database: {MRN: database, Collation: "SQL_Latin1_General_CP1_CI_AS"}}}, Clean},
		"tells them apart":   {fakeCatalog{assets: map[string]Asset{table: items, database: {MRN: database, Collation: "SQL_Latin1_General_CP1_CS_AS"}}}, Sensitive},
		"another zone":       {fakeCatalog{assets: map[string]Asset{table: items, "mrn://asset/database/sql-server/shop": {Collation: "SQL_Latin1_General_CP1_CI_AS"}}}, Sensitive},
		"cannot be read":     {fakeCatalog{assets: map[string]Asset{table: items}, unreadable: map[string]bool{database: true}}, Sensitive},
	} {
		assert.Equal(t, c.want, NewClassifier(c.catalog).Classify(t.Context(), read).Class, name)
	}
}
