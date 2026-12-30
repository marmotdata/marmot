package sensitivity

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// typed is a table of a provider with columns written as "name type", apart from each other by a comma.
func typed(provider, name, columns string) Asset {
	a := Asset{MRN: "mrn://asset/table/" + provider + "/shop.public." + strings.ToLower(name), Name: name}
	for c := range strings.SplitSeq(columns, ", ") {
		n, kind, _ := strings.Cut(c, " ")
		a.Columns = append(a.Columns, Column{Name: n, Type: kind})
	}
	return a
}

func judge(t *testing.T, statement, columns string, a Asset) Held {
	t.Helper()
	return NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}}).Classify(t.Context(), rows(statement, strings.Split(columns, ","), a.MRN))
}

func TestATableOfSomethingElseIsReadForAllButThePeopleInIt(t *testing.T) {
	orders := typed("postgresql", "orders", "id integer, order_number text, status text, source text, product_name text, total numeric, paid boolean, buyer_first_name text, promo_code text, remarks text, created_at timestamp")
	bookings := typed("postgresql", "bookings", "id integer, room_type text, first_name text, last_name text, date_of_birth date, nights integer, price numeric, arrives date, wishes text")
	products := typed("postgresql", "products", "id integer, name text, category text, price numeric, designer_first_name text, designer_last_name text")
	books := typed("postgresql", "books", "id integer, title text, author text, genre text, author_last_name text, pages integer")
	accounts := typed("postgresql", "accounts", "id integer, login text, password_hash text, name text, balance numeric, opened_at timestamp, status text")
	for _, q := range []struct {
		a                  Asset
		statement, columns string
	}{
		{orders, "SELECT date_trunc('month', created_at) AS month, sum(total) AS revenue FROM orders GROUP BY 1 ORDER BY 1", "month,revenue"},
		{orders, "SELECT created_at::date AS day, count(*) FROM orders GROUP BY 1", "day,count"},
		{orders, "SELECT order_number, total FROM orders ORDER BY total DESC LIMIT 5", "order_number,total"},
		{orders, "SELECT source, count(*) FROM orders WHERE paid GROUP BY source", "source,count"},
		{orders, "SELECT product_name, sum(total) AS sum FROM orders GROUP BY product_name", "product_name,sum"},
		{orders, "SELECT promo_code, count(*) FROM orders GROUP BY promo_code", "promo_code,count"},
		{bookings, "SELECT room_type, avg(price) AS price FROM bookings GROUP BY room_type", "room_type,price"},
		{bookings, "SELECT arrives, nights, price FROM bookings", "arrives,nights,price"},
		{products, "SELECT name, price FROM products ORDER BY price DESC LIMIT 5", "name,price"},
		{products, "SELECT category, count(*) FROM products GROUP BY category", "category,count"},
		{books, "SELECT author, count(*) FROM books GROUP BY author", "author,count"},
		{books, "SELECT title, pages FROM books WHERE genre = 'crime'", "title,pages"},
		{accounts, "SELECT opened_at, status, balance FROM accounts", "opened_at,status,balance"},
	} {
		held := judge(t, q.statement, q.columns, q.a)
		assert.Equal(t, Clean, held.Class, "%s: %s", q.statement, held.Why)
		assert.Empty(t, PickedBy(q.statement, []Asset{q.a}), q.statement)
	}
	for _, q := range []struct {
		a                 Asset
		column, says, why string
	}{
		{orders, "remarks", "orders.remarks", "because orders.buyer_first_name holds people's names"},
		{bookings, "wishes", "bookings.wishes", "because bookings.first_name holds people's names"},
		{accounts, "login", "accounts.login", "because accounts.login holds what people sign in with"},
	} {
		for _, s := range []string{"SELECT " + q.column + " FROM " + q.a.Name, "SELECT " + q.column + ", count(*) FROM " + q.a.Name + " GROUP BY " + q.column} {
			held := judge(t, s, strings.TrimSuffix(q.column+","+strings.Repeat("count", strings.Count(s, "count")), ","), q.a)
			assert.Equal(t, Sensitive, held.Class, s)
			assert.Equal(t, "Read "+q.says+", "+q.why, held.Why)
		}
		assert.Equal(t, q.says, PickedBy("SELECT count(*) FROM "+q.a.Name+" WHERE "+q.column+" = 'x'", []Asset{q.a}))
	}
	for _, column := range []string{"buyer_first_name"} {
		assert.Equal(t, Sensitive, judge(t, "SELECT "+column+" FROM orders", column, orders).Class, column)
	}
	assert.Equal(t, Sensitive, judge(t, "SELECT date_of_birth FROM bookings", "date_of_birth", bookings).Class)
}

func TestATableInLettersNoListKnowsKeepsItsText(t *testing.T) {
	a := typed("postgresql", "მომხმარებლები", "id integer, status text, remarks text, total numeric")
	const from = ` FROM "მომხმარებლები" GROUP BY `
	assert.Equal(t, Clean, judge(t, "SELECT status, count(*)"+from+"status", "status,count", a).Class)
	assert.Equal(t, Clean, judge(t, "SELECT status, sum(total)"+from+"status", "status,sum", a).Class)
	assert.NotEqual(t, Clean, judge(t, "SELECT remarks, count(*)"+from+"remarks", "remarks,count", a).Class)
	assert.Equal(t, "მომხმარებლები.remarks", PickedBy(`SELECT count(*) FROM "მომხმარებლები" WHERE remarks = 'x'`, []Asset{a}))
	assert.False(t, a.HoldsPeople())
}

