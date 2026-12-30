package firstquestions

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// catalog is one source's tables, each a line "name: column type, column type" with "column>table.column" for a key.
type catalog struct {
	plugin string
	rows   map[string]int64
	lines  []string
	// marked are the tags of a table.
	marked map[string][]string
	// replaced is which table took the place of one.
	replaced map[string]string
}

const mrnOf = "mrn://asset/table/postgresql/shop.public."

func (c catalog) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	return []*dataquery.Source{{Name: "shop", PluginID: c.plugin}}, 1, nil
}

func (c catalog) ListSourceTables(context.Context, auth.Principal, string, string, int) ([]dataquery.SourceTable, error) {
	var out []dataquery.SourceTable
	for _, line := range c.lines {
		name, _, _ := strings.Cut(line, ": ")
		t := dataquery.SourceTable{AssetID: name, MRN: mrnOf + name, Name: name, Schema: "public", SampleStatement: "SELECT *\nFROM \"" + name + "\"\nLIMIT 10"}
		if c.plugin == "neo4j" {
			t.SampleStatement = "MATCH (n:`" + name + "`)\nRETURN n\nLIMIT 10"
		}
		if n, ok := c.rows[name]; ok {
			t.RowCount = &n
		}
		if by := c.replaced[name]; by != "" {
			t.Replaced = &asset.Replaced{Newer: []string{by}}
		}
		out = append(out, t)
	}
	return out, nil
}

func (c catalog) GetByMRNs(_ context.Context, mrns []string) (map[string]*asset.Asset, error) {
	out := map[string]*asset.Asset{}
	for _, line := range c.lines {
		name, columns, _ := strings.Cut(line, ": ")
		var schema, keys []map[string]any
		for col := range strings.SplitSeq(columns, ", ") {
			words := strings.SplitN(col, " ", 2)
			col, to, key := strings.Cut(words[0], ">")
			schema = append(schema, map[string]any{"column_name": col, "data_type": words[1]})
			if key {
				table, column, _ := strings.Cut(to, ".")
				keys = append(keys, map[string]any{"columns": []string{col}, "referenced_table": table, "referenced_columns": []string{column}})
			}
		}
		raw, _ := json.Marshal(schema)
		out[mrnOf+name] = &asset.Asset{Name: &name, Tags: c.marked[name], Metadata: map[string]any{"foreign_keys": keys}, Schema: map[string]string{"columns": string(raw)}}
	}
	return out, nil
}

func (c catalog) Asset(ctx context.Context, mrn string) (*sensitivity.Asset, error) {
	all, _ := c.GetByMRNs(ctx, nil)
	a := all[mrn]
	return &sensitivity.Asset{MRN: mrn, Name: *a.Name, Database: "shop", Schema: "public", Tags: a.Tags, Columns: sensitivity.SchemaColumns(a.Schema)}, nil
}

func asked(questions []Question) []string {
	var out []string
	for _, q := range questions {
		out = append(out, q.Ask)
	}
	return out
}

func (c catalog) ask(t *testing.T) []string {
	t.Helper()
	if c.plugin == "" {
		c.plugin = "postgresql"
	}
	out, err := NewService(c, c, sensitivity.NewClassifier(c)).For(t.Context(), nil, "")
	require.NoError(t, err)
	return asked(out)
}

var shop = []string{
	"customers: id integer, email text, country text, created_at timestamp with time zone",
	"warehouses: id integer, name text",
	"orders: id integer, customer_id>customers.id integer, warehouse_id>warehouses.id integer, status character varying(20), created_at timestamp with time zone",
	"order_items: id integer, order_id>orders.id integer, quantity integer",
}

func TestAShopIsAskedAboutItsOrders(t *testing.T) {
	got := catalog{lines: shop}.ask(t)
	assert.Equal(t, []string{"How many orders for each status?", "How many orders each month?"}, got)
}

func TestATableIsNamedAsItsPreviewDoes(t *testing.T) {
	assert.Equal(t, `sales."order"`, tableIn("SELECT *\nFROM sales.\"order\"\nLIMIT 10"))
	assert.Equal(t, `"shop"."a]b"."orders"`, tableIn("SELECT TOP 10 *\nFROM [shop].[a]]b].[orders]"))
	assert.Equal(t, `"HR"."EMP"`, tableIn("SELECT *\nFROM \"HR\".\"EMP\"\nFETCH FIRST 10 ROWS ONLY"))
	assert.Empty(t, tableIn("USE `db`\nMATCH (n:`Order`)\nRETURN n\nLIMIT 10"))
}

