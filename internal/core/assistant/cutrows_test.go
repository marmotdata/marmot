package assistant

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCutsRows(t *testing.T) {
	// Each came back with ten rows
	for _, s := range []string{
		"SELECT c, sum(n) AS parts FROM p GROUP BY c ORDER BY parts DESC LIMIT 10",
		"select c, sum(n) from p group by c limit 10;",
		"SELECT c, n FROM p LIMIT 10 OFFSET 0",
		"SELECT c, n FROM p LIMIT 100 OFFSET 5",
		"SELECT c, n FROM p OFFSET 5",
		"SELECT c, n FROM p LIMIT 5, 20",
		"SELECT c, n FROM p LIMIT 100 BY c",
		"SELECT TOP 10 c, n FROM p",
		"SELECT DISTINCT TOP (10) c, n FROM p",
		"SELECT TOP (50) PERCENT c, n FROM p",
		"SELECT TOP 50 PERCENT c, n FROM p",
		"SELECT c, n FROM p ORDER BY n DESC FETCH FIRST 10 ROWS ONLY",
		"SELECT c, n FROM p ORDER BY n OFFSET 0 ROWS FETCH NEXT 10 ROWS ONLY",
		"SELECT c, n FROM p FETCH FIRST ROW ONLY",
		"SELECT c, n FROM p LIMIT :most",
		"SELECT c, n FROM p LIMIT $1",
		"SELECT c, n FROM p LIMIT (SELECT 10)",
		"SELECT c, n FROM p ORDER BY n DESC LIMIT 20%",
		"SELECT c, n FROM (SELECT c, n FROM p ORDER BY n DESC) WHERE ROWNUM <= 10",
		"SELECT c, n FROM p TABLESAMPLE BERNOULLI (10)",
		"MATCH (p:Part) WITH p ORDER BY p.at DESC LIMIT 1000 RETURN p.c AS c, sum(p.n) AS n",
		"MATCH (p:Part {kind: 'x'}) WITH p LIMIT 1000 RETURN p.c AS c, sum(p.n) AS n",
		"MATCH (p:Part) RETURN p.c AS c, sum(p.n) AS n ORDER BY n DESC SKIP 5",
		"FROM p |> ORDER BY at DESC |> LIMIT 1000 |> AGGREGATE sum(n) AS n GROUP BY c",
		`SELECT c, n FROM p WHERE c ~ '^\d+$' LIMIT 10`,
		`SELECT c, n FROM p WHERE c ~ '^\d+$' LIMIT 100 OFFSET 5`,
		"SELECT c, n FROM p JOIN LATERAL (SELECT n FROM q LIMIT 1) q ON true",
		"SELECT c, n FROM p WHERE day = (SELECT day FROM p ORDER BY day DESC LIMIT 1) LIMIT 10",
		`SELECT c, sum(n) AS n FROM (SELECT c, n FROM p WHERE c ~ '^\d+$' ORDER BY n DESC LIMIT 1000) t GROUP BY c`,
		`WITH most AS (SELECT c, n FROM p WHERE c ~ '^\d+$' ORDER BY n DESC LIMIT 1000) SELECT c, sum(n) AS n FROM most GROUP BY c`,
		`SELECT c, sum(n) AS n FROM (SELECT TOP 1000 c, n FROM p WHERE c <> 'a\b' ORDER BY n DESC) t GROUP BY c`,
		"MATCH (p:Part) CALL { MATCH (q:Part) RETURN q ORDER BY q.at DESC LIMIT 1000 } RETURN q.c AS c, sum(q.n) AS n",
		"SELECT c, sum(n) AS n FROM p GROUP BY c HAVING sum(n) >= (SELECT sum(n) FROM p GROUP BY c ORDER BY 1 DESC LIMIT 1 OFFSET 9)",
		"SELECT c, n FROM p WHERE n >= (SELECT min(n) FROM (SELECT TOP 10 n FROM p ORDER BY n DESC) t)",
		"SELECT x.c, x.n FROM (SELECT ARRAY_AGG(STRUCT(c, n) ORDER BY n DESC LIMIT 10) AS best FROM p), UNNEST(best) AS x",
		"MATCH (p:Part) WITH p ORDER BY p.at DESC LIMIT 1000 MATCH (p)-[:OF]->(c:Color) RETURN c.name AS c, sum(p.n) AS n",
		"MATCH (p:Part) WITH p ORDER BY p.at DESC LIMIT 1000 WITH p.c AS c, sum(p.n) AS n RETURN c, n",
		"MATCH (p:Part)-->(c:Color) RETURN c.name AS c, sum(p.n) AS n ORDER BY n DESC LIMIT 10",
		"MATCH (p:Part)--(c:Color) RETURN c.name AS c, sum(p.n) AS n ORDER BY n DESC LIMIT 10",
		"SELECT c, n FROM (SELECT t.*, ROWNUM r FROM (SELECT c, n FROM p ORDER BY n DESC) t) WHERE r BETWEEN 1 AND 10",
		"SELECT c, sum(n) AS n FROM p WHERE ROWNUM <= 1000 GROUP BY c",
		"SELECT c, n FROM p LIMIT toInteger(10)",
		"SELECT c, n FROM (SELECT c, n FROM p ORDER BY n DESC) WHERE ROWNUM < 11",
		"MATCH (p:Part) -- (c:Color) RETURN c.name AS c, sum(p.n) AS n ORDER BY n DESC LIMIT 10",
		"MATCH (p:Part) <-- (c:Color) RETURN c.name AS c, sum(p.n) AS n ORDER BY n DESC LIMIT 10",
		"SELECT c, n FROM p WHERE EXISTS (SELECT 1 FROM (SELECT c FROM p ORDER BY n DESC LIMIT 10) t WHERE t.c = p.c)",
		"SELECT c, n FROM p ORDER BY n DESC LIMIT '10'",
		"MATCH (p:Part {kind: 'x'}) RETURN p.c AS c, sum(p.n) AS n ORDER BY n DESC LIMIT toInteger(10)",
		"SELECT c, n FROM p FETCH FIRST 10 ROWS WITH TIES",
		"WITH most AS (SELECT c, n FROM p ORDER BY n DESC LIMIT 1000) SELECT c, sum(n) FROM most GROUP BY c",
	} {
		assert.True(t, cutsRows(s, 10), s)
	}
	for _, s := range []string{
		"SELECT c, sum(n) AS parts FROM p GROUP BY c ORDER BY parts DESC",
		"SELECT c, sum(n) AS parts FROM p GROUP BY c ORDER BY parts DESC LIMIT 11",
		"SELECT TOP (100) c, n FROM p",
		"SELECT c, n FROM p ORDER BY n OFFSET 0 ROWS FETCH NEXT 100 ROWS ONLY",
		"SELECT c, n FROM p LIMIT ALL",
		`SELECT c, sum(n) AS n FROM p WHERE c ~ '^\d+$' GROUP BY c LIMIT 100`,
		`SELECT c, sum(n) AS n FROM p WHERE c ~ '^\d+$' GROUP BY c LIMIT 100 OFFSET 0`,
		"MATCH (p:Part {kind: 'x'}) RETURN p.c AS c, sum(p.n) AS n LIMIT 100",
		"SELECT c, sum(n) AS n FROM p WHERE day = (SELECT day FROM p ORDER BY day DESC LIMIT 1) GROUP BY c",
		"SELECT c, sum(n) AS n FROM p WHERE EXISTS (SELECT 1 FROM q WHERE q.id = p.id LIMIT 1) GROUP BY c",
		"SELECT x, count(*) AS n FROM p, UNNEST(tags) AS x WITH OFFSET AS i GROUP BY x",
		"SELECT c, n FROM p LIMIT 0, 100",
		"SELECT c, n FROM p WHERE ROWNUM <= 1000",
		"SELECT c, n FROM (SELECT c, n FROM p ORDER BY n DESC) WHERE ROWNUM < 12",
		"SELECT c, sum(n) AS n FROM p WHERE offset IN (1, 2) GROUP BY c",
		"SELECT c, n FROM p ORDER BY n LIMIT 100 OFFSET 0;",
		"SELECT c, n FROM p LIMIT 100 FORMAT JSON",
		"SELECT c, n FROM p FETCH FIRST 100 ROWS WITH TIES",
		"MATCH (p:Part {kind: 'x'}) RETURN p.c AS c, sum(p.n) AS n SKIP 0 LIMIT 100",
		"MATCH (p:Part)-->(c:Color) RETURN c.name AS c, sum(p.n) AS n LIMIT 100",
		`SELECT TOP 100 c, n FROM p WHERE c <> 'a\b'`,
		`SELECT c, n FROM p WHERE p.limit > 5 AND c ~ '\d'`,
		`SELECT c, n FROM p WHERE note <> 'top \ x'`,
		"SELECT skip AS c, count(*) AS n FROM p GROUP BY skip",
		"SELECT limit, sum(n) AS n FROM p GROUP BY limit ORDER BY n",
		"SELECT top AS c, count(*) AS n FROM p GROUP BY top",
		"SELECT c, n FROM p WHERE limit IS NOT NULL",
		`SELECT c, credit_limit FROM p WHERE "limit" > 5 -- LIMIT 10`,
		"SELECT p.c, p.limit FROM p WHERE p.top = 'LIMIT 10'",
	} {
		assert.False(t, cutsRows(s, 10), s)
	}
}