func TestCustomersAreGroupedByWhatManyShare(t *testing.T) {
	for _, column := range strings.Fields("county province district territory market segment segmento c_mktsegment subscription membership plan tier timezone device age_band land plan_code") {
		a := typed("postgresql", "customers", "id integer, "+column+" text")
		held := judge(t, "SELECT "+column+", count(*) FROM customers GROUP BY "+column, column+",count", a)
		assert.Equal(t, Clean, held.Class, "%s: %s", column, held.Why)
	}
}

func TestPeopleAreCountedByMonthInEverySpelling(t *testing.T) {
	for provider, spellings := range map[string][]string{
		"postgresql": {"date_trunc('month', at)", "date_trunc('week', c.at)::date", "extract(year FROM at)", "to_char(at, 'YYYY-MM')", "to_char(date_trunc('quarter', at), 'YYYY-MM-DD')", "date_part('year', at)", "to_char(at::date, 'IYYY-IW')", "date_trunc('month', at AT TIME ZONE 'UTC')", "cast(date_trunc('month', at) AS date)"},
		"mysql":      {"DATE_FORMAT(at, '%Y-%m')", "YEAR(at)", "month(at)", "YEARWEEK(at, 1)", "quarter(at)", "monthname(at)", "last_day(at)"},
		"sql-server": {"datepart(quarter, at)", "FORMAT(at, 'yyyy-MM')", "datetrunc(month, at)", "year(at)", "datename(month, at)", "dateadd(month, datediff(month, 0, at), 0)", "dateadd(mm, datediff(m, 0, at), 0)", "dateadd(week, datediff(week, '19000101', at), '19000101')", "format(at, 'MM')"},
		"bigquery":   {"DATE_TRUNC(DATE(at), MONTH)", "TIMESTAMP_TRUNC(at, WEEK(MONDAY))", "FORMAT_DATE('%Y-%m', at)", "EXTRACT(ISOWEEK FROM at)"},
		"clickhouse": {"toStartOfMonth(at)", "toYYYYMM(at)", "toMonday(at)"},
		"duckdb":     {"strftime(at, '%Y-%m')"},
		"sqlite":     {"strftime('%Y-%m', at)"},
		"oracle":     {"trunc(at, 'MM')", "TRUNC(at, 'Q')", "trunc(at, 'IW')", "to_char(at, 'YYYY-MM')"},
		"databricks": {"date_format(at, 'yyyy-MM')", "trunc(at, 'MM')"},
		"snowflake":  {"date_trunc('MONTH', at)", "to_char(at, 'YYYY-MM')"},
	} {
		kind := map[bool]string{true: "text", false: "timestamp"}[provider == "sqlite"]
		a := typed(provider, "customers", "id integer, plan text, at "+kind+", dob "+kind)
		for _, cut := range spellings {
			for s, columns := range map[string]string{
				"SELECT " + cut + " AS period, count(*) AS n FROM customers c GROUP BY " + cut + " ORDER BY " + cut: "period,n",
				"SELECT " + cut + " AS period, plan, count(*) AS n FROM customers c GROUP BY 1, 2 ORDER BY 1":       "period,plan,n",
				"SELECT count(*) AS n, " + cut + " AS period FROM customers c GROUP BY period ORDER BY n DESC":      "n,period",
			} {
				held := judge(t, s, columns, a)
				assert.Equal(t, Clean, held.Class, "%s: %s: %s", provider, s, held.Why)
				assert.Empty(t, PickedBy(s, []Asset{a}), s)
				born := strings.NewReplacer("c.at", "c.dob", "at)", "dob)", "at,", "dob,", "at:", "dob:", "at AT", "dob AT").Replace(s)
				assert.NotEqual(t, Clean, judge(t, born, columns, a).Class, born)
			}
		}
	}
	a := typed("postgresql", "customers", "id integer, at timestamp, email text, status text")
	for _, cut := range []string{"date_trunc('day', at)", "date_trunc('minute', at)", "extract(epoch FROM at)", "to_char(at, 'YYYY-MM-DD')", "to_char(at, 'MI')", "to_char(at, 'YYYY-MM HH24')", "date_part('second', at)", "format(at, 'yyyy')", "to_char(email, 'YYYY')", "date_trunc('month', email)", "date_trunc('m', at)", "trunc(at)", "trunc(at, 'DD')", "date_trunc('w', at) || id", "dateadd(month, 1, at)", "dateadd(day, datediff(day, 0, at), 0)", "datediff(m, 0, at)", "last_day(at, 'day')", "to_char(at, 'TM')", "date_format(at, 'yyyy-MM-dd')", "year(at) + second(at)"} {
		s := "SELECT " + cut + " AS period, count(*) AS n FROM customers GROUP BY 1"
		assert.NotEqual(t, Clean, judge(t, s, "period,n", a).Class, s)
	}
	for _, s := range []string{
		"SELECT date_trunc('month', at) AS period, count(*) AS n FROM customers GROUP BY at",
		"SELECT at AS period, count(*) AS n FROM customers GROUP BY date_trunc('month', at)",
		"SELECT email AS period, count(*) AS n FROM customers GROUP BY 1",
		"SELECT status AS period, count(*) AS n FROM customers GROUP BY status, id",
		"SELECT date_trunc('month', at) AS period, count(*) AS n FROM customers GROUP BY 1, id",
		"SELECT status AS period, count(*) AS n FROM customers GROUP BY 2",
		"SELECT status AS period, count(*) AS n FROM customers GROUP BY 3",
	} {
		assert.NotEqual(t, Clean, judge(t, s, "period,n", a).Class, s)
	}
	for _, by := range []string{"status, id", "date_trunc('month', at), id"} {
		assert.NotEmpty(t, PickedBy("SELECT count(*) FROM customers GROUP BY "+by, []Asset{a}), by)
	}
}