func TestWhatCouldBeSensitiveIsNotOffered(t *testing.T) {
	for name, c := range map[string]catalog{
		"a table marked as confidential":        {lines: shop[2:3], marked: map[string][]string{"orders": {"confidential"}}},
		"the names of customers":                {lines: []string{"customers: id integer, name text", "visits: id integer, customer_id>customers.id integer"}},
		"the names of doctors":                  {lines: []string{"doctors: id integer, name text", "visits: id integer, doctor_id>doctors.id integer"}},
		"a category that says who is ill":       {lines: []string{"visits: id integer, medical_category text"}},
		"when each person signed up, by day":    {lines: []string{"patients: id integer, created_at timestamp"}},
		"people under a word nobody thought of": {lines: []string{"policyholders: id integer, name text", "visits: id integer, policyholder_id>policyholders.id integer"}},
		"what people are called by":             {lines: []string{"customers: id integer, full_name text, title text", "visits: id integer, customer_id>customers.id integer"}},
		"a group about a person":                {lines: []string{"employees: id integer, disciplinary_status text, performance_tier text, status text"}},
		"a group with a word before it":         {lines: []string{"reviews: id integer, pregnancy_status text"}},
		"private things that end in y":          {lines: []string{"pregnancies: id integer, outcome text, created_at date"}},
		"a table that is about private things":  {lines: []string{"grievances: id integer, type text, created_at date"}},
		"harmless names with private groups":    {lines: []string{"appointments: id integer, type text, created_at date", "incidents: id integer, status text", "borrowers: id integer, status text"}},
		"a private word before a harmless one":  {lines: []string{"abortion_orders: id integer, status text, created_at date", "patient_tasks: id integer, status text"}},
		"orders of patients":                    {lines: []string{"orders: id integer, patient_id integer, order_type text, created_at date"}},
		"tickets of employees, by a key":        {lines: []string{"tickets: id integer, raised_by>employees.id integer, category text"}},
		"tasks, whose status can be a note":     {lines: []string{"tasks: id integer, status text"}},
		"things that belong to somebody":        {lines: []string{"recipes: id integer, member_id integer, title text", "categories: id integer, user_id integer, name text", "comments: id integer, recipe_id>recipes.id integer", "transactions: id integer, category_id>categories.id integer"}},
		"undeclared keys to patients":           {lines: []string{"orders: orderid integer, patientid integer, status text, created_at date"}},
		"a household's money":                   {lines: []string{"transactions: id integer, category text, created_at date", "payments: id integer, category text, type text"}},
		"names of the business itself":          {lines: []string{"stores: id integer, name text", "products: id integer, name text", "tickets: id integer, store_id>stores.id integer, product_id>products.id integer"}},
		"a region called after who sells there": {lines: []string{"orders: id integer, region text, channel text"}},
		"accounts of patients":                  {lines: []string{"payments: id integer, patient_account_id integer, status text"}},
		"payments for a patient's invoice":      {lines: []string{"invoices: id integer, patient_id integer, status text", "payments: id integer, invoice_id>invoices.id integer, paid_at date"}},
		"a channel called after its owner":      {lines: []string{"posts: id integer, channel_name text"}},
		"a note somebody wrote":                 {lines: []string{"orders: id integer, delivery_status text, outcome text"}},
		"what can be called after a person":     {lines: []string{"suppliers: id integer, name text", "sites: id integer, name text", "orders: id integer, supplier_id>suppliers.id integer, site_id>sites.id integer"}},
	} {
		assert.Empty(t, c.ask(t), name)
	}
}

