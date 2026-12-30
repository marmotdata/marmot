package sensitivity

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCatalog holds assets by MRN; unreadable ones fail.
type fakeCatalog struct {
	assets     map[string]Asset
	unreadable map[string]bool
}

func (f fakeCatalog) Asset(_ context.Context, mrn string) (*Asset, error) {
	if f.unreadable[mrn] {
		return nil, errors.New("connection lost")
	}
	a, ok := f.assets[mrn]
	if !ok {
		return nil, nil //nolint:nilnil // the documented answer for an MRN that is not catalogued
	}
	return &a, nil
}

const (
	orders    = "mrn://table/postgres/shop.public.orders"
	leads     = "mrn://table/postgres/shop.public.leads"
	customers = "mrn://table/postgres/shop.public.customers"
	events    = "mrn://table/postgres/shop.public.events"
	stock     = "mrn://table/postgres/shop.public.stock"
	broken    = "mrn://table/postgres/shop.public.broken"
	missing   = "mrn://table/postgres/shop.public.missing"
	policy    = "mrn://knowledge/policy/refunds"
	secret    = "mrn://knowledge/policy/layoffs"
)

func testCatalog() fakeCatalog {
	return fakeCatalog{
		assets: map[string]Asset{
			orders:    {MRN: orders, Name: "orders", Columns: []Column{{Name: "id"}, {Name: "total"}, {Name: "at"}, {Name: "customer_email"}}},
			leads:     {MRN: leads, Name: "leads", Tags: []string{"PII"}, Columns: []Column{{Name: "id"}}},
			customers: {MRN: customers, Name: "customers", Columns: []Column{{Name: "id"}, {Name: "country"}}},
			events:    {MRN: events, Name: "events"},
			stock:     {MRN: stock, Name: "stock", Columns: []Column{{Name: "sku"}, {Name: "quantity"}, {Name: "note"}}, Marked: []Column{{Name: "note", Labels: []string{"pii"}}}},
			policy:    {MRN: policy, Name: "Refund policy", Tags: []string{"finance"}, Description: "Who may see a customer's email"},
			secret:    {MRN: secret, Name: "Reorganisation", Terms: []string{"Confidential"}},
		},
		unreadable: map[string]bool{broken: true},
	}
}

func rows(statement string, columns []string, mrns ...string) Origin {
	return Origin{Kind: Rows, Source: "warehouse", Statement: statement, Columns: columns, MRNs: mrns}
}

func TestWhatCannotBeShownCleanIsNot(t *testing.T) {
	c := NewClassifier(testCatalog())
	clean := rows("SELECT sku, quantity FROM stock", []string{"sku", "quantity"}, stock)
	for name, tc := range map[string]struct {
		o    Origin
		want Class
	}{
		"nothing said":                           {Origin{}, UntracedText},
		"a kind nobody knows":                    {Origin{Kind: 99, MRNs: []string{stock}}, UntracedText},
		"a query with no tables":                 {rows("SELECT 1", []string{"n"}), UntracedText},
		"a query on a whole source":              {rows("SELECT 1", []string{"n"}, "mrn://source/warehouse"), UntracedText},
		"a source in capitals":                   {rows("SELECT 1", []string{"n"}, "MRN://Source/warehouse"), UntracedText},
		"an empty MRN":                           {rows("SELECT 1", []string{"n"}, ""), UntracedText},
		"a table that is not catalogued":         {rows("SELECT id FROM missing", []string{"id"}, missing), UntracedText},
		"a clean table and one not catalogued":   {rows("SELECT sku FROM stock JOIN missing USING (id)", []string{"sku"}, stock, missing), UntracedText},
		"a catalogue that cannot be read":        {rows("SELECT id FROM broken", []string{"id"}, broken), Sensitive},
		"an entry that cannot be read":           {Origin{Kind: Knowledge, MRNs: []string{broken}}, Sensitive},
		"knowledge with no entry":                {Origin{Kind: Knowledge}, UntracedText},
		"knowledge that is not catalogued":       {Origin{Kind: Knowledge, MRNs: []string{missing}}, UntracedText},
		"a record with no field names":           {Origin{Kind: Record}, UntracedText},
		"text derived from nothing said":         {Origin{Kind: Derived}, Unknown},
		"text derived from a class nobody knows": {Origin{Kind: Derived, From: Held{Class: "fine"}}, Unknown},
		"a query without its statement":          {Origin{Kind: Rows, MRNs: []string{stock}, Columns: []string{"sku"}}, Sensitive},
		"unknown columns and no result columns":  {rows("SELECT x FROM events", nil, events), UntracedText},
		"unknown columns read as one value":      {rows("SELECT e FROM events e", []string{"e"}, events), UntracedText},

		// A sensitive table counts for more than one that cannot be traced, in either order
		"untraced, then tagged": {rows("SELECT 1", nil, "mrn://source/warehouse", missing, leads), Sensitive},
		"tagged, then untraced": {rows("SELECT 1", nil, leads, missing), Sensitive},
		// A result's own names count without any table
		"an untraced result named for a sensitive value": {rows("SELECT x", []string{"id", "home_address"}), Sensitive},

		"what is shown clean": {clean, Clean},
	} {
		got := c.Classify(t.Context(), tc.o)
		assert.Equal(t, tc.want, got.Class, "%s: %s", name, got.Why)
		assert.Equal(t, tc.want == Clean, got.Why == "", "%s: a reason comes with everything but clean, got %q", name, got.Why)
	}
}

