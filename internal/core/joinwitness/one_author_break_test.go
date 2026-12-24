package joinwitness

import "testing"

import "github.com/stretchr/testify/assert"

// A dbt model that is built as a view is written once, and PostgreSQL gives the view's SQL back in words of its own. Both name one person's join, so a guess that needs two places has one.
func TestADbtModelAndTheViewItBuildsAreOnePlace(t *testing.T) {
	s := newShop(t)
	s.add(place{id: "model", kind: "Model", provider: "DBT", sql: `select o.id, c.region from "shop"."sales"."orders" o join "shop"."sales"."customers" c on o.customer_id = c.id`})
	s.add(place{id: "view", sql: " SELECT o.id,\n    c.region\n   FROM (sales.orders o\n     JOIN sales.customers c ON ((o.customer_id = c.id)));"})
	s.edge("model", "view", "CREATES")
	assert.Len(t, s.seen(), 1)
}
