package assistant

import (
	"strings"
	"testing"
)

func TestAQueryOnTodayThatFoundNothingSaysToTryTheLatestDay(t *testing.T) {
	one := func(cells ...string) *QueryCard {
		return &QueryCard{RowCount: 1, Columns: make([]string, len(cells)), Rows: [][]string{cells}}
	}
	cases := []struct {
		name      string
		statement string
		card      *QueryCard
		want      bool
	}{
		{"a sum of no rows", "SELECT sum(amount_usd) FROM costs.aws_daily WHERE date = today()", one("0"), true},
		{"no rows", "SELECT date, amount FROM t WHERE date >= today()", &QueryCard{RowCount: 0}, true},
		{"an average of no rows", "select avg(x) from t where day = CURRENT_DATE", one("nan"), true},
		{"nulls", "SELECT max(x), min(y) FROM t WHERE ts >= now()", one("NULL", ""), true},
		{"wrapped", "SELECT countIf(status = 'running') AS running FROM product.instances_daily FINAL WHERE snapshot_date = toDate(now())", one("0"), true},
		{"this month", "SELECT sum(x) FROM t WHERE date >= toStartOfMonth(today())", one("0"), true},
		{"cast", "SELECT count(*) FROM t WHERE d = CAST(now() AS date)", one("0"), true},
		{"mysql", "SELECT COUNT(*) FROM t WHERE d = CURDATE()", one("0"), true},
		{"a figure today", "SELECT sum(amount_usd) FROM costs.aws_daily WHERE date = today()", one("35.75"), false},
		{"rows today", "SELECT date, n FROM t WHERE date >= today()", &QueryCard{RowCount: 1, Rows: [][]string{{"2026-12-11", "0"}}}, false},
		{"not filtered on today", "SELECT sum(x) FROM t WHERE date = '2026-12-10'", one("0"), false},
		{"today as an upper bound", "SELECT sum(x) FROM t WHERE date < today()", one("0"), false},
		{"today as an inclusive upper bound", "SELECT sum(x) FROM t WHERE date <= today()", one("0"), false},
		{"not today", "SELECT sum(x) FROM t WHERE date != today()", one("0"), false},
		{"today only selected", "SELECT today(), sum(x) FROM t", one("0", "0"), false},
		{"cut short", "SELECT x FROM t WHERE d = today()", &QueryCard{RowCount: 500, Truncated: true, Rows: [][]string{{"0"}}}, false},
		{"no card", "SELECT x FROM t WHERE d = today()", nil, false},
	}
	for _, c := range cases {
		got := currentPeriodNote(c.statement, c.card)
		if (got != "") != c.want {
			t.Errorf("%s: note %q, want one: %v", c.name, got, c.want)
		}
		if got != "" && !strings.Contains(string(got), "latest day") {
			t.Errorf("%s: the note does not say what to query instead: %q", c.name, got)
		}
	}
}