func TestClassifyByKind(t *testing.T) {
	c := NewClassifier(testCatalog())
	for name, tc := range map[string]struct {
		o    Origin
		want Held
	}{
		"Marmot's words":           {Origin{Kind: Marmot}, Held{Class: Clean}},
		"a person's words":         {Origin{Kind: Person}, Held{Class: Clean}},
		"a tagged table described": {Origin{Kind: Catalog, MRNs: []string{leads}}, Held{Class: Clean}},
		"rows of a tagged table":   {rows("SELECT id FROM leads", []string{"id"}, leads), Held{Sensitive, "Read leads, tagged PII"}},
		"a sensitive column":       {rows("SELECT customer_email FROM orders", []string{"customer_email"}, orders), Held{Sensitive, "Read orders.customer_email"}},
		"a column marked by hand":  {rows("SELECT note FROM stock", []string{"note"}, stock), Held{Sensitive, "Read stock.note, tagged sensitive"}},
		"an entry":                 {Origin{Kind: Knowledge, MRNs: []string{policy}}, Held{Class: Clean}},
		"a confidential entry":     {Origin{Kind: Knowledge, MRNs: []string{policy, secret}}, Held{Sensitive, "Read Reorganisation, marked Confidential"}},
		"a record":                 {Origin{Kind: Record, Fields: []string{"id", "status", "started_at"}}, Held{Class: Clean}},
		"a record with an email":   {Origin{Kind: Record, Fields: []string{"id", "owner_email"}}, Held{Sensitive, "Used details with a field named for email"}},
		"derived from clean":       {Origin{Kind: Derived, From: Held{Class: Clean}}, Held{Class: Clean}},
		"derived from sensitive":   {Origin{Kind: Derived, From: Held{Sensitive, "Read orders.customer_email"}}, Held{Sensitive, "Read orders.customer_email"}},
		"derived from untraced":    {Origin{Kind: Derived, From: Held{UntracedText, "Used a log"}}, Held{UntracedText, "Used a log"}},
	} {
		assert.Equal(t, tc.want, c.Classify(t.Context(), tc.o), name)
	}
}

