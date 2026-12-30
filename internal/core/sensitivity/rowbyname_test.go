package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// In PostgreSQL p.row_to_json is row_to_json(p) when the table has no such column.
func TestANameAfterATableMayReadItsWholeRow(t *testing.T) {
	parcels := Asset{MRN: "mrn://asset/table/postgresql/shop.public.parcels", Name: "parcels", Columns: []Column{{Name: "id"}, {Name: "OrderId"}, {Name: "total"}, {Name: "email"}}}
	goods := Asset{MRN: "mrn://asset/table/postgresql/shop.public.goods", Name: "goods", Columns: []Column{{Name: "id"}, {Name: "price"}}}
	judge := func(provider, s string, columns ...string) Class {
		p, g := parcels, goods
		p.MRN, g.MRN = strings.Replace(p.MRN, "postgresql", provider, 1), strings.Replace(g.MRN, "postgresql", provider, 1)
		var read []string
		for _, a := range []Asset{p, g} {
			if strings.Contains(s, a.Name) {
				read = append(read, a.MRN)
			}
		}
		return NewClassifier(fakeCatalog{assets: map[string]Asset{p.MRN: p, g.MRN: g}}).Classify(t.Context(), rows(s, columns, read...)).Class
	}
	for _, s := range []string{
		"SELECT p.row_to_json AS one FROM parcels p",
		"SELECT p.concat AS one FROM parcels p",
		`SELECT "P"."to_jsonb" AS one FROM parcels "P"`,
		"SELECT max(p.record_out) AS one FROM parcels p",
		"SELECT parcels.row_to_json AS one FROM parcels",
		"SELECT public.parcels.row_to_json AS one FROM public.parcels",
		"SELECT g.id AS one FROM goods g JOIN parcels p ON p.id = g.id ORDER BY p.row_to_json",
		// Two tables at one level whose names look the same
		`SELECT p.concat AS one FROM goods "P" JOIN parcels p ON p.id = "P".id`,
		`SELECT p.concat AS one FROM parcels p JOIN goods "P" ON p.id = "P".id`,
		"SELECT p.row_to_json AS one FROM (goods p CROSS JOIN goods q) AS j, parcels p",
		// A column that came after the catalogue was read looks the same
		"SELECT p.joined AS one FROM parcels p",
		"SELECT g.id AS one, (SELECT p.any_function) FROM parcels p JOIN goods g ON g.id = p.id",
	} {
		assert.Equal(t, Sensitive, judge("postgresql", s, "one"), s)
	}
	for _, s := range []string{
		`SELECT p.id, p."OrderId", P.TOTAL AS one FROM parcels p`,
		"SELECT parcels.total AS one FROM parcels",
		"SELECT public.parcels.total AS one FROM public.parcels",
		"SELECT g.row_to_json AS one FROM goods g",
		// The names of a query, also one called as the table or its alias is
		"WITH p AS (SELECT id, count(*) AS n FROM parcels GROUP BY id) SELECT p.n AS one FROM p",
		"WITH sums AS (SELECT p.id, sum(p.total) AS spent FROM parcels p GROUP BY p.id) SELECT p.spent AS one FROM sums p",
		"SELECT p.n AS one FROM (SELECT count(*) AS n FROM parcels p) p",
		"SELECT parcels.n AS one FROM (SELECT count(*) AS n FROM parcels) parcels",
		// One letter for two tables
		"SELECT p.price AS one FROM goods p WHERE p.id IN (SELECT p.id FROM parcels p)",
	} {
		assert.Equal(t, Clean, judge("postgresql", s, "one"), s)
	}
	assert.Equal(t, Clean, judge("sqlite", "SELECT p.row_to_json AS one FROM shop.public.parcels p", "one"), "no such function there")
}
