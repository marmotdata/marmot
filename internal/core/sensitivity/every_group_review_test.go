package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func judgeAll(t *testing.T, statement, columns string, read ...Asset) Held {
	t.Helper()
	known, mrns := map[string]Asset{}, []string{}
	for _, a := range read {
		known[a.MRN], mrns = a, append(mrns, a.MRN)
	}
	return NewClassifier(fakeCatalog{assets: known}).Classify(t.Context(), rows(statement, strings.Split(columns, ","), mrns...))
}

// A figure of each group is a figure of each customer where the groups are one customer each, whether or not the result says who it is.
func TestReviewAGroupThatIsNotShownIsLookedAt(t *testing.T) {
	customers := typed("postgresql", "customers", "id integer, town text, status text, company text, joined date, birthday date, spent numeric, first_name text, email text, note text")
	orders := typed("postgresql", "orders", "id integer, customer_id integer, status text, total numeric, placed date, customer text")
	const of = " FROM customers"
	const both = " FROM orders o JOIN customers c ON c.id = o.customer_id"
	for _, c := range []struct {
		from, by string
		clean    bool
	}{
		{of, "town", true}, {of, "town, status", true}, {of, "town, company", true}, {of, "town, joined", true}, {of, "town, date_trunc('month', joined)", true},
		{of, "town, id", false}, {of, "id, town", false}, {of, `town, "id"`, false}, {of, "town, customers.id", false}, {of, "town, first_name", false}, {of, "town, email", false}, {of, "town, note", false},
		{of, "town, birthday", false}, {of, "town, date_trunc('month', birthday)", false}, {of, "town, date_trunc('day', joined)", false}, {of, "town, id % 1000", false}, {of, "ROLLUP (town, id)", false}, {of, "GROUPING SETS ((town), (id))", false},
		{both, "c.town", true}, {both, "c.town, o.status", true}, {both, "c.town, date_trunc('month', o.placed)", true}, {both, "c.town, c.status", true},
		{both, "c.town, c.id", false}, {both, "c.town, o.customer", false}, {both, "c.town, c.email", false}, {both, "c.town, date_trunc('month', c.birthday)", false},
	} {
		read, town, figure := []Asset{customers}, "town", "spent"
		if c.from == both {
			read, town, figure = []Asset{customers, orders}, "c.town", "o.total"
		}
		for _, shown := range []string{town + ", sum(" + figure + ") AS n", town + ", avg(" + figure + ") AS n", "count(*) AS town, sum(" + figure + ") AS n"} {
			s := "SELECT " + shown + c.from + " GROUP BY " + c.by
			assert.Equal(t, c.clean, judgeAll(t, s, "town,n", read...).Class == Clean, s)
			if !c.clean {
				continue
			}
			assert.Empty(t, PickedBy(s, read), s)
		}
	}
}

// What the group is of is asked of its own table where two have a column of that name.
func TestReviewAGroupIsOfItsOwnTable(t *testing.T) {
	customers := typed("postgresql", "customers", "id integer, name text, town text")
	shops := typed("postgresql", "shops", "id integer, name text, town text")
	const from = " FROM customers c JOIN shops s ON s.town = c.town GROUP BY "
	for by, clean := range map[string]bool{"s.town, s.name": true, "s.town, s.id": true, "s.town, c.town": true, "s.town, c.name": false, "s.town, c.id": false} {
		s := "SELECT s.town, count(*) AS n, count(DISTINCT c.town) AS last" + from + by
		assert.Equal(t, clean, judgeAll(t, s, "town,n,last", customers, shops).Class == Clean, s)
	}
	s := "SELECT s.name, count(*) AS n" + from + "c.name"
	assert.NotEqual(t, Clean, judgeAll(t, s, "name,n", customers, shops).Class, s)
}

// Spellings that cut a date to no more than its week in one dialect and leave its day, or say another thing, in another.
func TestReviewPeriodsAreThoseOfTheDialect(t *testing.T) {
	for provider, spellings := range map[string]map[string]bool{
		"oracle":     {"trunc(at, 'WW')": true, "trunc(at, 'Y')": true, "last_day(at)": true, "trunc(at)": false, "trunc(at, 'D')": false, "trunc(at, 'DAY')": false, "trunc(at, 'J')": false, "trunc(at, 'MI')": false, "to_char(at, 'TM')": false, "to_char(at, 'FMMonth')": true, "trunc(id, 'MM')": false},
		"databricks": {"date_format(at, 'yyyyMM')": true, "date_format(at, 'yyyy-mm')": false, "date_format(at, 'D')": false, "last_day(at)": true, "dateadd(month, 1, at)": false, "trunc(at, 'DAY')": false, "datediff(month, '1900-01-01', at)": true, "datediff(at, '1900-01-01')": false},
		"sql-server": {"format(at, 'M')": false, "format(at, 'm')": false, "format(at, ' M')": true, "format(at, 'yyMM')": true, "datediff(m, 0, at)": true, "datediff(mi, 0, at)": false, "datediff(y, 0, at)": false, "datediff(w, 0, at)": false, "dateadd(month, datediff(day, 0, at), 0)": false, "dateadd(month, datediff(month, 0, at), at)": false, "dateadd(month, datediff(month, 0, at), id)": false},
		"snowflake":  {"last_day(at)": true, "last_day(at, 'week')": false, "last_day(at, day)": false, "trunc(at, 'm')": false, "datediff(m, '2020-01-01', at)": false, "datediff('month', '2020-01-01', at)": true, "dateadd('month', 1, at)": false},
		"mysql":      {"last_day(at)": true, "datediff(at, '2020-01-01')": false, "date_format(at, '%Y%j')": false, "extract(day_hour FROM at)": false},
		"redshift":   {"trunc(at)": false, "datediff(month, '2020-01-01', at)": true, "datediff(m, '2020-01-01', at)": false},
		"bigquery":   {"last_day(at)": true, "last_day(at, DAY)": false, "date_trunc(at, DAY)": false},
	} {
		for _, kind := range []string{"date", "timestamp"} {
			a := typed(provider, "customers", "id integer, at "+kind+", email text")
			for by, clean := range spellings {
				s := "SELECT " + by + " AS period, count(*) AS n FROM customers GROUP BY " + by
				assert.Equal(t, clean, judge(t, s, "period,n", a).Class == Clean, "%s, %s: %s", provider, kind, s)
			}
		}
	}
}
