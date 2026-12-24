package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A statement cannot write the service of an Oracle table nor the project, instance and database of a Spanner one, and a connection has one of each, so what it leaves out is no reason to doubt a table it names as far as it can.
func TestAGroupedQueryIsNotDoubtedForWhatItCannotWrite(t *testing.T) {
	for _, c := range []struct{ table, name, from string }{
		{"oracle/freepdb1.shop.orders", "ORDERS", "shop.orders"},
		{"oracle/freepdb1.shop.orders", "ORDERS", "SHOP.ORDERS"},
		{"spanner/acme.prod.shop.orders", "orders", "orders"},
	} {
		table := "mrn://asset/table/" + c.table
		catalog := setUpCatalog{fakeCatalog{assets: map[string]Asset{table: {MRN: table, Name: c.name, Columns: []Column{{Name: "status"}}}}}, map[string]string{"service_name": "FREEPDB1", "project_id": "acme", "query_database": "prod/shop"}}
		got := NewClassifier(catalog).Classify(t.Context(), rows("SELECT status, count(*) AS n FROM "+c.from+" GROUP BY status", []string{"status", "n"}, table))
		assert.Equal(t, Clean, got.Class, "%s of %s: %s", c.from, c.table, got.Why)
	}
}

// The source's own date functions, as people filter by in every report. The plan is complete and the table is written to the letter.
func TestAGroupedQueryMayFilterByTheSourcesOwnDates(t *testing.T) {
	for _, c := range []struct{ table, from, where string }{
		{"sql-server/shop.dbo.orders", "dbo.orders", "datepart(year, placed) = 2026"},
		{"sql-server/shop.dbo.orders", "dbo.orders", "placed >= datefromparts(year(getdate()), 1, 1)"},
		{"sql-server/shop.dbo.orders", "dbo.orders", "placed >= dateadd(day, -7, sysutcdatetime())"},
		{"mysql/shop.orders", "orders", "placed >= utc_timestamp() - interval 1 day"},
		{"postgresql/shop.public.orders", "orders", "placed >= make_date(2026, 1, 1)"},
		{"sqlite/shop.orders", "orders", "julianday('now') - julianday(placed) <= 30"},
		{"clickhouse/shop.orders", "orders", "toYYYYMM(placed) = 202612"},
		{"clickhouse/shop.orders", "orders", "placed >= subtractDays(now(), 7)"},
	} {
		table := "mrn://asset/table/" + c.table
		catalog := setUpCatalog{fakeCatalog{assets: map[string]Asset{table: {MRN: table, Name: "orders", Database: "shop", Columns: []Column{{Name: "status"}, {Name: "placed"}}}}}, map[string]string{"database": "shop"}}
		got := NewClassifier(catalog).Classify(t.Context(), rows("SELECT status, count(*) AS n FROM "+c.from+" WHERE "+c.where+" GROUP BY status", []string{"status", "n"}, table))
		assert.Equal(t, Clean, got.Class, "%s on %s: %s", c.where, c.table, got.Why)
	}
}
