package sqlwitness

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Each is what PostgreSQL 19 or MySQL 8.4 made of a view, over the shop's names.
func TestReadsViewsInTheDatabasesWords(t *testing.T) {
	const joined = "SELECT o.id FROM (orders o JOIN customers c ON ((c.id = o.customer_id))) WHERE "
	const join = "join customers(id) = orders(customer_id)"
	for _, c := range []struct {
		dialect, text string
		want          []string
	}{
		{"postgresql", joined + "((c.segment)::text ~~ 'a%'::text)", []string{join}},
		{"postgresql", joined + "((c.segment)::text !~~* 'a%'::text)", []string{join}},
		{"postgresql", joined + "((o.status)::text = ANY ((ARRAY['paid'::character varying, 'open'::character varying])::text[]))", []string{join, "cond orders.status IN ('open', 'paid')"}},
		{"postgresql", joined + "((o.status)::text <> ALL ((ARRAY['paid'::character varying, 'open'::character varying])::text[]))", []string{join, "cond orders.status NOT IN ('open', 'paid')"}},
		{"postgresql", joined + "((o.status)::text IS DISTINCT FROM 'paid'::text)", []string{join}},
		{"postgresql", joined + "(NOT ((o.status)::text IS DISTINCT FROM 'paid'::text))", []string{join, "cond orders.status = 'paid'"}},
		{"postgresql", joined + "(((c.segment)::text COLLATE \"C\") = 'x'::text)", []string{join}},
		{"postgresql", joined + "(TRIM(BOTH ' '::text FROM c.segment) = 'x'::text)", []string{join}},
		{"postgresql", joined + "(TRIM(BOTH FROM c.segment) = 'x'::text)", []string{join}},
		{"mysql", "select `o`.`id` AS `id` from (`shop`.`orders` `o` join `shop`.`customers` `c` on((`c`.`id` = `o`.`customer_id`))) where (trim(both ' ' from `c`.`segment`) = 'x')", []string{join}},
		{"postgresql", joined + "((o.placed_at, o.shipped_at) OVERLAPS (o.placed_at, o.deleted_at))", []string{join}},
		{"postgresql", "SELECT o.id, rank() OVER w AS rank FROM (orders o JOIN customers c ON ((c.id = o.customer_id))) WINDOW w AS (PARTITION BY c.id ORDER BY o.id), v AS (ORDER BY o.id) ORDER BY o.id", []string{join}},
		{"postgresql", "SELECT o.id, c.*::customers AS c FROM (orders o JOIN customers c ON ((c.id = o.customer_id)))", []string{join}},
		{"postgresql", "SELECT v.b FROM ((customers c JOIN orders o ON ((o.customer_id = c.id))) JOIN ( VALUES (1,'x'::text), (2,'y'::text)) v(a, b) ON ((v.a = c.id)))", []string{join}},
		{"postgresql", "SELECT u.u FROM ((customers c JOIN orders o ON ((o.customer_id = c.id))) CROSS JOIN LATERAL unnest(c.tags) WITH ORDINALITY u(u, n))", []string{join}},
		{"postgresql", "SELECT o.id FROM (orders o JOIN customers c ON ((NOT (c.id IS DISTINCT FROM o.customer_id))))", []string{join}},
		{"postgresql", "SELECT o.id FROM (orders o JOIN customers c ON ((c.id IS NOT DISTINCT FROM o.customer_id)))", []string{join}},
		{"postgresql", "SELECT 1 FROM (stock_levels l JOIN warehouses w ON (((w.code)::text = (l.warehouse_code)::text)))", []string{"join stock_levels(warehouse_code) = warehouses(code)"}},
		{"postgresql", "SELECT 1 FROM (orders o JOIN customers c ON (((c.id)::text = (o.customer_id)::text)))", []string{join + " converted"}},
		{"postgresql", "SELECT 1 FROM (orders o JOIN customers c ON (((c.segment)::integer = o.customer_id)))", []string{"join customers(segment) = orders(customer_id) converted"}},
	} {
		got := told2lines(read(t, c.dialect, c.text))
		assert.ElementsMatch(t, c.want, got, c.text)
	}
}