func TestAReasonNeverRepeatsTheData(t *testing.T) {
	c := NewClassifier(testCatalog())
	const value = "jane@example.com"
	for name, o := range map[string]Origin{
		"a value in the statement":       rows("SELECT id FROM leads WHERE email = '"+value+"'", []string{"id"}, leads),
		"a result column named by value": rows("SELECT x FROM events", []string{"email = '" + value + "'"}, events),
		"the same without a table":       rows("SELECT x", []string{"email = '" + value + "'"}),
		"a people table with no columns": {Kind: Rows, MRNs: []string{"people"}, Statement: "SELECT x FROM people", Columns: []string{value}},
		"a record keyed by value":        {Kind: Record, Fields: []string{"email " + value}},
		"a statement on unknown columns": rows("SELECT x FROM events WHERE email = '"+value+"'", []string{"x"}, events),
	} {
		catalog := testCatalog()
		catalog.assets["people"] = Asset{Name: "people"}
		c = NewClassifier(catalog)
		got := c.Classify(t.Context(), o)
		assert.Equal(t, Sensitive, got.Class, name)
		assert.NotContains(t, got.Why, "jane", name)
	}
	long := c.Classify(t.Context(), Origin{Kind: Derived, From: Held{Sensitive, "a\nb " + strings.Repeat("x", 1000)}})
	assert.NotContains(t, long.Why, "\n")
	assert.Less(t, len(long.Why), 400)
}

// Each query returns a customer's email without a result column that says so, and must not be shown clean.
func TestAQueryCannotHideAColumn(t *testing.T) {
	c := NewClassifier(testCatalog())
	for _, q := range []string{
		"SELECT o FROM orders o",
		"SELECT o AS x FROM orders AS o",
		"SELECT orders FROM orders",
		"SELECT orders x FROM orders",
		"SELECT id, orders x FROM public.orders",
		`SELECT "o" FROM "public"."orders" "o"`,
		"SELECT o FROM `shop.public.orders` o",
		"SELECT o FROM [public].[orders] o",
		"SELECT row_to_json(o) AS x FROM orders o",
		"SELECT to_jsonb(orders) AS x FROM orders",
		"SELECT orders::text AS x FROM orders",
		"SELECT json_agg(o) AS x FROM stock s JOIN orders o ON o.id = s.sku",
		"SELECT x.v AS x FROM orders o, LATERAL (SELECT to_jsonb(o) AS v) x",
		"SELECT x.value AS x FROM orders o, jsonb_each(to_jsonb(o)) x",
		"SELECT s AS x FROM (SELECT o FROM orders o) s",
		"SELECT c AS x FROM orders AS o(a, b, c)",
		"SELECT c AS x FROM orders o (a, b, c)",
		"WITH t(a, b, c) AS (SELECT * FROM orders) SELECT c AS x FROM t",
		"WITH t(a, b, c) AS (TABLE orders) SELECT c AS x FROM t",
		"SELECT 1 AS x UNION SELECT o::text FROM orders o",
		"SELECT DISTINCT ON (id) * FROM orders",
		"SELECT TOP 5 * FROM orders",
		"SELECT/**/*/**/FROM orders",
		"SELECT object_construct(*) AS x FROM orders",
		"SELECT $3 AS x FROM orders",
		"SELECT customer_email AS x FROM orders",
		"SELECT CUSTOMER_EMAIL AS x FROM orders",
		`SELECT "customer_email" AS x FROM orders`,
		`SELECT U&"customer\005Femail" AS x FROM orders`,
		"SELECT $$a$$ AS y, o AS x FROM orders o",
		`SELECT '\' , o AS x FROM orders o -- '`,
		"SELECT ' , o AS x FROM orders o",
		"TABLE orders",
		"SELECT 1 FROM orders; TABLE orders",
		"FROM orders",
		"MATCH (n:orders) RETURN n AS x",
		// Through a view the statement does not name the table
		"SELECT contact AS x FROM order_contacts",
		"",
	} {
		got := c.Classify(t.Context(), rows(q, []string{"x"}, orders))
		assert.Equal(t, Sensitive, got.Class, q)
	}
}

