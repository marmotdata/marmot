package sqlwitness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// above is what stands before a table's name in each dialect of the made-up shop.
var above = map[string][]string{
	"postgresql": {"shop", "public"}, "mysql": {"shop"}, "bigquery": {"acme-shop", "sales"},
	"snowflake": {"ANALYTICS", "SALES"}, "sqlserver": {"Shop", "dbo"}, "trino": {"hive", "sales"},
}

func shop(t testing.TB, dialect string) *Catalogue {
	t.Helper()
	raw, err := os.ReadFile("testdata/catalogue.txt")
	require.NoError(t, err)
	var tables []Table
	for line := range strings.Lines(string(raw)) {
		name, columns, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok || line[0] == '#' {
			continue
		}
		path := slices.Clone(above[dialect])
		if schema, last, two := strings.Cut(name, "."); two {
			path[len(path)-1], name = schema, last
		}
		table := Table{ID: name, Path: append(path, name)}
		for c := range strings.SplitSeq(columns, ", ") {
			name, kind, _ := strings.Cut(c, " ")
			table.Columns = append(table.Columns, Column{Name: strings.TrimRight(name, "*!"), Type: kind, Values: strings.HasSuffix(name, "*"), Held: strings.HasSuffix(name, "!")})
		}
		tables = append(tables, table)
	}
	return NewCatalogue(tables)
}

type sample struct {
	name, dialect, text string
	truth               []string
}

func samples(t testing.TB, file string) []sample {
	t.Helper()
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var out []sample
	for _, part := range strings.Split("\n"+string(raw), "\n### ")[1:] {
		name, rest, _ := strings.Cut(part, "\n")
		text, truth, ok := strings.Cut(rest, "\n=>")
		require.True(t, ok, name)
		s := sample{name: name, text: text}
		s.dialect = strings.TrimSuffix(strings.Fields(name)[1], ",")
		for line := range strings.Lines(truth) {
			if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
				s.truth = append(s.truth, line)
			}
		}
		out = append(out, s)
	}
	return out
}

