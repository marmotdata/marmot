package joinfinder

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// memory answers counts from rows held here.
type memory struct {
	rows   map[string][][]string
	fails  func(what string) bool
	asked  []string
	tables []*Table
}

// add makes a table out of "name type" columns, the values of each and its declared key.
func (m *memory) add(name, key string, columns ...any) *Table {
	t := &Table{Name: name, Schema: "public"}
	if schema, rest, ok := strings.Cut(name, "."); ok {
		t.Schema, t.Name = schema, rest
	}
	if key != "" {
		t.Key = strings.Split(key, "+")
	}
	var rows [][]string
	for i := 0; i < len(columns); i += 2 {
		n, typ, _ := strings.Cut(columns[i].(string), " ")
		t.Columns = append(t.Columns, Column{Name: n, Type: typ})
		for r, v := range columns[i+1].([]string) {
			if r == len(rows) {
				rows = append(rows, nil)
			}
			rows[r] = append(rows[r], v)
		}
	}
	if m.rows == nil {
		m.rows = map[string][][]string{}
	}
	m.rows[t.Schema+"."+t.Name] = rows
	m.tables = append(m.tables, t)
	return t
}

func (m *memory) values(t *Table, columns []string, how Compare) (out [][]string) {
rows:
	for _, row := range m.rows[t.Schema+"."+t.Name] {
		var vs []string
		for _, c := range columns {
			for i, k := range t.Columns {
				if k.Name != c {
					continue
				}
				v := row[i]
				if how == AsText {
					v = strings.TrimLeft(strings.ToUpper(strings.TrimSpace(v)), "0")
				}
				if v == "" {
					continue rows
				}
				vs = append(vs, v)
			}
		}
		out = append(out, vs)
	}
	return out
}

func (m *memory) ask(what string) error {
	m.asked = append(m.asked, what)
	if m.fails != nil && m.fails(what) {
		return errors.New("too slow")
	}
	return nil
}

func (m *memory) Hold(_ context.Context, t *Table, columns []string) (int64, []Held, error) {
	if err := m.ask("hold " + t.Name); err != nil {
		return 0, nil, err
	}
	var out []Held
	for _, c := range columns {
		vs, seen := m.values(t, []string{c}, AsIs), map[string]bool{}
		for _, v := range vs {
			seen[v[0]] = true
		}
		out = append(out, Held{Filled: int64(len(vs)), Distinct: int64(len(seen))})
	}
	return int64(len(m.rows[t.Schema+"."+t.Name])), out, nil
}

func (m *memory) Match(_ context.Context, j Join, how Compare) (Match, error) {
	if err := m.ask(fmt.Sprintf("%s.%s=%s", j.From.Name, strings.Join(j.FromColumns, "+"), j.To.Name)); err != nil {
		return Match{}, err
	}
	const sep = "\x00"
	parent, groups, child, out := map[string]bool{}, map[string]bool{}, map[string]bool{}, Match{}
	for _, v := range m.values(j.To, j.ToColumns, how) {
		parent[strings.Join(v, sep)] = true
	}
	var lo, hi int64
	numbers := false
	for _, v := range m.values(j.From, j.FromColumns, how) {
		k := strings.Join(v, sep)
		out.Rows++
		if parent[k] {
			out.RowsFound++
		}
		if child[k] {
			continue
		}
		child[k] = true
		out.Values++
		if parent[k] {
			out.ValuesFound++
		}
		groups[strings.Join(v[:len(v)-1], sep)] = true
		if n, err := strconv.ParseInt(v[len(v)-1], 10, 64); err == nil {
			if !numbers || n < lo {
				lo = n
			}
			if !numbers || n > hi {
				hi = n
			}
			numbers = true
		}
	}
	if numbers {
		out.Room = (hi - lo + 1) * int64(len(groups))
		for k := range parent {
			i := strings.LastIndex(k, sep)
			group := ""
			if i >= 0 {
				group = k[:i]
			}
			n, err := strconv.ParseInt(k[i+1:], 10, 64)
			if groups[group] && err == nil && n >= lo && n <= hi {
				out.Taken++
			}
		}
	}
	return out, nil
}