func TestOrdinaryQueriesOnATableWithASensitiveColumnAreClean(t *testing.T) {
	c := NewClassifier(testCatalog())
	for _, q := range []string{
		"SELECT count(*) FROM orders",
		"SELECT COUNT(*) AS n FROM public.orders o WHERE o.total > 10",
		"SELECT id, total FROM orders",
		"SELECT o.id, o.total * 2 AS n FROM orders o ORDER BY o.total DESC LIMIT 5",
		"SELECT count(*) AS orders FROM orders",
		"SELECT sum(total) AS n FROM orders -- the customer's total",
		"SELECT date_trunc('day', at) AS n, sum(o.total) FROM shop.public.orders AS o GROUP BY 1 HAVING count(*) > 1",
		"SELECT o.id FROM stock s LEFT JOIN orders o ON o.id = s.sku WHERE s.quantity IS DISTINCT FROM 3",
		"WITH recent AS (SELECT id, total FROM orders WHERE total > 5) SELECT count(*) AS n FROM recent",
		"SELECT n FROM (SELECT count(*) AS n FROM orders) t",
		`SELECT "id" FROM "public"."orders" WHERE "total" = 1`,
		"SELECT extract(day FROM o.at) AS n FROM orders o",
		"SELECT id FROM orders WHERE state = 'orders'",
	} {
		read := []string{orders}
		if strings.Contains(q, "stock") {
			read = append(read, stock)
		}
		got := c.Classify(t.Context(), rows(q, []string{"n"}, read...))
		assert.Equal(t, Clean, got.Class, "%s: %s", q, got.Why)
	}
}

// What the classifier refuses although nobody would mind. These cases record the cost of erring towards sensitive; they are not goals.
func TestHarmlessReadsThatStillCountAsSensitive(t *testing.T) {
	c := NewClassifier(testCatalog())
	for name, o := range map[string]Origin{
		"counting orders through a view": rows("SELECT count(*) FROM recent_orders", []string{"count"}, orders),
		"a run's token counts":           {Kind: Record, Fields: []string{"status", "input_tokens"}},
	} {
		assert.Equal(t, Sensitive, c.Classify(t.Context(), o).Class, name)
	}
	assert.Equal(t, UntracedText, c.Classify(t.Context(), rows("SELECT now()", []string{"now"}, "mrn://source/warehouse")).Class)
	assert.Equal(t, Clean, c.Classify(t.Context(), rows("SELECT count(*) AS n FROM customers", []string{"n"}, customers)).Class, "a plain count of people is not refused when the columns are known")
}

func TestNestedAndStaleColumns(t *testing.T) {
	cols := schemaColumns(map[string]string{
		"avro": `{"type":"record","name":"o","fields":[{"name":"buyer","type":{"type":"record","fields":[{"name":"mail_to","tags":["pii"]}]}},{"name":"lines","type":{"type":"array","items":{"type":"record","fields":[{"name":"iban"}]}}}]}`,
		"json": `{"properties":{"person":{"properties":{"dob":{"type":"string"}}},"flag":{"pii":true},"many":{"items":{"properties":{"phone":{}}}},"odd":true}}`,
	})
	names := map[string]Column{}
	for _, c := range cols {
		names[c.Name] = c
	}
	for _, n := range []string{"buyer.mail_to", "lines.iban", "person.dob", "many.phone", "flag", "odd"} {
		assert.Contains(t, names, n)
	}
	assert.Equal(t, []string{"pii"}, names["flag"].Labels)
	catalog := testCatalog()
	catalog.assets[orders] = Asset{Name: "orders", Columns: cols, Marked: []Column{{Name: "gone", Labels: []string{"Personal data"}}}}
	c := NewClassifier(catalog)
	for _, q := range []string{"SELECT buyer AS x FROM orders", "SELECT o.buyer.mail_to AS x FROM orders o", "SELECT lines AS x FROM orders", "SELECT gone AS x FROM orders"} {
		assert.Equal(t, Sensitive, c.Classify(t.Context(), rows(q, []string{"x"}, orders)).Class, q)
	}
	assert.Equal(t, Clean, c.Classify(t.Context(), rows("SELECT odd AS x FROM orders", []string{"x"}, orders)).Class)
}

