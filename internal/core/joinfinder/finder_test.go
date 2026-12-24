package joinfinder

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	parent, child, out := map[string]bool{}, map[string]bool{}, Match{}
	runs := map[string][]int64{}
	// split parts a value into what is before its last number and that number
	split := func(k string) (string, int64, bool) {
		head := strings.TrimRight(k, "0123456789")
		n, err := strconv.ParseInt(k[len(head):], 10, 64)
		return head, n, err == nil
	}
	for _, v := range m.values(j.To, j.ToColumns, how) {
		k := strings.Join(v, sep)
		if head, n, ok := split(k); ok && !parent[k] {
			runs[head] = append(runs[head], n)
		}
		parent[k] = true
	}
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
		if !parent[k] {
			continue
		}
		out.ValuesFound++
		if head, n, ok := split(k); ok {
			run := runs[head]
			slices.Sort(run)
			i := slices.Index(run, n)
			if len(run) > 1 && (i == 0 || i == len(run)-1 || run[i]-run[i-1] == run[i+1]-run[i]) {
				out.Run++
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

// apart gives n numbers with gaps of 1 to 26 between them.
func apart(n, first int, format string) []string {
	var out []string
	for i := range n {
		first += 1 + (i*i*7+i*3)%26
		out = append(out, fmt.Sprintf(format, first))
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

var sparse = apart(200, 1000, "%d")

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
		"a run with one value far away": {func(m *memory) {
			m.add("customers", "id", "id bigint", dense)
			m.add("orders", "", "customer_id bigint", append(repeat(dense, 150, 600), "999999"))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"a run of every tenth number": {func(m *memory) {
			m.add("customers", "id", "id bigint", some(200, 1, 10, "%d"))
			m.add("orders", "", "customer_id bigint", repeat(some(200, 1, 10, "%d"), 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"a run behind letters": {func(m *memory) {
			m.add("batches", "code", "code text", some(200, 1, 1, "B-%04d"))
			m.add("fines", "", "batch_code text", repeat(some(200, 1, 1, "B-%04d"), 150, 600))
		}, map[string]Standing{"fines.batch_code>batches.code": Guess}},
		"few values": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 3, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"one value in most rows and none of the others there": {func(m *memory) {
			m.add("customers", "code", "code text", append([]string{"NONE"}, sparse...))
			m.add("orders", "", "customer_code text", append(repeat([]string{"NONE"}, 1, 2000), some(20, 1, 1, "x%d")...))
		}, map[string]Standing{"orders.customer_code>customers.code": Guess}},
		"another type": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id text", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess}},
		"values missing": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse[:50])
			m.add("orders", "", "customer_id bigint", repeat(sparse, 200, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Dropped}},
		"a key nobody declared": {func(m *memory) {
			m.add("customers", "", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Fact}},
		"an id that repeats": {func(m *memory) {
			m.add("customers", "", "id bigint", append([]string{sparse[0]}, sparse...))
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Dropped}},
		"a backup is never the parent": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse, "city text", repeat(sparse, 9, 200))
			m.add("customers_old", "", "id bigint", sparse, "city text", repeat(sparse, 9, 200))
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>customers.id": Fact, "orders.customer_id>customers_old.id": Dropped}},
		"two tables of that name hold the values": {func(m *memory) {
			m.add("eu_customers", "id", "id bigint", sparse)
			m.add("us_customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>eu_customers.id": Guess, "orders.customer_id>us_customers.id": Dropped}},
		"two tables of that name, and one holds the values": {func(m *memory) {
			m.add("eu_customers", "id", "id bigint", apart(200, 5000, "%d"))
			m.add("us_customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>eu_customers.id": Dropped, "orders.customer_id>us_customers.id": Fact}},
		"one of two like tables lacks values": {func(m *memory) {
			m.add("eu_customers", "id", "id bigint", sparse[:100], "city text", sparse[:100])
			m.add("uk_customers", "id", "id bigint", sparse, "city text", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"orders.customer_id>eu_customers.id": Dropped, "orders.customer_id>uk_customers.id": Guess}},
		"a side table in place of the parent": {func(m *memory) {
			m.add("customer_settings", "customer_id", "customer_id bigint", sparse)
			m.add("customers_2023", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{}},
		"tables whose columns begin with a tag": {func(m *memory) {
			m.add("t_kunde", "", "kd_nr bigint", sparse, "kd_name text", repeat(sparse, 9, 200))
			m.add("t_auftrag", "", "auf_nr bigint", some(600, 1, 1, "%d"), "auf_kd_nr bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"t_auftrag.auf_kd_nr>t_kunde.kd_nr": Fact}},
		"copies of a schema": {func(m *memory) {
			for _, s := range []string{"prod", "test"} {
				m.add(s+".customers", "id", "id bigint", sparse)
				m.add(s+".orders", "", "customer_id bigint", repeat(sparse, 150, 600))
			}
		}, map[string]Standing{"prod.orders.customer_id>prod.customers.id": Fact, "test.orders.customer_id>test.customers.id": Fact}},
		"a key of two columns": {func(m *memory) {
			tenants, ids := append(some(100, 7, 0, "%d"), some(100, 8, 0, "%d")...), sparse
			m.add("projects", "tenant_id+id", "tenant_id integer", tenants, "id integer", ids)
			m.add("tasks", "", "tenant_id integer", tenants, "project_id integer", ids)
		}, map[string]Standing{"tasks.tenant_id+project_id>projects.tenant_id+id": Fact}},
		"a row of the same table": {func(m *memory) {
			m.add("folders", "id", "id bigint", sparse, "parent_folder_id bigint", append([]string{""}, repeat(sparse, 60, 199)...))
		}, map[string]Standing{"folders.parent_folder_id>folders.id": Fact}},
		"few codes and a name that fits in part": {func(m *memory) {
			m.add("order_statuses", "code", "code text", []string{"new", "paid", "sent", "held", "back", "lost"})
			m.add("payments", "", "status_code text", repeat([]string{"new", "paid", "sent", "held", "back", "lost"}, 6, 80))
		}, map[string]Standing{"payments.status_code>order_statuses.code": Guess}},
		"a copy that holds more": {func(m *memory) {
			m.add("customers", "id", "id bigint", sparse[:199], "city text", sparse[:199])
			m.add("customers_new", "id", "id bigint", sparse, "city text", sparse)
			m.add("orders", "", "customer_id bigint", append(repeat(sparse, 199, 600), sparse[199]))
		}, map[string]Standing{"orders.customer_id>customers.id": Guess, "orders.customer_id>customers_new.id": Dropped}},
		"a table that is out of use": {func(m *memory) {
			m.add("legacy_customers", "id", "id bigint", sparse)
			m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{}},
		"a key and a label under one name": {func(m *memory) {
			m.add("races", "", "id bigint", sparse, "race text", repeat(sparse, 200, 200))
			m.add("heroes", "", "race_id bigint", repeat(sparse, 150, 600))
		}, map[string]Standing{"heroes.race_id>races.id": Fact}},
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
		m.add("eu_customers", "id", "id bigint", apart(200, 5000, "%d"))
		m.add("us_customers", "", "id bigint", sparse, "city text", repeat(sparse, 9, 200))
		m.add("us_customers_new", "", "id bigint", sparse, "city text", repeat(sparse, 9, 200))
		m.add("orders", "", "customer_id bigint", repeat(sparse, 150, 600))
		return m
	}
	eu, us := "orders.customer_id>eu_customers.id", "orders.customer_id>us_customers.id"
	for fails, want := range map[string][2]Standing{
		"":                                    {Dropped, Fact},
		"orders.customer_id=eu_customers":     {NotChecked, Guess},
		"orders.customer_id=us_customers":     {Dropped, NotChecked},
		"hold us_customers":                   {Dropped, NotChecked},
		"orders.customer_id=us_customers_new": {Dropped, Guess},
	} {
		m := given()
		m.fails = func(what string) bool { return what == fails }
		got := find(m, Limits{})
		require.Equal(t, want, [2]Standing{got[eu].Standing, got[us].Standing}, fails)
	}
}

func TestAGuessKeepsWhatAWitnessNeeds(t *testing.T) {
	m := &memory{}
	dense := some(200, 1, 1, "%d")
	m.add("eu_customers", "id", "id bigint", dense)
	m.add("us_customers", "id", "id bigint", dense)
	m.add("orders", "", "customer_id text", repeat(dense, 150, 600))
	m.add("carts", "", "customer_id bigint", append(repeat(dense, 150, 600), some(30, 900, 1, "%d")...))
	got := find(m, Limits{})
	for _, to := range []string{"eu_customers", "us_customers"} {
		v := got["orders.customer_id>"+to+".id"]
		require.Equal(t, []Doubt{OtherType, ByChance, SeveralFit}, v.Doubts)
		require.True(t, v.AwaitsWitness())
		require.Equal(t, Match{Rows: 600, RowsFound: 600, Values: 150, ValuesFound: 150, Run: 150}, v.Match)
		require.Equal(t, AsText, v.Compare)
		require.NotZero(t, v.At)
		// A witness does not make up for values that are not there
		v = got["carts.customer_id>"+to+".id"]
		require.Contains(t, v.Doubts, SomeMissing)
		require.False(t, v.AwaitsWitness())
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
		"customer_id": "customer", "CustomerID": "customer", "billingAddressId": "billing address",
		"id": "", "atom_id2": "atom", "sku": "sku", "HTTPServerNo": "http server",
	} {
		stem, _ := meant(words(column))
		require.Equal(t, want, strings.Join(stem, " "), column)
	}
	for table, want := range map[string]string{"Companies": "company", "appointment_statuses": "appointment status", "houses": "house", "addresses": "address", "zip_codes": "zip", "boxes": "box", "bus": "bus", "customers_2023": "customer 2023"} {
		require.Equal(t, want, strings.Join(thing(table), " "), table)
	}
	require.Equal(t, short, fits([]string{"acct"}, []string{"account"}))
	require.Equal(t, noFit, fits([]string{"carrier"}, []string{"customer"}))
}