// Seen in use: over the ten colours used most stood 1,571,562, their sum, where all parts come to 1,929,178.
func TestAChartOfTheTopHasNoTotal(t *testing.T) {
	const statement = "SELECT color, sum(quantity) AS parts FROM inventory_parts GROUP BY color ORDER BY parts DESC"
	columns, rows := []string{"color", "parts"}, [][]string{{"Black", "396589"}, {"White", "221570"}, {"Grey", "100"}}
	for bound, cut := range map[string]bool{"": false, " LIMIT 3": true, " LIMIT 4": false} {
		card := PageCard(QueryCard{Statement: statement + bound}, columns, rows, false, time.Now())
		require.NotNil(t, card.Chart)
		assert.Equal(t, cut, card.Chart.Cut, bound)
		_, shown, _ := card.Headline()
		note := whole(chartNote(card.Chart, card.display()))
		if cut {
			assert.Empty(t, shown)
			assert.NotContains(t, note, "618259")
			assert.Contains(t, note, "never give the sum of these as the total of all")
			assert.Equal(t, ChartBar, card.Chart.Kind, "three of many are no shares of a whole")
		} else {
			assert.NotEmpty(t, shown, bound)
			assert.Contains(t, strings.ReplaceAll(note, ",", ""), "618259", bound)
		}
	}
	assert.True(t, PageCard(QueryCard{Statement: statement}, columns, rows, true, time.Now()).Chart.Cut, "a result cut by Marmot itself")
}