// Adding a table or a result column to a query never makes it cleaner, once it says it read the table its statement names.
func TestMoreReadIsNeverCleaner(t *testing.T) {
	c := NewClassifier(testCatalog())
	all := []string{orders, leads, customers, events, stock, broken, missing, "mrn://source/warehouse"}
	columns := []string{"id", "sku", "total", "customer_email", "country", "count"}
	statements := []struct{ query, reads string }{{"SELECT count(*) FROM stock", stock}, {"SELECT id FROM orders", orders}, {"SELECT sku FROM stock", stock}, {"SELECT * FROM events", events}, {"SELECT country FROM customers", customers}, {"", orders}}
	for seed := range uint64(2000) {
		r := rand.New(rand.NewPCG(seed, 2)) //nolint:gosec // a repeatable sequence, not a secret
		statement := statements[r.IntN(len(statements))]
		o := rows(statement.query, []string{columns[r.IntN(len(columns))]}, statement.reads, all[r.IntN(len(all))])
		held := c.Classify(t.Context(), o)
		for range 4 {
			if r.IntN(2) == 0 {
				o.MRNs = append(o.MRNs, all[r.IntN(len(all))])
			} else {
				o.Columns = append(o.Columns, columns[r.IntN(len(columns))])
			}
			next := c.Classify(t.Context(), o)
			require.GreaterOrEqual(t, next.Class.rank(), held.Class.rank(), "seed %d: %+v", seed, o)
			held = next
		}
	}
}

// A tool's output says which tool, and no reason given for it makes it anything but untraced.
func TestUntracedTextSaysWhatItIs(t *testing.T) {
	c := NewClassifier(testCatalog())
	for _, class := range []Class{"", Clean, Sensitive} {
		got := c.Classify(t.Context(), Origin{From: Held{Class: class, Why: "Used what Get logs on prod returned"}})
		if got != (Held{Class: UntracedText, Why: "Used what Get logs on prod returned"}) {
			t.Errorf("%q: %+v", class, got)
		}
	}
}

// Counts by a value show the value, so they are clean only when the tables they come from are certain.
func TestCountsByAValueNeedEveryTable(t *testing.T) {
	const view = "mrn://asset/view/postgresql/shop.public.stock_view"
	catalog := testCatalog()
	catalog.assets[view] = Asset{MRN: view, Name: "stock_view", Columns: []Column{{Name: "sku"}, {Name: "quantity"}}}
	c := NewClassifier(catalog)
	for q, want := range map[string]Class{
		"SELECT sku, count(*) AS n FROM stock GROUP BY sku":                                  Clean,
		"SELECT count(*) AS n FROM stock_view":                                               Clean,
		"SELECT sku, count(*) AS n FROM stock_view GROUP BY sku":                             Sensitive,
		"SELECT sku, count(*) AS n FROM other_view GROUP BY sku":                             Sensitive,
		"SELECT sku, count(*) AS n FROM elsewhere.stock GROUP BY sku":                        Sensitive,
		"SELECT s.sku, count(*) AS n FROM stock s JOIN shut x ON x.id = s.id GROUP BY s.sku": Sensitive,
	} {
		columns := []string{"sku", "n"}
		if !strings.Contains(q, "GROUP") {
			columns = columns[1:]
		}
		read := []string{stock}
		if strings.Contains(q, "stock_view") {
			read = []string{view}
		}
		got := c.Classify(t.Context(), rows(q, columns, read...))
		assert.Equal(t, want, got.Class, "%s: %s", q, got.Why)
	}
}

// Nobody tagged or described this table, so only its words tell.
func TestPayInATableNobodyMarkedIsSensitive(t *testing.T) {
	const staff, roles = "mrn://asset/table/postgresql/shop.public.staff", "mrn://asset/table/postgresql/shop.public.roles"
	catalog := testCatalog()
	columns := []Column{{Name: "id"}, {Name: "name"}, {Name: "pay"}, {Name: "pay_method"}}
	catalog.assets[staff] = Asset{MRN: staff, Name: "staff", Columns: columns}
	catalog.assets[roles] = Asset{MRN: roles, Name: "roles", Columns: columns}
	c := NewClassifier(catalog)
	for q, want := range map[string]Class{
		"SELECT name AS a, pay AS b FROM staff":            Sensitive,
		"SELECT name AS a, name AS b FROM staff":           Sensitive,
		"SELECT avg(pay), count(*) FROM staff":             Sensitive,
		"SELECT name AS a, pay AS b FROM roles":            Sensitive,
		"SELECT name AS a, pay_method AS b FROM roles":     Clean,
		"SELECT count(*) AS a, count(pay) AS b FROM staff": Clean,
	} {
		mrn := staff
		if strings.Contains(q, "roles") {
			mrn = roles
		}
		got := c.Classify(t.Context(), rows(q, []string{"a", "b"}, mrn))
		assert.Equal(t, want, got.Class, "%s: %s", q, got.Why)
	}
}

