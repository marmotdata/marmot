package tablefacts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestAShareOfEmptyValuesIsOfTheRowsAQueryRead(t *testing.T) {
	t.Parallel()
	readOn := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	table := Table{}.WithMeasured([]Measured{
		{Column: "qty", Rows: 100, Empty: 40, Source: "shop", CheckedAt: readOn},
		{Column: "status", Rows: 100, Empty: 10, Values: []Value{{Value: "paid", Rows: 90}}, Source: "shop", CheckedAt: readOn},
	})
	const empty = "qty had no value (NULL) in 40% of rows (counted on 3 December 2026 in shop)."
	for statement, want := range map[string][]string{
		"SELECT sum(qty) FROM t": {empty},
		"SELECT region, sum(qty) FROM t GROUP BY 1 ORDER BY 2 DESC LIMIT 10": {empty},
		"WITH a AS (SELECT qty FROM t) SELECT sum(qty) FROM a":               {empty},
		"SELECT count(*) FROM t WHERE qty IS NULL":                           {empty},
		"SELECT sum(qty) FROM t WHERE region = 'x'":                          nil,
		"SELECT sum(qty) FROM t WHERE qty IS NOT NULL":                       nil,
		"SELECT sum(qty) FROM t WHERE qty IS NULL AND region = 'x'":          nil,
		"SELECT qty FROM t LIMIT 10":                                         nil,
		"SELECT TOP 10 qty FROM t":                                           nil,
		"SELECT sum(t.qty) FROM t JOIN r ON r.id = t.id":                     nil,
		"SELECT sum(qty) FROM t, r":                                          nil,
		"SELECT sum(qty) FILTER (WHERE region = 'x') FROM t":                 nil,
		"SELECT sum(CASE WHEN region = 'x' THEN qty END) FROM t":             nil,
		"SELECT sum(qty) FROM t WHERE status = 'paid'":                       {`status had "paid" (90%) (counted on 3 December 2026 in shop).`},
		"SELECT status, sum(qty) FROM t GROUP BY 1":                          {`status had "paid" (90%), no value (NULL) in 10% of rows (counted on 3 December 2026 in shop).`, empty},
	} {
		assert.Equal(t, want, table.Lines(statement, Room), statement)
	}
	m, _ := table.MeasuredOn("qty")
	assert.Contains(t, m.Said(maxMeasured), "40%", "the table's own page and card still say it")
}
