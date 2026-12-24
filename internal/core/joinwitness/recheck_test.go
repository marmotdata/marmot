package joinwitness

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A second look by the tester, at what taking a name only for a table that lineage ties the text to may have broken or left open.

const (
	crm    = "shop.stripe.customers"
	dbtAll = `with orders as (select * from "shop"."sales"."orders"), customers as (select * from "shop"."sales"."customers"), stripe as (select * from "shop"."stripe"."customers") select o.id from orders o left join customers c on o.customer_id = c.id cross join stripe`
)

// Expects the join. stripe.customers is catalogued but not asked about, as one marked as sensitive is not, and has the name of sales.customers. dbt writes names whole, so nothing is in doubt.
func TestRecheckDbtBesideATableOfTheSameNameNotAskedAbout(t *testing.T) {
	w := shopWorld(t)
	w.dbt(dbtAll, pgOrders, pgCustomers, crm)
	assert.Equal(t, []string{theJoin + "the dbt model enriched"}, w.seen())
}

// The reader puts first the side whose name is shorter to say, which depends on the tables a text may mean. It is one join all the same, with its three newest places.
func TestRecheckOneJoinIsNotTwo(t *testing.T) {
	w := newWorld(t)
	w.source("PostgreSQL", pgOrders, pgCustomers, crm)
	for i, c := range []string{"o.id", "o.region", "c.region"} {
		v := item("View", "PostgreSQL", fmt.Sprintf("shop.sales.v%d", i), strings.Replace(schemaSQL, "*", c, 1))
		w.ingest("views", "timescale", "schedule:"+c, []thing{v}, from(*v.MRN, "VIEW_OF", pg(pgOrders), pg(pgCustomers))...)
	}
	w.dbt(dbtAll, pgOrders, pgCustomers, crm)
	var places []string
	for _, j := range w.ask() {
		assert.ElementsMatch(t, []string{w.id(pg(pgOrders)), w.id(pg(pgCustomers))}, []string{j.A.Table, j.B.Table})
		places = append(places, j.Where)
	}
	assert.Equal(t, []string{"the dbt model enriched", "the view sales.v2", "the view sales.v1"}, places)
}

// One tie, through the table the model makes, and the same tables in two databases of the source: the whole names say which.
func TestRecheckDbtWithOneTieAndTwoDatabases(t *testing.T) {
	w := newWorld(t)
	w.source("PostgreSQL", pgOrders, pgCustomers, "dev.sales.orders", "dev.sales.customers", "shop.marts.enriched")
	w.dbt(compiledSQL)
	assert.Equal(t, []string{theJoin + "the dbt model enriched"}, w.seen())
}

// Expects nothing. Somebody wrote sales.orders by hand, without source() or a database, so it is that of the database the model is built in, DEV, which is not catalogued.
func TestRecheckDbtWithANameWrittenByHand(t *testing.T) {
	w := newWorld(t)
	w.source("Snowflake", "PROD.SALES.ORDERS", "PROD.SALES.CUSTOMERS")
	m := item("Model", "DBT", "DEV.MARTS.X", "select o.id from sales.orders o join PROD.SALES.CUSTOMERS c on o.customer_id = c.id")
	w.ingest("dbt", "dbt", "schedule:3", []thing{m}, from(*m.MRN, "DEPENDS_ON", named("Table", "Snowflake", "PROD.SALES.CUSTOMERS"))...)
	assert.Empty(t, w.seen())
}

// A data source or a question is no table, though it may be called as one: a service's own database is often named after its main table.
func TestRecheckSomethingThatIsNoTableHasTheName(t *testing.T) {
	for _, tt := range []struct{ name, tool, kind, sql string }{
		{"Grafana's data source", "Grafana", "DataSource", schemaSQL},
		{"Metabase's model", "Metabase", "Data Model Object", schemaSQL + " WHERE c.id IN (SELECT id FROM {{#12}} m)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := shopWorld(t)
			other := item(tt.kind, tt.tool, "Orders", "")
			chart := item("Chart", tt.tool, "Shop.Revenue", tt.sql)
			w.ingest("tool", "tool", "schedule:5", []thing{other, chart}, from(*chart.MRN, "FEEDS", *other.MRN, pg(pgOrders), pg(pgCustomers))...)
			assert.Equal(t, []string{theJoin + "the " + tt.tool + " chart Revenue"}, w.seen())
		})
	}
}

// A view that reads the same table of two databases, each by a name that says which.
func TestRecheckAViewOverTwoDatabases(t *testing.T) {
	w := newWorld(t)
	w.source("SQL Server", "Shop.dbo.Orders", "Shop.dbo.Customers", "Test.dbo.Orders", "Test.dbo.Customers")
	ms := func(p string) string { return named("Table", "SQL Server", p) }
	v := item("View", "SQL Server", "Shop.dbo.v", "CREATE VIEW dbo.v AS SELECT o.id FROM Shop.dbo.Orders o JOIN dbo.Customers c ON c.id = o.customer_id WHERE o.id NOT IN (SELECT t.id FROM Test.dbo.Orders t)")
	w.ingest("mssql", "mssql", "schedule:3", []thing{v}, from(*v.MRN, "VIEW_OF", ms("Shop.dbo.Orders"), ms("Shop.dbo.Customers"), ms("Test.dbo.Orders"))...)
	// NOT IN puts the two orders equal as well, which is said too
	assert.ElementsMatch(t, []string{"Shop.dbo.Customers(id) = Shop.dbo.Orders(customer_id): the view dbo.v", "Shop.dbo.Orders(id) = Test.dbo.Orders(id): the view dbo.v"}, w.seen())
}