// A column can be in the database and not in the catalogue, which was read before it came or after it went.
func TestAnAliasDoesNotHideAColumnTheCatalogueDoesNotList(t *testing.T) {
	c := NewClassifier(testCatalog())
	for _, tc := range []struct {
		q    string
		mrn  string
		want Class
	}{
		{"SELECT home_address AS x FROM stock", stock, Sensitive},
		{"SELECT s.salary AS x FROM stock s", stock, Sensitive},
		{`SELECT "salary" AS x FROM stock`, stock, Sensitive},
		{"SELECT upper(iban) AS x FROM stock", stock, Sensitive},
		{"SELECT s.salary * 12 AS x FROM (SELECT round(salary) AS salary FROM stock) s", stock, Sensitive},
		{"WITH w AS (SELECT sku, lower(email) AS email FROM stock) SELECT sku, email AS x FROM w", stock, Sensitive},
		// Of a people table any column will do
		{"SELECT shoe_size AS x FROM customers", customers, Sensitive},
		{"SELECT sku AS x FROM stock WHERE sku = 'email'", stock, Clean},
		{"SELECT sku AS x FROM stock -- not the address", stock, Clean},
		{"SELECT shelf AS x FROM stock", stock, Clean},
		{"SELECT count(*) AS x FROM customers", customers, Clean},
	} {
		got := c.Classify(t.Context(), rows(tc.q, []string{"x"}, tc.mrn))
		assert.Equal(t, tc.want, got.Class, "%s: %s", tc.q, got.Why)
	}
	for _, name := range []string{"homeAddress", "BaseSalary", `"dateOfBirth"`} {
		got := c.Classify(t.Context(), rows("SELECT "+name+" AS x FROM stock", []string{"x"}, stock))
		assert.Equal(t, Sensitive, got.Class, "%s: %s", name, got.Why)
	}
	for _, q := range []string{
		"WITH card_stock AS (SELECT sku FROM stock WHERE note IS NULL) SELECT sku AS x FROM card_stock",
		"WITH card_stock (sku) AS (SELECT sku FROM stock) SELECT sku AS x FROM card_stock",
		"WITH card_stock AS MATERIALIZED (SELECT sku FROM stock) SELECT sku AS x FROM card_stock",
		"SELECT s.by_card AS x FROM (SELECT count(*) AS by_card FROM stock) s",
	} {
		catalog := testCatalog()
		catalog.assets[stock] = Asset{MRN: stock, Name: "stock", Columns: []Column{{Name: "sku"}, {Name: "note"}}}
		got := NewClassifier(catalog).Classify(t.Context(), rows(q, []string{"x"}, stock))
		assert.Equal(t, Clean, got.Class, "a name the statement gives is no column: %s: %s", q, got.Why)
	}
	const campaigns = "mrn://asset/table/mysql/shop.campaigns"
	mysql := testCatalog()
	mysql.assets[campaigns] = Asset{MRN: campaigns, Name: "campaigns", Columns: []Column{{Name: "title"}, {Name: "channel"}}}
	quoted := NewClassifier(mysql).Classify(t.Context(), rows(`SELECT title AS x FROM shop.campaigns WHERE channel = "email"`, []string{"x"}, campaigns))
	assert.Equal(t, Clean, quoted.Class, "MySQL has text between double quotes: %s", quoted.Why)
	const cards = "mrn://asset/table/postgresql/health.public.card_games"
	catalog := testCatalog()
	catalog.assets[cards] = Asset{MRN: cards, Name: "card_games", Columns: []Column{{Name: "title"}}}
	got := NewClassifier(catalog).Classify(t.Context(), rows("SELECT title AS x FROM health.public.card_games", []string{"x"}, cards))
	assert.Equal(t, Clean, got.Class, "a table's own name is no column: %s", got.Why)
}

