package tablefacts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMatchTakesTheTableAStatementMeans(t *testing.T) {
	of := func(schema, name, inMRN string, bare bool) Named {
		return Named{MRN: "mrn://asset/table/postgresql/" + inMRN, Schema: schema, Name: name, Bare: bare}
	}
	public, sales := of("public", "orders", "shop.public.orders", true), of("sales", "orders", "shop.sales.orders", false)
	unknown := public
	unknown.Bare = false
	archive := of("archive", "orders_2024", "shop.archive.orders_2024", false)
	inFile := Named{MRN: "mrn://asset/table/sqlite/shop.orders", Name: "orders", In: "main"}
	duck := Named{MRN: "mrn://asset/table/duckdb/shop.main.orders", Schema: "main", Name: "orders", Bare: true, In: "main"}
	stage := Named{MRN: "mrn://asset/table/duckdb/shop.stage.orders", Schema: "stage", Name: "orders", In: "main"}
	dbo, hr := of("dbo", "orders", "shop.dbo.orders", true), of("hr", "orders", "shop.hr.orders", false)
	east, west := of("", "events", "east.events", false), of("", "events", "west.events", false)
	for name, c := range map[string]struct {
		ident  string
		tables []Named
		found  []int
		others []string
	}{
		"the one read by the name alone":       {"orders", []Named{sales, archive, public}, []int{2}, []string{"sales.orders", "public.orders"}},
		"nobody knows which":                   {"orders", []Named{sales, unknown}, []int{0, 1}, []string{"sales.orders", "public.orders"}},
		"the schema is given":                  {`"Sales".orders`, []Named{public, sales}, []int{1}, nil},
		"the database is given":                {"shop.sales.orders", []Named{public, sales}, []int{1}, nil},
		"another schema":                       {"nosuch.orders", []Named{public, sales}, nil, []string{"public.orders", "sales.orders"}},
		"a database in place of the schema":    {"west.events", []Named{east, west}, []int{1}, nil},
		"SQLite's main":                        {`main."orders"`, []Named{inFile}, []int{0}, nil},
		"a schema SQLite has not":              {"sales.orders", []Named{inFile}, nil, []string{"orders"}},
		"DuckDB's main":                        {"main.orders", []Named{stage, duck}, []int{1}, nil},
		"DuckDB's database and main":           {"shop.main.orders", []Named{stage, duck}, []int{1}, nil},
		"DuckDB's database without main":       {"shop.orders", []Named{stage, duck}, []int{1}, nil},
		"SQL Server's dbo":                     {"[dbo].[orders]", []Named{hr, dbo}, []int{1}, nil},
		"SQL Server's database and dbo":        {"shop.dbo.orders", []Named{hr, dbo}, []int{1}, nil},
		"SQL Server's dbo left out":            {"shop..orders", []Named{hr, dbo}, []int{1}, []string{"hr.orders", "dbo.orders"}},
		"PostgreSQL's public":                  {"public.orders", []Named{sales, public}, []int{1}, nil},
		"no table of that database":            {"north.events", []Named{east, west}, nil, []string{"east.events", "west.events"}},
		"a name that has its database in it":   {"orders", []Named{of("public", "shop.public.orders", "shop.public.orders", false)}, []int{0}, nil},
		"an MRN that has the name alone":       {"sales.orders", []Named{of("public", "orders", "orders", false), of("sales", "orders", "orders", false)}, []int{1}, nil},
		"a name that only holds what is asked": {"orders", []Named{archive}, nil, []string{"archive.orders_2024"}},
	} {
		found, others := Match(c.ident, c.tables)
		assert.Equal(t, c.found, found, name)
		assert.Equal(t, c.others, others, name)
	}
}

func TestAFailedStatementHearsOfNoTableAsIfItWereTheOne(t *testing.T) {
	tables := []Named{{MRN: "mrn://asset/table/postgresql/shop.sales.orders", Schema: "sales", Name: "orders"}, {MRN: "mrn://asset/table/postgresql/shop.public.orders", Schema: "public", Name: "orders"}}
	columns := []string{"region", "total"}
	note := func() string {
		return Failed("SELECT totl FROM orders o JOIN orders p ON true", func(string) []Named { return tables }, func(i int) *Described {
			return &Described{MRN: tables[i].MRN, Name: "orders", Schema: map[string]string{"columns": `[{"column_name":"` + columns[i] + `","data_type":"text"}]`}}
		})
	}
	const both = "- 2 tables in this source are called orders: sales.orders, public.orders. Name the schema or database of the one you mean."
	got := note()
	assert.Contains(t, got, "- The columns of shop.sales.orders: region text")
	assert.Contains(t, got, "- The columns of shop.public.orders: total text")
	assert.Equal(t, 1, strings.Count(got, both), got)

	tables[1].Bare = true
	got = note()
	assert.Contains(t, got, "- The columns of shop.public.orders: total text")
	assert.NotContains(t, got, "region")
	assert.Contains(t, got, both, "a role may have a search path that Marmot does not know")
}

// However many tables have a name or one like it, a failed statement hears of five.
func TestAFailedStatementHearsOfFiveTablesAtMost(t *testing.T) {
	var tables []Named
	for _, tenant := range "abcdefg" {
		tables = append(tables, Named{MRN: "mrn://asset/table/postgresql/shop." + string(tenant) + ".orders", Schema: string(tenant), Name: "orders"})
	}
	note := func(statement string) string {
		return Failed(statement, func(string) []Named { return tables }, func(i int) *Described { return &Described{MRN: tables[i].MRN, Name: "orders"} })
	}
	assert.Contains(t, note("SELECT * FROM orderz"), "- There is no orderz in this source. Tables with a like name: a.orders, b.orders, c.orders, d.orders, e.orders")
	assert.NotContains(t, note("SELECT * FROM orderz"), "f.orders")
	assert.Contains(t, note("SELECT * FROM orders"), "- More than 5 tables in this source are called orders: a.orders, b.orders, c.orders, d.orders, e.orders. Name the")
}
