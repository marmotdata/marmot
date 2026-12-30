package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	plans    = "mrn://asset/table/postgresql/shop.public.plans"
	profiles = "mrn://asset/table/postgresql/shop.public.profiles"
)

func countCatalog() fakeCatalog {
	c := testCatalog()
	c.assets[customers] = Asset{MRN: customers, Name: "customers", Columns: []Column{
		{Name: "id"}, {Name: "name"}, {Name: "country"}, {Name: "plan"}, {Name: "email"}, {Name: "balance"}, {Name: "salary"}, {Name: "ref"},
		{Name: "segment", Description: "Holds the customer's phone"}, {Name: "home"}, {Name: "home.town"},
	}, Marked: []Column{{Name: "ref", Labels: []string{"pii"}}}}
	c.assets[orders] = Asset{MRN: orders, Name: "orders", Columns: []Column{{Name: "id"}, {Name: "customer_id"}, {Name: "total"}, {Name: "state"}, {Name: "note"}, {Name: "customer_email"}}}
	c.assets[plans] = Asset{MRN: plans, Name: "plans", Description: "Confidential pricing", Columns: []Column{{Name: "region"}, {Name: "price"}}}
	c.assets[profiles] = Asset{MRN: profiles, Name: "user_profiles"}
	return c
}

// result names as many columns as n says, none of them telling.
func result(n int) []string { return strings.Fields(strings.Repeat("c ", n)) }

func TestCountsOfSensitiveTablesAreClean(t *testing.T) {
	c := NewClassifier(countCatalog())
	for _, tc := range []struct {
		q    string
		n    int
		mrns []string
	}{
		{"SELECT country, count(*) FROM customers GROUP BY country", 2, []string{customers}},
		{"select Country, COUNT(*) as n from public.customers group by COUNTRY order by n desc limit 10;", 2, []string{customers}},
		{"SELECT c.country AS place, count(c.id) customers FROM shop.public.customers AS c GROUP BY c.country ORDER BY c.country ASC NULLS LAST", 2, []string{customers}},
		{"SELECT country, plan, count(*), avg(balance) FROM customers GROUP BY country, plan ORDER BY 3 DESC, 1", 4, []string{customers}},
		{"SELECT count(*) FROM customers", 1, []string{customers}},
		{"SELECT sum(balance), avg(c.balance) FROM customers c", 2, []string{customers}},
		{"SELECT count(email) FROM customers", 1, []string{customers}},
		{"SELECT count(DISTINCT lower(email)) AS n FROM customers", 1, []string{customers}},
		{"SELECT count(CASE WHEN salary > 10 THEN 1 END) FROM customers", 1, []string{customers}},
		// A sensitive column in a condition does not come out
		{"SELECT count(*) FROM orders WHERE customer_email IS NOT NULL", 1, []string{orders}},
		{"SELECT country, count(*) FROM customers WHERE email LIKE '%@example.com' AND (salary > 10 OR salary < 5) GROUP BY country HAVING max(salary) > 3", 2, []string{customers}},
		{"SELECT count(*) FROM customers WHERE extract(year FROM born) = 1990 AND joined > date '2026-01-01'", 1, []string{customers}},
		{"SELECT count(*) FROM customers WHERE name = 'it''s; -- from /* where'", 1, []string{customers}},
		// The grouping itself does not come out either
		{"SELECT count(*) FROM customers GROUP BY email", 1, []string{customers}},
		{`SELECT "country", count(*) FROM "public"."customers" GROUP BY "country"`, 2, []string{customers}},
		{"SELECT `country`, count(*) AS `n` FROM `shop.public.customers` GROUP BY `country`", 2, []string{customers}},
		{"SELECT c.country, count(*), sum(o.total) FROM customers c JOIN orders o ON o.customer_id = c.id GROUP BY c.country", 3, []string{customers, orders}},
		{"SELECT country, sum(total) FROM orders LEFT OUTER JOIN customers ON customers.id = orders.customer_id WHERE state = 'paid' GROUP BY country", 2, []string{customers, orders}},
		{"SELECT a.country, count(*) FROM customers a JOIN customers b USING (country) GROUP BY a.country", 2, []string{customers}},
		{"SELECT state, count(*) FROM orders CROSS JOIN customers GROUP BY state", 2, []string{orders, customers}},
		// Marked as a whole: only counts
		{"SELECT count(*) FROM leads", 1, []string{leads}},
		{"SELECT count(*), count(DISTINCT region) FROM plans WHERE price > 5", 2, []string{plans}},
		// The columns of the table need not be known to count its rows
		{"SELECT count(*) AS n FROM profiles", 1, []string{profiles}},
	} {
		o := rows(tc.q, result(tc.n), tc.mrns...)
		assert.Equal(t, Held{Class: Clean}, c.Classify(t.Context(), o), tc.q)
		// The names a server gives the result's columns do not matter
		o.Columns[0] = "count(email)"
		assert.Equal(t, Clean, c.Classify(t.Context(), o).Class, tc.q)
	}
}