func told2lines(r Reading) []string {
	var out []string
	add := func(line string) {
		if !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	for _, s := range r.Said {
		for _, j := range s.Joins {
			add("join " + j.String())
		}
		for _, c := range s.Conditions {
			add("cond " + c.String())
		}
		for _, d := range s.Days {
			add("day " + d.String())
		}
		for _, f := range s.Figures {
			add("figure " + f.String())
		}
	}
	if len(r.Said) == 0 {
		add("skipped")
	}
	return out
}

// otherwise are lines that are true and that a tester left out or wrote in another way. Each was looked at by hand; a line that is false never goes here.
var otherwise = map[string]string{
	"tester-1 04 figure orders_here = COUNT(orders.id) over orders, stores and more":                                                                                                              "a condition in an outer join is not told of a figure, which says more",
	"tester-1 05 join payments(id, order_id) = refunds(payment_id, order_id) more":                                                                                                                "the statement compares the amounts as well",
	"tester-1 36 figure hours_to_deliver = AVG(TIMESTAMP_DIFF(shipments.delivered_at, shipments.shipped_at, hour)) over shipments, warehouses where shipments.delivered_at IS NOT NULL and more":  "HOUR in small letters",
	"tester-1 38 figure countries = COUNT(DISTINCT customers.country) over customers and more":                                                                                                    "the UNION it is joined to is the more",
	"tester-1 50 figure Card % = SUM(CASE WHEN payments.method = 'card' THEN payments.amount ELSE 0 END) * 100.0 / SUM(payments.amount) over payments where payments.state = 'captured' and more": "CASE a WHEN 1 is written as CASE WHEN a = 1",
	"tester-1 52 figure a0 = SUM(CAST(orders.amount_cents AS bigint)) over orders, stores where stores.region IN ('north', 'south')":                                                              "BIGINT in small letters",
	"tester-1 53 figure last_day = MAX(stock_levels.day) over stock_levels":                                                                                                                       "it is the name of the column its query fills",
	"tester-1 56 figure alive = COUNT(subscriptions.id) over subscriptions and more":                                                                                                              "a condition in an outer join is not told of a figure, which says more",
	"tester-2 18 figure first_at = MIN(orders.placed_at) over orders where orders.status <> 'cancelled'":                                                                                          "a figure of a step on the way",
	"tester-2 19 figure order_count = COUNT(orders.id) over customers, orders and more":                                                                                                           "a condition in an outer join is not told of a figure, which says more",
	"tester-2 22 figure opened_at = MAX(tickets.opened_at) over tickets":                                                                                                                          "a figure of a query in FROM",
	"tester-2 29 figure revenue = COALESCE(SUM(payments.amount), 0) over payments and more":                                                                                                       "a condition in an outer join is not told of a figure, which says more",
	"tester-2 38 figure avg_hours_to_close = AVG(EXTRACT(epoch FROM tickets.closed_at - tickets.opened_at) / 3600) over tickets where tickets.status = 'closed' in a period of tickets.opened_at": "EPOCH in small letters",
	"tester-2 49 figure lowest = MIN(stock_levels.on_hand) over stock_levels, warehouses and more":                                                                                                "the day is compared with a query, which is not told",
	"tester-2 54 figure refunded = SUM(refunds.amount) over payments, refunds and more":                                                                                                           "the day is compared with a variable, which is not told",
	"tester-2 89 figure first_seen = MIN(sessions.started_at) over sessions, users":                                                                                                               "left out by the tester",
	"tester-3 07 figure last_order = MAX(orders.placed_at) over orders where orders.status NOT IN ('cancelled', 'refunded') and more":                                                             "left out by the tester",
	"tester-3 10 figure at = MIN(events.occurred_at) over events and more":                                                                                                                        "left out by the tester",
	"tester-3 16 figure n_orders = COUNT(orders.id) over customers, orders where customers.is_test = false and more":                                                                              "a condition or a period that is not told, for which it says more",
	"tester-3 34 figure avg_hours = AVG(TIMESTAMPDIFF(hour, tickets.opened_at, tickets.closed_at)) over tickets in a period of tickets.opened_at":                                                 "HOUR in small letters",
	"tester-3 38 join orders(store_id) = stores(id) more":                                                                                                                                         "a condition or a tie that is not told, for which it says more",
	"tester-3 38 figure paid_orders = COUNT(DISTINCT orders.id) over orders, stores and more":                                                                                                     "a condition or a tie that is not told, for which it says more",
	"tester-3 42 figure avg_order = AVG(orders.amount_cents) over orders, stores and more":                                                                                                        "a condition or a period that is not told, for which it says more",
	"tester-3 64 join payments(order_id) = refunds(order_id) more":                                                                                                                                "the more is needless: an OR names both tables and ties neither",
}

func TestStatements(t *testing.T) {
	files, err := filepath.Glob("testdata/*.txt")
	require.NoError(t, err)
	for _, file := range files {
		if strings.HasSuffix(file, "catalogue.txt") {
			continue
		}
		t.Run(strings.TrimSuffix(filepath.Base(file), ".txt"), func(t *testing.T) {
			right, missed := 0, 0
			for _, s := range samples(t, file) {
				said := told2lines(shop(t, s.dialect).Read(s.text, Dialect(s.dialect), Place{}))
				for _, line := range said {
					switch {
					case slices.Contains(s.truth, line):
						right++
					case line != "skipped" && otherwise[strings.TrimSuffix(filepath.Base(file), ".txt")+" "+s.name[:2]+" "+line] == "":
						t.Errorf("%s\n  said %s", s.name, line)
					}
				}
				for _, line := range s.truth {
					if !slices.Contains(said, line) {
						missed++
						t.Logf("%s\n  left out %s", s.name, line)
					}
				}
			}
			t.Logf("%d right, %d left out", right, missed)
			assert.Less(t, missed*4, right+missed, "more than a quarter is left out")
			if file == "testdata/own.txt" {
				assert.Zero(t, missed)
			}
		})
	}
}
