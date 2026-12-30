package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// An order that names its buyer is still an order. Its takings by month and its largest totals say nothing of a person.
func TestReviewOrdersThatNameTheirBuyerAreStillAddedUp(t *testing.T) {
	orders := reviewTable("sales_order", "entity_id integer", "status text", "store_name text", "grand_total numeric", "customer_firstname text", "customer_lastname text", "created_at timestamp")
	for _, q := range []struct{ statement, columns string }{
		{"SELECT date_trunc('month', created_at) AS month, sum(grand_total) AS revenue FROM sales_order GROUP BY 1 ORDER BY 1", "month,revenue"},
		{"SELECT created_at::date AS day, count(*) FROM sales_order GROUP BY 1 ORDER BY 1", "day,count"},
		{"SELECT store_name, count(*) FROM sales_order GROUP BY store_name", "store_name,count"},
		{"SELECT entity_id, grand_total FROM sales_order ORDER BY grand_total DESC LIMIT 5", "entity_id,grand_total"},
	} {
		held := reviewClass(t, q.statement, q.columns, orders)
		assert.Equal(t, Clean, held.Class, "%s: %s", q.statement, held.Why)
	}
}

// A table named in letters of which no list has a word may be about people, so free text of it is held as that of one that is.
func TestReviewFreeTextIsHeldWhereNoListKnowsTheTable(t *testing.T) {
	for _, table := range []string{"მომხმარებლები", "հաճախորդներ", "গ্রাহক", "ደንበኞች"} {
		for _, column := range []string{"remarks", "instagram", "hiv"} {
			s := "SELECT " + column + ", count(*) FROM \"" + table + "\" GROUP BY " + column
			assert.NotEqual(t, Clean, reviewClass(t, s, column+",count", reviewTable(table, "id integer", column+" text")).Class, s)
		}
	}
}

// Rows that do not share a number are a fact about a key, not a wish to keep the table to oneself.
func TestReviewADescriptionOfAKeyIsNoMark(t *testing.T) {
	orders := reviewTable("orders", "id integer", "status text")
	orders.Description = "Two rows do not share an order number"
	s := "SELECT status, count(*) FROM orders GROUP BY status"
	held := reviewClass(t, s, "status,count", orders)
	assert.Equal(t, Clean, held.Class, held.Why)
}