func TestWhatIsNotCertainToBeCountsKeepsItsVerdict(t *testing.T) {
	c := NewClassifier(countCatalog())
	for _, tc := range []struct {
		q    string
		n    int
		mrns []string
	}{
		// Values under another function
		{"SELECT string_agg(email, ',') FROM customers", 1, []string{customers}},
		{"SELECT array_agg(email) FROM customers", 1, []string{customers}},
		{"SELECT min(email) FROM customers", 1, []string{customers}},
		{"SELECT max(salary) FROM customers", 1, []string{customers}},
		{"SELECT country, max(balance) FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT my.count(email) FROM customers", 1, []string{customers}},
		{`SELECT "count"(email) FROM customers`, 1, []string{customers}},
		// More than one plain column in a sum
		{"SELECT sum(salary) FROM customers", 1, []string{customers}},
		{"SELECT avg(ref) FROM customers", 1, []string{customers}},
		{"SELECT sum(salary::int) FROM customers", 1, []string{customers}},
		{"SELECT sum(cast(balance AS int)) FROM customers", 1, []string{customers}},
		{"SELECT sum(balance || email) FROM customers", 1, []string{customers}},
		{"SELECT sum(balance + salary) FROM customers", 1, []string{customers}},
		{"SELECT sum(DISTINCT balance) FROM customers", 1, []string{customers}},
		{"SELECT sum(balance) * 1 FROM customers", 1, []string{customers}},
		{"SELECT count(*) || email FROM customers", 1, []string{customers}},
		{"SELECT count(*) FILTER (WHERE salary > 1) FROM customers", 1, []string{customers}},
		{"SELECT count(*) OVER (), country FROM customers GROUP BY country", 2, []string{customers}},
		// Columns that are not counts
		{"SELECT email AS count FROM customers", 1, []string{customers}},
		{"SELECT country FROM customers", 1, []string{customers}},
		{"SELECT country FROM customers GROUP BY country", 1, []string{customers}},
		{"SELECT country, count(*) FROM customers", 2, []string{customers}},
		{"SELECT plan, count(*) FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT email, count(*) FROM customers GROUP BY email", 2, []string{customers}},
		{"SELECT ref, count(*) FROM customers GROUP BY ref", 2, []string{customers}},
		{"SELECT segment, count(*) FROM customers GROUP BY segment", 2, []string{customers}},
		{"SELECT home, count(*) FROM customers GROUP BY home", 2, []string{customers}},
		{"SELECT *, count(*) FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT c.*, count(*) FROM customers c GROUP BY country", 2, []string{customers}},
		{"SELECT customers, count(*) FROM customers GROUP BY customers", 2, []string{customers}},
		// One person to a group
		{"SELECT name, count(*) FROM customers GROUP BY name", 2, []string{customers}},
		{"SELECT id, sum(balance) FROM customers GROUP BY id", 2, []string{customers}},
		// Groups that are not a plain column
		{"SELECT email, count(*) FROM customers GROUP BY 1", 2, []string{customers}},
		{"SELECT country, count(*) FROM customers GROUP BY 1", 2, []string{customers}},
		{"SELECT country AS x, count(*) FROM customers GROUP BY x", 2, []string{customers}},
		{"SELECT email AS country, count(*) FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT upper(country), count(*) FROM customers GROUP BY upper(country)", 2, []string{customers}},
		{"SELECT country, count(*) FROM customers GROUP BY ROLLUP (country)", 2, []string{customers}},
		{"SELECT country, count(*) FROM customers GROUP BY country WITH ROLLUP", 2, []string{customers}},
		{`SELECT "email", count(*) FROM customers GROUP BY "email"`, 2, []string{customers}},
		{`SELECT "country""", count(*) FROM customers GROUP BY country`, 2, []string{customers}},
		{"SELECT country, count(*) FROM customers GROUP BY country ORDER BY max(salary)", 2, []string{customers}},
		{"SELECT country, count(*) FROM customers GROUP BY country ORDER BY email", 2, []string{customers}},
		// More than one plain SELECT
		{"SELECT DISTINCT country, count(*) FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT DISTINCT ON (country) count(*) FROM customers GROUP BY country", 1, []string{customers}},
		{"SELECT count(*) FROM customers UNION SELECT email FROM customers", 1, []string{customers}},
		{"SELECT count(*) FROM (SELECT email FROM customers) c", 1, []string{customers}},
		{"SELECT count(*), (SELECT max(email) FROM customers) FROM customers", 2, []string{customers}},
		{"SELECT count((SELECT email FROM customers)) FROM customers", 1, []string{customers}},
		{"WITH c AS (SELECT email FROM customers) SELECT count(*) FROM c", 1, []string{customers}},
		{"SELECT count(*) FROM customers; SELECT email FROM customers", 1, []string{customers}},
		{"SELECT count(*) FROM customers; TABLE customers", 1, []string{customers}},
		{"SELECT count(*) FROM customers WINDOW w AS (PARTITION BY email)", 1, []string{customers}},
		{"SELECT count(*) FROM customers FETCH FIRST ROW ONLY, email", 1, []string{customers}},
		{"SELECT count(*) FROM customers WHERE salary > 1 email", 1, []string{customers}},
		{"SELECT count(*) FROM customers WHERE (salary > 1", 1, []string{customers}},
		// Text that is not what it seems
		{"SELECT country, count(*) -- , email\n FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT email /* , count(*) */ , count(*) FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT count(*) /*! , email */ FROM customers", 1, []string{customers}},
		{"SELECT count(*) # , email\n FROM customers", 1, []string{customers}},
		{`SELECT count(*) FROM customers WHERE name = '\' OR email = ' '`, 1, []string{customers}},
		{"SELECT count(*) FROM customers WHERE name = q'(it's)' OR email = ' '", 1, []string{customers}},
		{"SELECT count(*) FROM customers WHERE name = $$a$$", 1, []string{customers}},
		{"SELECT count(*) FROM customers WHERE name = 'open", 1, []string{customers}},
		{"SELECT country, count(*)\u00a0FROM customers GROUP BY country", 2, []string{customers}},
		{"SELECT cоuntry, count(*) FROM customers GROUP BY country", 2, []string{customers}}, // a Cyrillic o
		{"", 1, []string{customers}},
		// Tables the statement does not account for
		{"SELECT count(*) FROM active_customers", 1, []string{customers}},
		{"SELECT country, count(*) FROM crm.customers GROUP BY country", 2, []string{customers}},
		{"SELECT state, count(*) FROM orders GROUP BY state", 2, []string{orders, customers}},
		{"SELECT country, count(*) FROM customers, orders GROUP BY country", 2, []string{customers, orders}},
		{"SELECT country, count(*) FROM customers NATURAL JOIN orders GROUP BY country", 2, []string{customers, orders}},
		{"SELECT count(*), id FROM customers c JOIN orders o ON c.id = o.customer_id GROUP BY id", 2, []string{customers, orders}},
		{"SELECT x.country, count(*) FROM customers c GROUP BY x.country", 2, []string{customers}},
		{"SELECT country, count(*) FROM customers_of('uk') GROUP BY country", 2, []string{customers}},
		// Marked as a whole
		{"SELECT id, count(*) FROM leads GROUP BY id", 2, []string{leads}},
		{"SELECT count(*) FROM leads GROUP BY id", 1, []string{leads}},
		{"SELECT avg(price) FROM plans", 1, []string{plans}},
		{"SELECT state, count(*) FROM orders JOIN leads ON leads.id = orders.id GROUP BY state", 2, []string{orders, leads}},
	} {
		assert.Equal(t, Sensitive, c.Classify(t.Context(), rows(tc.q, result(tc.n), tc.mrns...)).Class, tc.q)
		assert.False(t, onlyCounts(tc.q, result(tc.n), tables(tc.mrns...)), tc.q)
	}
	// Not certain either, though sensitiveRead finds nothing sensitive in them
	for q, n := range map[string]int{
		"SELECT sum(unheard_of) FROM customers":     1,
		"SELECT 'x', count(*) FROM customers":       2,
		"SELECT count(*) INTO x FROM customers":     1,
		"SELECT count() FROM customers":             1,
		"SELECT count(*) FROM customers LIMIT 1, 2": 1,
		// The result is not this statement's
		"SELECT count(*) FROM customers ": 2,
		"SELECT count(*) FROM customers":  0,
	} {
		assert.False(t, onlyCounts(q, result(n), tables(customers)), q)
	}
}

