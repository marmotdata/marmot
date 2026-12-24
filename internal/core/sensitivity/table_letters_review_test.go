package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// letterTable is a table of any name with columns that a table of people has.
func letterTable(provider, schema, name string) Asset {
	return Asset{MRN: "mrn://asset/table/" + provider + "/" + strings.ToLower("shop."+schema+"."+name), Name: name, Schema: schema, Database: "shop", Columns: []Column{{Name: "id"}, {Name: "name"}, {Name: "status"}, {Name: "town"}, {Name: "note"}}}
}

// A letter that only looks like one of customers does not make another table of it.
func TestReviewLookAlikesOfCustomers(t *testing.T) {
	for _, name := range []string{
		"customеrs", "сustomers", "custοmers", "cuѕtomers", "customerѕ", // Cyrillic and Greek
		"ｃｕｓｔｏｍｅｒｓ", "cuſtomers", "ᴄustomers", "cυstomers", "cuꜱtomers", "cusтomers", "cust𝗈mers", "ćustomers", "čustomers", "cuştomers", "cüstomers", "cústomers", "custømers", "custömers", "cuﬆomers", "clıents", "ĸunden",
	} {
		a := letterTable("postgresql", "public", name)
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
		grouped := c.Classify(t.Context(), rows(`SELECT "name", count(*) FROM public."`+name+`" GROUP BY "name"`, []string{"name", "count"}, a.MRN)).Class
		one := `SELECT count(*) FROM public."` + name + `" WHERE name = 'Ana Ruiz'`
		link := c.Classify(t.Context(), rows(one, []string{"count"}, a.MRN)).Class == Clean && PickedBy(one, []Asset{a}) == ""
		t.Logf("%-12s names of everyone read %-5v link to a count of one person %v", name, grouped == Clean, link)
	}
}

// Two tables that differ in capitals alone, in the name or in the schema.
func TestReviewCapitalsOfOtherLetters(t *testing.T) {
	for _, provider := range []string{"postgresql", "timescale", "cockroachdb", "clickhouse", "mysql", "duckdb", "sqlite", "bigquery"} {
		a := letterTable(provider, "größe", "aufträge")
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
		for _, from := range []string{`"größe"."aufträge"`, `"größe"."Aufträge"`, `"Größe"."aufträge"`, `"aufträge"`} {
			if provider == "mysql" || provider == "bigquery" {
				from = strings.ReplaceAll(from, `"`, "`")
			}
			grouped := c.Classify(t.Context(), rows(`SELECT status, count(*) FROM `+from+` GROUP BY status`, []string{"status", "count"}, a.MRN)).Class
			if strings.Contains(from, "Auf") {
				assert.NotEqual(t, Clean, grouped, from)
			}
			t.Logf("%-12s %-24s %v", provider, from, grouped)
		}
	}
}

// Nothing but a count and a group of a plain column is clean of such a table, however it is written.
func TestReviewOnlyCountsAndGroupsOfATableOfAnyLetters(t *testing.T) {
	latin, other := letterTable("postgresql", "public", "aufträge"), letterTable("postgresql", "public", "заказы")
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{latin.MRN: latin, other.MRN: other}})
	for _, a := range []Asset{latin, other} {
		q := `"` + a.Name + `"`
		for _, s := range []string{
			`SELECT max(name) FROM ` + q, `SELECT DISTINCT name FROM ` + q, `SELECT name FROM ` + q + ` GROUP BY name`, `SELECT ` + q + `.name, count(*) FROM ` + q + ` GROUP BY ` + q + `.name`, `SELECT count(*), ` + q + `::text FROM ` + q + ` GROUP BY 2`,
			`SELECT count(*) FROM ` + q + ` a WHERE ` + q + `::text = 'x'`, `SELECT count(*) FROM ` + q + ` UNION ALL SELECT id FROM ` + q, `SELECT count(*) FROM ` + q + `, secret`, `SELECT count(*) FROM ` + q + ` JOIN secret s ON true`, `SELECT count(*) FROM (SELECT * FROM ` + q + `) x`,
			`SELECT status, count(*) FROM ` + q + ` GROUP BY status HAVING max(` + q + `::text) > 'a'`, `SELECT status, count(*) FROM ` + q + `(1) GROUP BY status`, `SELECT status, count(*) FROM ` + q + ` TABLESAMPLE system (1) GROUP BY status`,
		} {
			n := len(strings.Split(strings.Split(s, " FROM ")[0], ", "))
			assert.NotEqual(t, Clean, c.Classify(t.Context(), rows(s, make([]string, n), a.MRN)).Class, s)
		}
	}
	s := `SELECT a.status, count(*) FROM "aufträge" a JOIN "заказы" z ON z.id = a.id GROUP BY a.status`
	assert.Equal(t, Clean, c.Classify(t.Context(), rows(s, []string{"status", "count"}, latin.MRN, other.MRN)).Class, s, "a status is not held back for the letters of a table's name alone")
}