func TestAMarkIsOneWhereItIsMeant(t *testing.T) {
	for text, want := range map[string]bool{
		"do not share": true, "Orders. Do not share!": true, "do_not_share": true, "Read this first: do not share": true, "Two rows do not share an order number": false, "They do not share": false,
		"No HIPAA data": false, "No PII": false, "Orders of the year. No PII.": false, "Contains no personal data": false, "non-PII": false, "not confidential": false,
		"No PII may leave this table": true, "no longer PII": true, "No PII but the names are confidential": true, "No PII. Confidential.": true, "PII": true, "HIPAA": true, "Holds HIPAA data": true, "not only confidential": true,
	} {
		assert.Equal(t, want, sensitiveText(text), text)
		assert.Equal(t, want, sensitiveLabel(text), text)
	}
}

func TestSomeWordsNoLongerMakeATableOnePeopleAreIn(t *testing.T) {
	assert.False(t, typed("postgresql", "repositories", "id integer, full_name text, name text, language text").HoldsPeople())
	assert.False(t, typed("postgresql", "countries", "id integer, name text, pib numeric").HoldsPeople())
	assert.False(t, typed("postgresql", "cranes", "id integer, name text, hired boolean").HoldsPeople())
	for _, column := range strings.Fields("hiv_status pregnancy_status immigration_status absence_reason dismissal_reason skin_color") {
		a := typed("postgresql", "cases", "id integer, "+column+" text")
		assert.Equal(t, Sensitive, judge(t, "SELECT "+column+", count(*) FROM cases GROUP BY "+column, column+",count", a).Class, column)
	}
}

func TestWhatNamesMeanIsKeptInABoundedStore(t *testing.T) {
	for i := range maxKept + 10 {
		meaningOf(fmt.Sprintf("column_%d", i))
	}
	meaningOf(strings.Repeat("z", longName))
	assert.LessOrEqual(t, len(meanings.of), maxKept)
	assert.NotContains(t, meanings.of, strings.Repeat("z", longName))
}

func TestARoleOrAnAgeSaysThatATableHoldsPeople(t *testing.T) {
	for table, columns := range map[string]string{
		"whistleblowing_reports": "id integer, reporter text, received_on date", "abortions": "id integer, gestation_weeks numeric", "debtors": "id integer, name text, iban text, balance numeric", "helpline_calls": "id integer, caller_age integer",
		"hostel_beds": "id integer, occupant text", "ivf_cycles": "id integer, partner_a text", "probation_orders": "id integer, offender_ref text, officer text", "school_exclusions": "id integer, pupil_no text", "plots": "id integer, tenant text", "x": "id integer, name text, age integer",
	} {
		assert.True(t, typed("postgresql", table, columns).HoldsPeople(), table)
	}
	for table, columns := range map[string]string{
		"cars": "id integer, driver text", "licences": "id integer, officer text", "invoices": "id integer, tenant_id uuid", "suppliers": "id integer, name text, address text, phone text, email text", "stores": "id integer, name text, phone text", "filialen": "id integer, name text, ort text, telefon text, email text",
		"issues": "id integer, reporter_id integer, title text", "players_scores": "id integer, score integer", "files": "id integer, name text, message_age integer",
	} {
		assert.False(t, typed("postgresql", table, columns).HoldsPeople(), table)
	}
	marks := typed("postgresql", "notes", "id integer, id_eleve integer, matiere text")
	assert.True(t, marks.HoldsPeople())
	assert.Equal(t, Clean, judge(t, "SELECT matiere, count(*) FROM notes GROUP BY matiere", "matiere,count", marks).Class)
	debtors := typed("postgresql", "debtors", "id integer, name text, iban text, balance numeric, remarks text")
	assert.Equal(t, Clean, judge(t, "SELECT name, balance FROM debtors", "name,balance", debtors).Class)
	assert.Equal(t, "Read debtors.remarks, because debtors.iban may be a person's", judge(t, "SELECT remarks FROM debtors", "remarks", debtors).Why)
}