// A card saved before charts said so is still the same card.
func TestAnOlderCardOfTheTopIsTheSame(t *testing.T) {
	columns, rows := []string{"color", "parts"}, [][]string{{"A", "9"}, {"B", "8"}, {"C", "7"}, {"D", "6"}, {"E", "5"}, {"F", "4"}}
	now := PageCard(QueryCard{Statement: "SELECT color, parts FROM p ORDER BY parts DESC LIMIT 6"}, columns, rows, false, time.Now())
	old, chart := *now, *now.Chart
	chart.Cut = false
	old.Chart, old.Rows = &chart, now.Rows[:cardRows]
	same, _ := SameAsCard(&old, now)
	assert.True(t, same)
}

// "Covers every row of visits" is true of what each bar adds up, and beside the top three it reads as if they were all.
func TestEveryRowIsNotSaidOfTheTop(t *testing.T) {
	const statement = "SELECT kind, sum(fee) AS fees FROM visits GROUP BY kind ORDER BY fees DESC"
	rows := [][]string{{"kind", "fees"}, {"Tour", "9"}, {"Talk", "8"}, {"Walk", "7"}}
	for bound, every := range map[string]bool{"": true, " LIMIT 100": true, " LIMIT 3": false, " FETCH FIRST 3 ROWS ONLY": false} {
		_, card := readTurnOn(clickhouseTables(), "", ranQuery{statement + bound, rows})
		assert.Equal(t, every, strings.Contains(card.basis(), "every row"), bound)
		page := PageCard(QueryCard{Statement: statement + bound, Basis: "Covers every row of visits."}, rows[0], rows[1:], false, time.Now())
		assert.Equal(t, every, page.Basis != "", bound)
	}
}