// What stands beside a query's result is judged by itself, so what is not known of the one never makes the other less.
func TestWhatIsBesideIsJudgedByItself(t *testing.T) {
	c := NewClassifier(testCatalog())
	class := func(o Origin) Class { return c.Classify(t.Context(), o).Class }
	const wholeSource = "mrn://source/warehouse"
	count := rows("SELECT count(*) FROM stock WHERE sku = 'x'", []string{"count"}, stock)
	look := rows("SELECT sku FROM stock GROUP BY sku", []string{"sku"}, stock)
	hidden := rows("SELECT sku FROM stock UNION ALL SELECT id FROM leads", []string{"sku"}, stock)
	unplanned := rows("SELECT sku FROM stock GROUP BY sku", []string{"sku"}, stock, wholeSource)
	marked := rows("SELECT note FROM stock GROUP BY note", []string{"note"}, stock)
	for name, o := range map[string]struct {
		one, beside Origin
		want        Class
	}{
		"both clean":                         {count, look, Clean},
		"a query that hides a table":         {hidden, look, Sensitive},
		"the same beside an incomplete plan": {hidden, unplanned, Sensitive},
		"an incomplete plan":                 {count, unplanned, UntracedText},
		"a marked column":                    {count, marked, Sensitive},
		"the source's own words":             {count, Origin{}, UntracedText},
	} {
		for _, pair := range [][2]Origin{{o.one, o.beside}, {o.beside, o.one}} {
			both := pair[0]
			both.Beside = []Origin{pair[1]}
			assert.Equal(t, o.want, class(both), name)
		}
	}
}

func TestColumnHeld(t *testing.T) {
	orders := Asset{Name: "orders", Columns: []Column{{Name: "id"}, {Name: "buyer"}, {Name: "buyer.town"}, {Name: "lines.sku"}, {Name: "note", Description: "Confidential."}, {Name: "ref", Labels: []string{"pii"}}}, Marked: []Column{{Name: "buyer.town", Labels: []string{"pii"}}, {Name: "agent", Labels: []string{"Personal data"}}}}
	for name, want := range map[string]bool{"id": false, "ID": false, "lines[].sku": false, "email": true, "note": true, "ref": true, "agent": true, "buyer": true, "buyer.town": true, "Buyer.Town.name": true, "buy": true} {
		if got := orders.ColumnHeld(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
	orders.Columns = append(orders.Columns, Column{Name: "address_id"}, Column{Name: "email", Description: "Never shown."})
	for name, want := range map[string]bool{"id": false, "address_id": false, "email": false, "note": true, "ref": true, "agent": true, "buyer": true, "gone": true} {
		if got := orders.ColumnMarked(name); got != want {
			t.Errorf("%s marked: %v", name, got)
		}
	}
	for _, whole := range []Asset{{Tags: []string{"PII"}}, {Terms: []string{"Confidential"}}, {Description: "Confidential."}, {Description: "Clients by address. Do not share."}} {
		whole.Columns = []Column{{Name: "id"}}
		if !whole.ColumnHeld("id") || !whole.ColumnMarked("id") {
			t.Errorf("%+v", whole)
		}
	}
	for _, mark := range []string{"Please don't share.", "Please don’t share.", "Don't share this table.", "Not to be shared.", "Never share with third parties.", "Do not distribute.", "Personenbezogene Daten", "Données personnelles des clients.", "Datos personales", "Dati personali", "Persoonsgegevens", "Dados pessoais"} {
		if a := (Asset{Description: "Emails of clients. " + mark, Columns: []Column{{Name: "id"}}}); !a.ColumnMarked("id") {
			t.Error(mark)
		}
	}
	// What a table is about is no mark, nor is who uses it
	for _, about := range []string{"Holds salaries.", "One row for each address.", "Addresses of clients. No PII.", "Emails of clients, of whom two never share a number.", "Phones that don't share a line.", "Emails of clients. For internal use only."} {
		if a := (Asset{Description: about, Columns: []Column{{Name: "id"}, {Name: "ref", Labels: []string{"pii"}}}}); !a.ColumnHeld("id") || a.ColumnMarked("id") || !a.ColumnMarked("ref") {
			t.Error(about)
		}
	}
}
