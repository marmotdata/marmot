package asset

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// These tests are by someone who did not build said.go. Each held a fault at 2d2d26e7e.

// Short descriptions are ordinary in dbt projects and in database comments. "Service", "external", "exchange", "project" and "index" are words of business as well as of databases, and beside the table's own name each of these says something the name alone does not.
func TestAShortSentenceAPersonWroteIsNotTakenForAMadeUpOne(t *testing.T) {
	now := time.Now()
	for _, c := range []struct{ name, said string }{
		{"rates", "Exchange rates"}, {"orders", "Service orders"}, {"partners", "External partners"}, {"accounts", "Service accounts"}, {"stock", "Stock index"}, {"costs", "Project costs"},
		{"orders", "Orders for project Apollo"}, {"customers", "Customers in cluster north"}, {"orders", "View of legacy_erp.orders"}, {"orders", "Deprecated.Use.the.orders table"},
		{"client", "Service client"}, {"kunden", "Service Kunden"},
	} {
		madeUp := "PostgreSQL table marts." + c.name + " in database shop"
		from := func(writer, role, said string) Contribution {
			return Contribution{Writer: writer, Role: role, FirstSeen: now, LastSeenAt: now, Fields: ContributionFields{Name: &c.name, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &said}}
		}
		assert.Equal(t, c.said, *MergeContributions([]Contribution{from("pg", RoleNative, madeUp), from("dbt", RoleFederated, c.said)}).Description)
	}
}

// PostgreSQL allows a space in the name of a schema or database, and its plugin puts it in the sentence as it is.
func TestAMadeUpSentenceWithASpaceInTheSchemaOrDatabaseIsMadeUp(t *testing.T) {
	name := "leads"
	for _, said := range []string{"PostgreSQL table My Schema.leads in database shop", "PostgreSQL table marts.leads in database my shop"} {
		assert.True(t, isMadeUp(ContributionFields{Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &said}), said)
	}
}

// MySQL's information_schema gives every view the comment "VIEW", and the MySQL plugin passes it on.
func TestTheCommentMySQLGivesEveryViewIsNoDescription(t *testing.T) {
	name, now := "open_orders", time.Now()
	madeUp, docs := "MySQL view shop.open_orders in database shop", "Orders that are not shipped yet"
	view := Contribution{Writer: "mysql", Role: RoleNative, FirstSeen: now, LastSeenAt: now, Fields: ContributionFields{Name: &name, Type: "View", Providers: []string{"MySQL"}, Description: &madeUp, Metadata: map[string]interface{}{"comment": "VIEW"}}}
	assert.Equal(t, madeUp, *MergeContributions([]Contribution{view}).Description)
	dbt := Contribution{Writer: "dbt", Role: RoleFederated, FirstSeen: now, LastSeenAt: now, Fields: ContributionFields{Name: &name, Type: "View", Providers: []string{"MySQL"}, Description: &docs}}
	assert.Equal(t, docs, *MergeContributions([]Contribution{view, dbt}).Description)
}