func TestNoTotalOfASeriesThatMayBeCut(t *testing.T) {
	var rows [][]string
	for _, d := range []string{"01", "02", "03", "04", "05"} {
		rows = append(rows, []string{"2026-10-" + d, "EC2", "10"}, []string{"2026-10-" + d, "S3", "7"})
	}
	for _, total := range []bool{true, false} {
		bound := ""
		if !total {
			bound = " LIMIT 10"
		}
		card := PageCard(QueryCard{Statement: "SELECT day, service, sum(cost) AS cost FROM costs GROUP BY day, service ORDER BY day" + bound}, []string{"day", "service", "cost"}, rows, false, time.Now())
		require.NotNil(t, card.Chart)
		require.Equal(t, ChartMultiples, card.Chart.Kind)
		assert.Equal(t, total, strings.Contains(whole(chartNote(card.Chart, card.display())), "total over the span"), bound)
	}
}

func TestAnOlderCardOfPartsIsTheSame(t *testing.T) {
	columns, rows := []string{"color", "parts"}, [][]string{{"A", "9"}, {"B", "8"}, {"C", "7"}}
	old := PageCard(QueryCard{Statement: "SELECT color, parts FROM p", Chart: &Chart{Kind: ChartStacked, X: "color", Y: "parts"}}, columns, rows, false, time.Now())
	require.Equal(t, ChartStacked, old.Chart.Kind)
	old.Statement += " ORDER BY parts DESC LIMIT 3"
	now := PageCard(QueryCard{Statement: old.Statement, Chart: old.Chart}, columns, rows, false, time.Now())
	same, _ := SameAsCard(old, now)
	assert.True(t, same)
}

// Seen in use: "Which ten colours are used most" drew seven bars and "3 others shown".
func TestATopTenDrawsTen(t *testing.T) {
	const statement = "SELECT color, sum(quantity) AS parts FROM p GROUP BY color ORDER BY parts DESC"
	var rows [][]string
	for i := range 12 {
		rows = append(rows, []string{string(rune('A' + i)), strconv.Itoa(100 - i)})
	}
	bars := func(statement string, n int) (drawn int, folded bool) {
		c := PageCard(QueryCard{Statement: statement}, []string{"color", "parts"}, rows[:n], false, time.Now()).Chart
		require.NotNil(t, c)
		return len(c.Rows), c.Other != nil
	}
	for _, n := range []int{9, 10, 12} {
		drawn, folded := bars(fmt.Sprintf("%s LIMIT %d", statement, n), n)
		assert.Equal(t, n, drawn)
		assert.False(t, folded)
	}
	drawn, folded := bars(statement, 10)
	assert.Equal(t, foldAfter, drawn, "nobody asked for ten, there are ten")
	assert.True(t, folded)

	card := *PageCard(QueryCard{Statement: statement + " LIMIT 10"}, []string{"color", "parts"}, rows[:10], false, time.Now())
	card.Rows = card.Rows[:cardRows]
	now := &QueryCard{Columns: []string{"color", "parts"}, Rows: rows[:10], RowCount: 10}
	same, whole := SameAsCard(&card, now)
	assert.True(t, same)
	assert.True(t, whole)
	older := *card.Chart
	older.fold(955, 276)
	card.Chart = &older
	same, _ = SameAsCard(&card, now)
	assert.True(t, same, "a card saved while the last three were folded")
}