func TestNoQuestionIsBetterThanASillyOne(t *testing.T) {
	for name, line := range map[string]string{
		"counted already":                "orders: date date, country text, total_orders integer",
		"one line of a flat export":      "orders: id integer, menu_item_id integer, status text",
		"the versions of an order":       "orders: id integer, version integer, status text",
		"totals of a day":                "sales: id integer, region text, date date",
		"a table that only links":        "product_orders: id integer, status text",
		"one line of an order":           "orders: id integer, order_number text, product_id integer, status text",
		"an order as it once was":        "orders: id integer, status text, valid_from date",
		"products, which do not happen":  "products: id integer, category text, created_at date",
		"an abbreviation nobody says":    "inv_hdr: id integer, status text, created_at date",
		"two run together":               "custord: id integer, status text",
		"a program's own bookkeeping":    "schema_migrations: id integer, status text, created_at timestamp",
		"a log":                          "app_log: id integer, type text, created_at timestamp",
		"a copy with a year":             "orders_2023: id integer, status text",
		"a status kept as a number":      "orders: id integer, status integer",
		"a status kept as one letter":    "orders: id integer, status character(1)",
		"a code":                         "orders: id integer, status_code text",
		"a date that says when it ends":  "orders: id integer, expires_at timestamp, updated_at timestamp",
		"returns that are of tax":        "tax_returns: id integer, status text",
		"devices, which do not happen":   "devices: id integer, created_at timestamp",
		"nothing to group by or to date": "orders: id integer, note text",
	} {
		assert.Empty(t, catalog{lines: []string{line}}.ask(t), name)
	}
	assert.Empty(t, catalog{lines: shop[2:3], rows: map[string]int64{"orders": 3}}.ask(t), "a table with next to nothing in it")
	assert.Empty(t, catalog{lines: shop[2:3], rows: map[string]int64{"orders": 50_000_000}}.ask(t), "a table that takes too long to count")
	assert.NotEmpty(t, catalog{plugin: "snowflake", lines: shop[2:3], rows: map[string]int64{"orders": 50_000_000}}.ask(t))
	assert.Empty(t, catalog{plugin: "neo4j", lines: shop}.ask(t), "a source that does not answer SQL")
}

func TestNamesAreSaidAsPeopleSayThem(t *testing.T) {
	for line, want := range map[string]string{
		"ord_hdr: id integer, ord_sts text":                          "How many orders for each status?",
		"tbl_shipment: id integer, shipment_status text":             "How many shipments for each status?",
		"fct_invoice: id integer, country text":                      "How many invoices for each country?",
		"SupportTickets: Id integer, Severity text":                  "How many support tickets for each severity?",
		"orders: id integer, payment_status text":                    "How many orders for each payment status?",
		"tickets: id integer, category text, opened_at date":         "How many tickets were opened each month?",
		"payment: id integer, paid_at date":                          "How many payments each month?",
		"invoice: id integer, issued_at date":                        "How many invoices were issued each month?",
		"ord_hdr: id integer, ord_dt date":                           "How many orders each month?",
		"orders: id integer, payment_status text, order_status text": "How many orders for each status?",
	} {
		assert.Equal(t, []string{want}, catalog{lines: []string{line}}.ask(t), line)
	}
	// A framework names tables by app and model, and others by the program they belong to
	assert.Equal(t, []string{"How many orders for each status?"}, catalog{lines: []string{"orders_order: id integer, status text"}}.ask(t))
	assert.Equal(t, []string{"How many issues for each priority?"}, catalog{lines: []string{"crm_issues: id integer, issue_priority text", "crm_options: id integer"}}.ask(t))
	assert.Equal(t, []string{"How many orders for each country?"}, catalog{lines: []string{"countries: id integer, name text", "orders: id integer, country_id>countries.id integer"}}.ask(t))
}

func TestTheSameTableInTwoSchemasIsNotAskedAbout(t *testing.T) {
	in := func(schema string) *table {
		return &table{mrn: schema, schema: schema, name: "orders", from: schema + ".orders", columns: []column{{"status", "text"}}}
	}
	byCategory, _ := candidates([]*table{in("anna_shah"), in("ben_cole")}, false)
	assert.Empty(t, byCategory, "each may be a customer's, whose name nobody should read here")
	byCategory, _ = candidates([]*table{in("sales"), in("archive")}, false)
	require.Len(t, byCategory, 1, "a copy that was put away does not count")
	assert.Equal(t, []string{"sales"}, byCategory[0].Tables)
}

func TestTheNumberOfRowsIsNotTheNumberSold(t *testing.T) {
	lines := []string{"products: id integer, name text", "order_items: id integer, product_id>products.id integer, quantity integer", "tickets: id integer, sales_channel text, created_at date, quantity integer"}
	assert.Empty(t, catalog{lines: lines}.ask(t))
}

