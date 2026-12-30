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
