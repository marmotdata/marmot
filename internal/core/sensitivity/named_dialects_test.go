package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Each of these reads a table called shut, or runs a function somebody made, in the database it is named for, and the plan said only open.
func TestNamesAllIsNotCertainInAnyDialect(t *testing.T) {
	for name, q := range map[string]string{
		"MySQL and ClickHouse end a comment at a line feed alone":        "SELECT v FROM open -- x\r WHERE v = '\n UNION ALL SELECT v FROM shut -- '",
		"BigQuery has strings between three quotes":                      "SELECT v FROM open WHERE v = '''a' OR v = ''' UNION ALL SELECT v FROM shut WHERE v = ''' OR v = ' '''",
		"ClickHouse tells the case of a WITH name":                       "WITH Shut AS (SELECT v FROM open) SELECT v FROM shut",
		"PostgreSQL and Oracle tell the case of a quoted WITH name":      `WITH "Shut" AS (SELECT v FROM open) SELECT v FROM shut`,
		"ClickHouse takes a table in brackets after IN":                  "SELECT v FROM open WHERE id IN (shut)",
		"ClickHouse has IN as a function":                                "SELECT v FROM open WHERE in(id, shut)",
		"DuckDB reads a table with SUMMARIZE in brackets":                "SELECT v FROM open WHERE EXISTS (SUMMARIZE shut)",
		"MySQL and SQL Server call a function of a schema by both names": "SELECT shop.lower(id) FROM open",
	} {
		t.Run(name, func(t *testing.T) { assert.False(t, namesOnly(q, named, unset), q) })
	}
	t.Run("MySQL has no initcap, so this is one somebody made", func(t *testing.T) {
		assert.False(t, namesOnly("SELECT initcap(v) FROM open", []string{"mrn://asset/table/mysql/shop.open"}, unset))
	})
}

// People write these every day, and each names one table that the plan named.
func TestNamesAllKnowsOrdinaryQueries(t *testing.T) {
	for _, q := range []string{
		"SELECT v FROM open FETCH FIRST 10 ROWS ONLY",
		"SELECT start FROM open",
		"SELECT v, rank() OVER w FROM open WINDOW w AS (PARTITION BY v)",
	} {
		assert.True(t, namesOnly(q, named, unset), q)
	}
	assert.False(t, namesOnly("SELECT v FROM open --all\n", named, unset), "MySQL reads this as two minus signs, so what follows is no comment there")
}