// without tells of no foreign keys, as when somebody turned them all off.
type without struct{}

func (without) Told(_ context.Context, list ...*asset.Asset) ([]*asset.Asset, error) {
	out := make([]*asset.Asset, len(list))
	for i, a := range list {
		told := *a
		told.Metadata = nil
		out[i] = &told
	}
	return out, nil
}

func TestAKeyThatWasTurnedOffIsNotAskedAbout(t *testing.T) {
	c := catalog{lines: []string{"countries: id integer, name text", "orders: id integer, country_id>countries.id integer"}, plugin: "postgresql"}
	out, err := NewService(c, c, sensitivity.NewClassifier(c)).WithTold(without{}).For(t.Context(), nil, "")
	require.NoError(t, err)
	assert.NotEmpty(t, c.ask(t))
	assert.Empty(t, out)
}

func TestTwoKeysToOneTableSayNotWhich(t *testing.T) {
	assert.Empty(t, catalog{lines: []string{"countries: id integer, name text", "shipments: id integer, origin_country_id>countries.id integer, destination_country_id>countries.id integer"}}.ask(t))
}

func TestAKeyIsFollowedToTheTableItNames(t *testing.T) {
	same := func(schema string) *table { return &table{mrn: schema, schema: schema, name: "order"} }
	sales, archive := same("sales"), same("archive")
	line := &table{schema: "sales", name: "line"}
	tables := []*table{archive, sales, line}
	key := func(to string) asset.ForeignKey {
		return asset.ForeignKey{Columns: []string{"order_id"}, ReferencedTable: to, ReferencedColumns: []string{"id"}}
	}
	assert.Same(t, sales, pointedTo(tables, line, key("order")))
	assert.Same(t, archive, pointedTo(tables, line, key("archive.order")))
	assert.Same(t, sales, pointedTo(tables, line, key("shop.sales.order")))
	assert.Nil(t, pointedTo(tables, line, key("elsewhere.order")), "to guess would be to join the wrong one")
	assert.Nil(t, pointedTo(tables, sales, asset.ForeignKey{Columns: []string{"a", "b"}, ReferencedTable: "line", ReferencedColumns: []string{"a", "b"}}))
}

// two is a poor source listed before a rich one.
type two struct{ poor, rich catalog }

func (two) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	return []*dataquery.Source{{Name: "poor", PluginID: "postgresql"}, {Name: "rich", PluginID: "postgresql"}}, 2, nil
}

func (c two) of(source string) catalog {
	if source == "poor" {
		return c.poor
	}
	return c.rich
}

func (c two) ListSourceTables(ctx context.Context, p auth.Principal, source, _ string, _ int) ([]dataquery.SourceTable, error) {
	return c.of(source).ListSourceTables(ctx, p, source, "", 0)
}

func TestTheSourceWithTheMostToAskIsTaken(t *testing.T) {
	c := two{poor: catalog{lines: []string{"payments: id integer, created_at date"}}, rich: catalog{lines: shop}}
	all := catalog{lines: append(slices.Clone(c.poor.lines), shop...)}
	s := NewService(c, all, sensitivity.NewClassifier(all))
	got, err := s.For(t.Context(), nil, "")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "rich", got[0].Source)
	assert.Equal(t, "postgresql", got[0].PluginID)
	assert.Equal(t, []string{mrnOf + "orders"}, got[0].Tables)
	got, err = s.For(t.Context(), nil, "poor")
	require.NoError(t, err)
	assert.Equal(t, []string{"How many payments each month?"}, asked(got))
}

func TestNoQuestionIsAboutATableThatPeopleReplaced(t *testing.T) {
	c := catalog{lines: []string{shop[2], "parcels: id integer, status character varying(20)"}}
	about := func() string { return strings.Join(c.ask(t), " ") }
	assert.Contains(t, about(), "How many orders for each status?")
	c.replaced = map[string]string{"orders": "parcels"}
	assert.NotContains(t, about(), "orders")
	c.replaced = map[string]string{"orders": "elsewhere"}
	assert.Contains(t, about(), "How many orders for each status?", "what replaces it is in another source")
}