// some gives n values that jump by step, written by format.
func some(n, first, step int, format string) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf(format, first+i*step))
	}
	return out
}

// repeat gives the first few of some values again and again.
func repeat(values []string, few, n int) []string {
	var out []string
	for i := range n {
		out = append(out, values[(i*7)%few])
	}
	return out
}

func find(m *memory, limits Limits) map[string]Verdict {
	out := map[string]Verdict{}
	for _, v := range Find(context.Background(), m.tables, m, limits) {
		s := func(t *Table) string {
			if t.Schema != "public" {
				return t.Schema + "." + t.Name
			}
			return t.Name
		}
		out[fmt.Sprintf("%s.%s>%s.%s", s(v.From), strings.Join(v.FromColumns, "+"), s(v.To), strings.Join(v.ToColumns, "+"))] = v
	}
	return out
}

var sparse = some(200, 1000, 13, "%d")

func TestFindSaysWhatAJoinIsWorth(t *testing.T) {
	dense := some(200, 1, 1, "%d")
	for name, c := range map[string]struct {
		given func(m *memory)
		want  map[string]Standing
	}{
		"a name and sparse numbers": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id integer", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Fact}},
		"a dense run of numbers": {func(m *memory) {
			m.add("customers", "id", "id bigint", dense)
			m.add("orders", "", "customer_id bigint", repeat(dense, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"a dense run kept as text": {func(m *memory) {
			m.add("customers", "id", "id text", dense)
			m.add("orders", "", "customer_id text", repeat(dense, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"few numbers out of a half-full run": {func(m *memory) {
			m.add("customers", "id", "id bigint", some(50, 2, 2, "%d"))
			m.add("orders", "", "customer_id bigint", []string{"2", "4", "8"})
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"another type": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id text", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"zeros in front": {func(m *memory) {
			m.add("customers", "no", "no text", some(200, 1000, 13, "%08d"))
			m.add("orders", "", "customer_no text", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_no>customers.no": Guess}},
		"values missing": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse[:50])
			m.add("orders", "", "customer_id bigint", repeat(sparse, 200, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Dropped}},
		"a key nobody declared": {func(m *memory) {
			m.add("customers", "", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Fact}},
		"an id that repeats is no target": {func(m *memory) {
			m.add("customers", "", "id bigint", append([]string{sparse[0]}, sparse...))
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{}},
		"a backup is never the parent": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse, "city text", repeat(sparse, 9, 200))
			m.add("customers_old", "", "id bigint", sparse, "city text", repeat(sparse, 9, 200))
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Fact}},
		"two tables of that name hold the values": {func(m *memory) {
			m.add("eu_customers", "id", "id bigint", sparse)
			m.add("us_customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>eu_customers.id": Guess, "orders.customer_id>us_customers.id": Dropped}},
		"two tables of that name, and one holds the values": {func(m *memory) {
			m.add("eu_customers", "id", "id bigint", some(200, 1001, 13, "%d"))
			m.add("us_customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>eu_customers.id": Dropped, "orders.customer_id>us_customers.id": Fact}},
		"a side table in place of the parent": {func(m *memory) {
			m.add("customer_settings", "customer_id", "customer_id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customer_settings.customer_id": Guess}},
		"a code of its own, with a side table": {func(m *memory) {
			m.add("items", "sku", "sku text", some(200, 1, 1, "TS-%04d"))
			m.add("photos", "sku", "sku text", some(150, 1, 1, "TS-%04d"))
			m.add("sales", "", "sku text", repeat(some(200, 1, 1, "TS-%04d"), 140, 600))
		}, map[string]Standing{"sales.sku>items.sku": Fact, "sales.sku>photos.sku": Dropped, "photos.sku>items.sku": Fact, "items.sku>photos.sku": Dropped}},
		"the status of something else": {func(m *memory) {
			m.add("tickets", "id", "id bigint", sparse)
			m.add("ticket_statuses", "status", "status text", []string{"open", "closed", "held"})
			m.add("orders", "", "status text", repeat([]string{"open", "closed"}, 2, 80))
		}, map[string]Standing{"orders.status>ticket_statuses.status": Guess}},
		"copies of a schema": {func(m *memory) {
			for _, s := range []string{"prod", "test"} {
				m.add(s+".customers", "id", "id bigint", sparse)
				m.add(s+".orders", "", "customer_id bigint", repeat(sparse, 150, 600))
			}
		}, map[string]Standing{"prod.orders.customer_id>prod.customers.id": Fact, "test.orders.customer_id>test.customers.id": Fact}},
		"a key of two columns": {func(m *memory) {
			tenants, ids := repeat(some(5, 10, 1, "%d"), 5, 100), some(100, 1, 3, "%d")
			m.add("projects", "tenant_id+id", "tenant_id integer", tenants, "id integer", ids)
			m.add("tasks", "", "tenant_id integer", tenants, "project_id integer", ids)
		}, map[string]Standing{"tasks.tenant_id+project_id>projects.tenant_id+id": Fact}},
		"a parent in the same table": {func(m *memory) {
			m.add("folders", "id", "id bigint", sparse, "parent_id bigint", append([]string{""}, repeat(sparse, 60, 199)...))
		}, map[string]Standing{"folders.parent_id>folders.id": Fact}},
		"nothing to look for": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", []string{"", ""})
		}, map[string]Standing{"orders.customer_id>customers.id": NotChecked}},
	} {
		t.Run(name, func(t *testing.T) {
			m := &memory{}
			c.given(m)
			got := map[string]Standing{}
			for k, v := range find(m, Limits{}) {
				require.NotEmpty(t, v.Reason)
				got[k] = v.Standing
			}
			require.Equal(t, c.want, got)
		})
	}
}

func TestACountThatFailedIsNotANo(t *testing.T) {
	given := func() *memory {
		m := &memory{}
		m.add("eu_customers", "id", "id bigint", some(200, 1001, 13, "%d"))
		m.add("us_customers", "", "id bigint", sparse)
		m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		return m
	}
	eu, us := "orders.customer_id>eu_customers.id", "orders.customer_id>us_customers.id"
	for fails, want := range map[string][2]Standing{
		"":                                {Dropped, Fact},
		"orders.customer_id=eu_customers": {NotChecked, Guess},
		"orders.customer_id=us_customers": {Dropped, NotChecked},
		"hold us_customers":               {Dropped, NotChecked},
	} {
		m := given()
		m.fails = func(what string) bool { return what == fails }
		got := find(m, Limits{})
		require.Equal(t, want, [2]Standing{got[eu].Standing, got[us].Standing}, fails)
	}
}

func TestFindStaysWithinItsLimits(t *testing.T) {
	m := &memory{}
	m.add("customers", "id", "id bigint", sparse)
	for i := range 5 {
		m.add(fmt.Sprintf("list%c", 'a'+i), "", "customer_id bigint", sparse, "old_customer_id bigint", sparse)
	}
	got := find(m, Limits{Statements: 4, PerTable: 1})
	require.Len(t, m.asked, 4)
	require.Len(t, got, 10)
	require.Equal(t, NotChecked, got["liste.customer_id>customers.id"].Standing)
	require.Equal(t, Fact, got["lista.customer_id>customers.id"].Standing)
}

func TestNames(t *testing.T) {
	for column, want := range map[string]string{
		"customer_id": "customer", "CustomerID": "customer", "customerid": "customer", "fk_customer": "customer", "link_to_event": "event", "billingAddressId": "billing address",
		"id": "", "atom_id2": "atom", "sku": "sku", "HTTPServerNo": "http server",
	} {
		stem, _ := meant(column)
		require.Equal(t, want, strings.Join(stem, " "), column)
	}
	for table, want := range map[string]string{"Companies": "company", "appointment_statuses": "appointment status", "houses": "house", "addresses": "address", "zip_codes": "zip", "boxes": "box", "bus": "bus"} {
		require.Equal(t, want, strings.Join(thing(table), " "), table)
	}
	require.Equal(t, short, fits([]string{"acct"}, []string{"account"}))
	require.Equal(t, noFit, fits([]string{"carrier"}, []string{"customer"}))
}
