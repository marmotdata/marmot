package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A plan the plugin marks as incomplete adds the whole source, and then not even a count is clean, so no link can be had whatever function the statement calls.
func TestReviewAnIncompletePlanIsNeverClean(t *testing.T) {
	orders := Asset{MRN: "mrn://asset/table/clickhouse/shop.orders", Name: "orders", Columns: []Column{{Name: "id"}, {Name: "town"}}}
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{orders.MRN: orders}})
	for _, s := range []string{"SELECT count(*) AS n FROM orders", "SELECT count(*) AS n FROM orders WHERE dictHas('shop.payroll', id)"} {
		assert.Equal(t, Clean, c.Classify(t.Context(), rows(s, []string{"n"}, orders.MRN)).Class, s)
		assert.NotEqual(t, Clean, c.Classify(t.Context(), rows(s, []string{"n"}, orders.MRN, "mrn://source/shop")).Class, s)
	}
}

// Forms that give a marked column the name of a plain one, or pick by it outside WHERE.
func TestReviewAMarkedColumnUnderAnotherName(t *testing.T) {
	n := []string{"n"}
	for _, c := range []struct{ provider, statement string }{
		{"clickhouse", "WITH receiver = 'Ana Ruiz' AS vip SELECT count() AS n FROM parcels WHERE vip"},
		{"clickhouse", "SELECT count() AS n FROM parcels PREWHERE receiver = 'Ana Ruiz'"},
		{"clickhouse", "SELECT count() AS n FROM parcels SETTINGS additional_table_filters = {'parcels': 'receiver = ''Ana Ruiz'''}"},
		{"postgresql", "WITH p AS (SELECT town, receiver AS state FROM parcels) SELECT count(*) AS n FROM p WHERE state = 'Ana Ruiz'"},
		{"postgresql", "WITH p(id, a, state, town) AS (SELECT * FROM parcels) SELECT count(*) AS n FROM p WHERE town = 'Ana Ruiz'"},
		{"postgresql", "SELECT count(*) AS n FROM (SELECT receiver AS town FROM parcels) x WHERE town = 'Ana Ruiz'"},
		{"postgresql", "SELECT count(*) AS n FROM parcels AS p(id, a, state, town) WHERE town = 'Ana Ruiz'"},
		{"postgresql", "SELECT count(*) AS n FROM parcels p, LATERAL (VALUES (p.receiver)) x(town) WHERE x.town = 'Ana Ruiz'"},
		{"postgresql", "SELECT count(*) AS n FROM parcels, unnest(ARRAY[receiver]) AS town WHERE town = 'Ana Ruiz'"},
		{"postgresql", "SELECT count(*) AS n FROM parcels NATURAL JOIN (SELECT 'Ana Ruiz' AS receiver) x"},
		{"postgresql", "SELECT count(*) AS n FROM (SELECT * FROM parcels ORDER BY receiver LIMIT 1) x WHERE town = 'Leeds'"},
		{"postgresql", "SELECT count(*) FILTER (WHERE receiver = 'Ana Ruiz') AS n FROM parcels"},
		{"postgresql", `SELECT count(*) AS n FROM parcels WHERE U&"r!0065ceiver" UESCAPE '!' = 'Ana Ruiz'`},
		{"duckdb", "SELECT count(*) AS n FROM (SELECT * REPLACE (receiver AS town) FROM parcels) WHERE town = 'Ana Ruiz'"},
		{"duckdb", "FROM parcels SELECT count(*) AS n WHERE receiver = 'Ana Ruiz'"},
		{"snowflake", "SELECT count(*) AS n FROM parcels WHERE $4 = 'Ana Ruiz'"},
		{"bigquery", "FROM parcels |> RENAME receiver AS town2 |> WHERE town2 = 'Ana Ruiz' |> AGGREGATE count(*) AS n"},
		{"sql-server", "SELECT count(*) AS n FROM parcels WHERE CONTAINS(*, 'Ana')"},
		{"sql-server", "SELECT count(*) AS n FROM parcels CROSS APPLY (VALUES (receiver)) x(state) WHERE x.state = 'Ana Ruiz'"},
		{"sqlite", "SELECT count(*) AS n FROM parcels WHERE parcels MATCH 'Ana'"},
	} {
		for _, how := range []string{"a column", "a tag"} {
			a := parcelsIn(c.provider, markings[how])
			held := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}}).Classify(t.Context(), rows(c.statement, n, a.MRN))
			assert.False(t, held.Class == Clean && PickedBy(c.statement, []Asset{a}) == "", "%s, %s: %s", c.provider, how, c.statement)
		}
	}
}
