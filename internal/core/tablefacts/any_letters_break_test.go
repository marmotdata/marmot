package tablefacts

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// filled gives a table made by named 40 rows in which the i-th column is empty as often as empties says.
func (b *bench) filled(table string, columns []string, empties func(i int) int) {
	b.Helper()
	b.exec(`DELETE FROM shop.` + table)
	quoted, values := make([]string, len(columns)), make([]string, len(columns))
	for i, c := range columns {
		quoted[i], values[i] = `"`+c+`"`, fmt.Sprintf("CASE WHEN n > %d THEN 'x' END", empties(i))
	}
	b.exec(`INSERT INTO shop.` + table + ` (first, ` + strings.Join(quoted, ", ") + `) SELECT 'x', ` + strings.Join(values, ", ") + ` FROM generate_series(1, 40) n`)
}

// emptyRows is how many rows of a column have no value, counted by the database another way than Marmot does.
func (b *bench) emptyRows(table, column string) (n int64) {
	b.Helper()
	require.NoError(b, b.db.QueryRow(context.Background(), `SELECT count(*) FROM shop.`+table+` WHERE "`+column+`" IS NULL`).Scan(&n))
	return n
}

// Each count is that of its own column, in one statement for the whole table, and no value of any of them is asked for.
func TestCountsOfColumnsOfAnyLettersAreRight(t *testing.T) {
	t.Parallel()
	columns := []string{"closed_at", "état", "etat", "êtat", "Étape", "größe", "статус", "Заказ №2", "状态", "金额_2", "ステータス", "상태", "الحالة", "סטטוס", "स्थिति", "สถานะ", "trạng_thái", "դաշտ", "ველი", "date de création", "état  du  client", "ŻÓŁĆ", "note", strings.Repeat("д", 31), strings.Repeat("状", 21)}
	left := map[string]bool{"Заказ №2": true}
	b := newBench(t)
	a := b.named("jobs", columns...)
	b.filled("jobs", columns, func(i int) int { return (i*7 + 1) % 41 })
	b.check()
	got := b.facts(a)
	for _, c := range columns {
		m, ok := got[c]
		assert.Equal(t, !left[c], ok, c)
		if ok {
			assert.Equal(t, []int64{40, b.emptyRows("jobs", c)}, []int64{m.Rows, m.Empty}, c)
			if strings.ContainsFunc(c, func(r rune) bool { return r > 127 }) {
				assert.Empty(t, m.Values, c)
			}
		}
	}
	for _, s := range b.source.asked {
		if strings.Contains(s, "GROUP BY") {
			assert.False(t, strings.ContainsFunc(s, func(r rune) bool { return r > 127 }), s)
		}
	}
	counts := 0
	for _, s := range b.source.asked {
		if strings.HasPrefix(s, "SELECT count(*)") {
			counts++
		}
	}
	assert.Equal(t, 1, counts, "%q", b.source.asked)
}

// Names that differ in capitals or in how an accent is typed are never taken for each other, and the rest of the table is counted.
func TestLikeNamesOfAnyLettersAreNotMixedUp(t *testing.T) {
	t.Parallel()
	const apart = "e\u0301tat"
	for i, c := range []struct{ columns, counted []string }{
		{[]string{"état", "ÉTAT", "größe", "closed_at"}, []string{"größe", "closed_at"}},
		{[]string{"état", apart, "closed_at"}, []string{"état", "closed_at"}},
		{[]string{apart, "größe", "closed_at"}, []string{"größe", "closed_at"}},
		{[]string{"статус", "Статус", "status"}, []string{"status"}},
		{[]string{"\u017ftatus", "status", "état"}, []string{"status", "état"}},
		{[]string{"σας", "σασ", "closed_at"}, []string{"closed_at"}},
	} {
		b := newBench(t)
		a := b.named("jobs", c.columns...)
		b.filled("jobs", c.columns, func(i int) int { return 5 + 3*i })
		b.check()
		got := b.facts(a)
		delete(got, "first")
		assert.Len(t, got, len(c.counted), "%d: %v", i, got)
		for _, n := range c.counted {
			require.Contains(t, got, n, "%d", i)
			assert.Equal(t, b.emptyRows("jobs", n), got[n].Empty, "%d: %s", i, n)
		}
	}
}

// namesInPlainLetters is what Names was while it knew only the letters a to z.
func namesInPlainLetters(statement, name string) bool {
	in := func(i int) bool {
		return i >= 0 && i < len(statement) && (statement[i] == '_' || statement[i] >= '0' && statement[i] <= '9' || statement[i] >= 'a' && statement[i] <= 'z')
	}
	for i := 0; name != ""; {
		j := strings.Index(statement[i:], name)
		if j < 0 {
			return false
		}
		if start := i + j; !in(start-1) && !in(start+len(name)) {
			return true
		}
		i += j + 1
	}
	return false
}

func TestNamesInPlainLettersAreFoundAsBefore(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same names every time
	parts := []string{"a", "b", "ab", "aba", "_", "1", " ", ".", `"`, "`", "'", ",", "(", "-", "$", "#", "\n"}
	made := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		return b.String()
	}
	found := 0
	for range 300_000 {
		statement, name := made(r.IntN(14)), made(1+r.IntN(4))
		want := namesInPlainLetters(statement, name)
		if want {
			found++
		}
		if got := Names(statement, name); got != want {
			t.Fatalf("Names(%q, %q) = %v", statement, name, got)
		}
	}
	require.Greater(t, found, 10_000)
}

func TestWhatIsSaidOfAColumnOfAnyLetters(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	columns := []string{"état", "état client", "الحالة", "状态"}
	a := b.named("jobs", columns...)
	b.filled("jobs", columns, func(int) int { return 10 })
	b.check()
	var measured []Measured
	for _, m := range b.facts(a) {
		measured = append(measured, m)
	}
	table := Table{}.WithMeasured(measured)
	const said = " had no value (NULL) in 25% of rows (counted on 20 December 2026 in shop)."
	for column, want := range map[string]string{"état": "état" + said, "الحالة": "الحالة" + said, "状态": "状态" + said} {
		assert.Equal(t, []string{want}, table.Lines(`SELECT count(*) FROM jobs WHERE "`+column+`" IS NULL`, Room))
	}
	assert.Contains(t, table.Lines(`SELECT "état client" FROM jobs`, Room), `"état client"`+said)
	assert.Empty(t, table.Lines(`SELECT "états", "注文状态" FROM jobs`, Room))
}
