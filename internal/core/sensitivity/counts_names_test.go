package sensitivity

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

// setUpCatalog is a catalogue that also says what the source is set up with.
type setUpCatalog struct {
	fakeCatalog
	set map[string]string
}

func (s setUpCatalog) Setting(_ context.Context, _, key string) (string, bool) {
	return s.set[key], true
}

// openIn is a catalogue with one table called open, of a source whose database is shop.
func openIn(table string) Classifier {
	return NewClassifier(setUpCatalog{fakeCatalog{assets: map[string]Asset{table: {MRN: table, Name: "open", Columns: []Column{{Name: "v"}}}}}, map[string]string{"database": "shop"}})
}

// A query that groups gives the values of a column as one that lists them does. The spelling of a name alone does not hold it back all the same, since people write names in many ways every day. A name that no table of the plan has does, as does a function Marmot does not know.
func TestAGroupedQueryIsNotHeldBackForASpelling(t *testing.T) {
	for _, c := range []struct {
		table, from string
		grouped     bool
	}{
		{"mysql/shop.open", "`shop.open`", false},
		{"mariadb/shop.open", "`shop.open`", false},
		{"clickhouse/shop.open", "`shop.open`", false},
		{"postgresql/shop.public.open", "other", false},
		{"postgresql/shop.public.open", "open, other", false},
		{"postgresql/shop.raw.open", "public.open", false},
		{"postgresql/shop.raw.open", "open, peek(1)", false},
		{"mysql/shop.open", "Open", true},
		{"mysql/shop.open", "Shop.open", true},
		{"mysql/raw.open", "open", true},
		{"clickhouse/shop.open", "Open", true},
		{"postgresql/shop.raw.open", "open", true},
		{"cockroachdb/shop.public.open", `"Open"`, true},
		{"snowflake/shop.public.open", "public.open", true},
	} {
		table := "mrn://asset/table/" + c.table
		listed := openIn(table).Classify(t.Context(), rows("SELECT v FROM "+c.from, []string{"v"}, table))
		assert.NotEqual(t, Clean, listed.Class, "listed from %s of %s", c.from, c.table)
		grouped := openIn(table).Classify(t.Context(), rows("SELECT v, count(*) FROM "+c.from+" GROUP BY v", []string{"v", "count"}, table))
		assert.Equal(t, c.grouped, grouped.Class == Clean, "grouped from %s of %s", c.from, c.table)
	}
	const table = "mrn://asset/table/mysql/shop.open"
	assert.Equal(t, Clean, openIn(table).Classify(t.Context(), rows("SELECT v, count(*) FROM open GROUP BY v", []string{"v", "count"}, table)).Class, "a table named as its source has it")
	assert.NotEqual(t, Clean, openIn(table).Classify(t.Context(), rows("SELECT v, count(*) FROM Open WHERE peek(v) GROUP BY v", []string{"v", "count"}, table)).Class, "a spelling and a function")
	marked := NewClassifier(fakeCatalog{assets: map[string]Asset{table: {MRN: table, Name: "open", Tags: []string{"pii"}, Columns: []Column{{Name: "v"}}}}})
	assert.Equal(t, Sensitive, marked.Classify(t.Context(), rows("SELECT v, count(*) FROM Open GROUP BY v", []string{"v", "count"}, table)).Class, "a marked table in any spelling")
}

// A query that counts with a filter that finds nothing, and the look at the column that Marmot runs then, which it keeps under the column's name alone.
func TestACountBesideALookIsAsCertainOfItsTable(t *testing.T) {
	for _, c := range []struct {
		table, from string
		clean       bool
	}{
		{"mysql/shop.open", "open", true},
		{"mysql/shop.open", "Open", false},
		{"mysql/raw.open", "open", false},
		{"clickhouse/shop.open", "Open", false},
		{"postgresql/shop.public.open", "open", true},
		{"postgresql/shop.raw.open", "open", false},
	} {
		table := "mrn://asset/table/" + c.table
		count := rows("SELECT count(*) FROM "+c.from+" WHERE v = 'x'", []string{"count"}, table)
		look := rows("SELECT v, count(*) FROM "+c.from+" GROUP BY v", []string{"v"}, table)
		pair := count
		pair.Beside = []Origin{look}
		assert.Equal(t, c.clean, openIn(table).Classify(t.Context(), pair).Class == Clean, "%s of %s", c.from, c.table)
	}
}
