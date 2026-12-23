package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func openNamed(from string, a Asset, set map[string]string) bool {
	return namesAll("SELECT v FROM "+from, []Asset{a}, func(key string) (string, bool) { return set[key], set != nil })
}

// Two settings that write one name in two ways are as uncertain whichever of them is in small letters.
func TestNamesAllIsNotCertainOfADatabaseSetInTwoWays(t *testing.T) {
	for provider, path := range map[string]string{"mariadb": "shop.open", "cockroachdb": "shop.public.open", "risingwave": "shop.public.open"} {
		open := Asset{MRN: "mrn://asset/table/" + provider + "/" + path, Name: "open"}
		assert.False(t, openNamed("open", open, map[string]string{"database": "Shop", "query_database": "shop"}), provider)
		assert.False(t, openNamed("open", open, map[string]string{"database": "shop", "query_database": "Shop"}), provider)
	}
}

// A schema that the statement leaves out is the one the source fills in, to the letter where the catalogue knows it. Measured on SQL Server 2022: with Latin1_General_BIN2 the schemas dbo and DBO each hold a table of their own.
func TestNamesAllIsNotCertainOfASchemaLeftOutInOtherCapitals(t *testing.T) {
	cockroach := Asset{MRN: "mrn://asset/table/cockroachdb/shop.public.open", Name: "open", Database: "shop", Schema: "Public"}
	assert.False(t, openNamed("open", cockroach, map[string]string{"database": "shop"}))
	assert.False(t, openNamed("public.open", cockroach, map[string]string{"database": "shop"}), "the same table with its schema written")
	server := Asset{MRN: "mrn://asset/table/sql-server/shop.dbo.open", Name: "open", Database: "shop", Schema: "DBO", Collation: "Latin1_General_BIN2"}
	assert.False(t, openNamed("open", server, map[string]string{"query_database": "shop"}))
	assert.False(t, openNamed("dbo.open", server, map[string]string{"query_database": "shop"}), "the same table with its schema written")
}

// In MySQL and ClickHouse a schema is a database, and dbt gives a table's as its schema and no database.
func TestNamesAllKnowsADatabaseThatTheCatalogueCallsASchema(t *testing.T) {
	for _, provider := range []string{"mysql", "clickhouse"} {
		open := Asset{MRN: "mrn://asset/table/" + provider + "/shop.open", Name: "open", Schema: "Shop"}
		assert.False(t, openNamed("open", open, map[string]string{"database": "shop"}), provider)
		assert.False(t, openNamed("shop.open", open, map[string]string{"database": "shop"}), provider)
		raw := Asset{MRN: "mrn://asset/table/" + provider + "/raw.open", Name: "open", Schema: "Raw"}
		assert.True(t, openNamed("Raw.open", raw, map[string]string{"database": "shop"}), provider)
	}
}

// Measured on SQL Server 2022: in these collations, all case-insensitive by name, the two names are two objects of one schema. SQL_Latin1_General_CP1254 is Turkish, and the others read two letters as one unless only the second is a capital.
func TestNamesAllKnowsCollationsThatTellSomeCapitalsApart(t *testing.T) {
	for _, c := range []struct{ collation, name, from string }{
		{"SQL_Latin1_General_CP1254_CI_AS", "Items", "items"},
		{"Danish_Norwegian_CI_AS", "Afgaaet", "AfgaAet"},
		{"SQL_Danish_Pref_CP1_CI_AS", "Afgaaet", "AfgaAet"},
		{"Czech_CI_AS", "Obchod", "ObcHod"},
		{"Traditional_Spanish_CI_AS", "Calle", "CalLe"},
		{"Hungarian_CI_AS", "Kocsi", "KocSi"},
	} {
		table := Asset{MRN: "mrn://asset/table/sql-server/shop.dbo." + strings.ToLower(c.name), Name: c.name, Database: "shop", Schema: "dbo", Collation: c.collation}
		assert.False(t, openNamed("dbo."+c.from, table, map[string]string{"query_database": "shop"}), "%s for %s under %s", c.from, c.name, c.collation)
		assert.True(t, openNamed("dbo."+c.name, table, map[string]string{"query_database": "shop"}), "%s under %s", c.name, c.collation)
	}
}

// What the catalogue has under database can be another thing than the name in the MRN, such as what a team calls it, and then says nothing of its capitals.
func TestNamesAllPassesOverADatabaseThatIsNotTheTables(t *testing.T) {
	open := Asset{MRN: "mrn://asset/table/mysql/shop.open", Name: "open", Database: "Sales warehouse"}
	set := map[string]string{"database": "Shop"}
	assert.True(t, openNamed("Shop.open", open, set))
	assert.True(t, openNamed("open", open, set))
	assert.False(t, openNamed("shop.open", open, set))
}

// Measured on SQLite: `shop.open` is one name with a dot in it there too.
func TestNamesAllIsNotCertainOfADotWithinAnSQLiteName(t *testing.T) {
	open := Asset{MRN: "mrn://asset/table/sqlite/shop.open", Name: "open"}
	assert.False(t, openNamed("`shop.open`", open, nil))
	assert.True(t, openNamed("`open`", open, nil))
}