func tables(mrns ...string) []Asset {
	var out []Asset
	for _, m := range mrns {
		out = append(out, countCatalog().assets[m])
	}
	return out
}

func TestCountsNeedEveryTableTraced(t *testing.T) {
	c := NewClassifier(countCatalog())
	for want, mrns := range map[Class][]string{
		Sensitive:    {customers, broken},
		UntracedText: {orders, missing},
	} {
		assert.Equal(t, want, c.Classify(t.Context(), rows("SELECT count(*) FROM orders", result(1), mrns...)).Class)
	}
	assert.Equal(t, UntracedText, c.Classify(t.Context(), rows("SELECT count(*) FROM orders", result(1), orders, "mrn://source/warehouse")).Class)
	assert.Equal(t, UntracedText, c.Classify(t.Context(), rows("SELECT count(*) FROM orders", result(1))).Class)
	assert.Equal(t, Clean, c.Classify(t.Context(), rows("SELECT count(*) FROM orders", result(1), orders, orders)).Class)
}

func TestALeastOrGreatestValueIsAValue(t *testing.T) {
	c := NewClassifier(testCatalog())
	for _, name := range []string{"email_max", "min_salary", "salary_min"} {
		assert.True(t, sensitiveColumnName(name), name)
		assert.Equal(t, Sensitive, c.Classify(t.Context(), rows("SELECT x FROM events", []string{name}, events)).Class, name)
	}
}

func FuzzOnlyCounts(f *testing.F) {
	f.Add("SELECT country, count(*) FROM customers GROUP BY country", 2)
	f.Add("SELECT count(DISTINCT email) FROM customers c JOIN orders o ON o.id = c.id WHERE a = 'b' ORDER BY 1 LIMIT 3;", 1)
	assets := []Asset{countCatalog().assets[customers]}
	f.Fuzz(func(t *testing.T, statement string, n int) {
		if n < 0 || n > 5 || !onlyCounts(statement, result(n), assets) {
			return
		}
		lower := strings.ToLower(statement)
		if strings.Count(lower, "select") < 1 || !(strings.Contains(lower, "count") || strings.Contains(lower, "sum") || strings.Contains(lower, "avg")) || !strings.Contains(lower, "customers") {
			t.Errorf("certain of %q", statement)
		}
	})
}
