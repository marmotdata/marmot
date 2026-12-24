package asset

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestASentenceThatOnlyRepeatsTheAssetIsMadeUp(t *testing.T) {
	for _, c := range []struct{ name, kind, provider, said string }{
		{"orders", "Table", "PostgreSQL", "PostgreSQL table marts.orders in database shop"},
		{"orders", "View", "PostgreSQL", "PostgreSQL materialized view marts.orders in database my-shop"},
		{"orders", "Table", "PostgreSQL", "TimescaleDB hypertable marts.orders in database shop"},
		{"orders", "Table", "MySQL", "MySQL table shop.orders in database shop"},
		{"events", "Table", "BigQuery", "BigQuery external table raw.events in project acme-prod"},
		{"users", "Collection", "MongoDB", "MongoDB collection app.users"},
		{"logs-app", "Index", "Elasticsearch", "Elasticsearch data stream logs-app in cluster es.main"},
		{"petstore", "Service", "OpenAPI", "OpenAPI service: petstore"},
		{"orders/new", "Queue", "RabbitMQ", "AMQP queue for channel orders/new"},
	} {
		if c.provider == "RabbitMQ" {
			c.provider = "AMQP"
		}
		assert.True(t, isMadeUp(ContributionFields{Name: &c.name, Type: c.kind, Providers: []string{c.provider}, Description: &c.said}), c.said)
	}
	name := "orders"
	for _, said := range []string{
		"One row per order", "Orders", "Table of refunds", "PostgreSQL table marts.orders in database shop, one row per order",
		"PostgreSQL table of the finance team in database shop", "Deprecated table orders", "Orders in database shop that finance closes each month",
	} {
		assert.False(t, isMadeUp(ContributionFields{Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &said}), said)
	}
}

func TestWhatSomeoneWroteWinsOverWhatASourceMadeUp(t *testing.T) {
	name, now := "orders", time.Now()
	from := func(writer, role, said string, first time.Time) Contribution {
		return Contribution{Writer: writer, Role: role, FirstSeen: first, LastSeenAt: now, Fields: ContributionFields{Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &said}}
	}
	madeUp := from("pg", RoleNative, "PostgreSQL table marts.orders in database shop", now.Add(-time.Hour))
	docs := from("dbt", RoleNative, "One row per order", now)
	assert.Equal(t, "One row per order", *MergeContributions([]Contribution{madeUp, docs}).Description)
	assert.Equal(t, "One row per order", *MergeContributions([]Contribution{madeUp, from("om", RoleFederated, "One row per order", now)}).Description)
	assert.Equal(t, *madeUp.Fields.Description, *MergeContributions([]Contribution{madeUp}).Description)
	commented := madeUp
	commented.Fields.Metadata = map[string]interface{}{"comment": "Closed each night"}
	assert.Equal(t, "Closed each night", *MergeContributions([]Contribution{commented}).Description)
	assert.Equal(t, "One row per order", *MergeContributions([]Contribution{commented, from("ol", RoleReference, "x", now), from("early", RoleNative, "One row per order", now.Add(-2*time.Hour))}).Description)
	comment := from("pg", RoleNative, "Written in the database", now.Add(-time.Hour))
	assert.Equal(t, "Written in the database", *MergeContributions([]Contribution{docs, comment}).Description)
	assert.Equal(t, "By hand", *MergeContributions([]Contribution{docs, comment, from("ui", RoleManual, "By hand", now)}).Description)
}

func TestTheFirstSourceKeepsItsWordUntilItIsSilent(t *testing.T) {
	now := time.Now()
	a, b := "a", "b"
	first := Contribution{Writer: "z", Role: RoleNative, FirstSeen: now.Add(-90 * 24 * time.Hour), LastSeenAt: now.Add(-24 * time.Hour), Fields: ContributionFields{Description: &a}}
	second := Contribution{Writer: "y", Role: RoleNative, FirstSeen: now.Add(-60 * 24 * time.Hour), LastSeenAt: now, Fields: ContributionFields{Description: &b}}
	assert.Equal(t, a, *MergeContributions([]Contribution{second, first}).Description)
	first.LastSeenAt = now.Add(-31 * 24 * time.Hour)
	assert.Equal(t, b, *MergeContributions([]Contribution{first, second}).Description, "a pipeline that was renamed must not hold the old words for ever")
}

func TestOnlyTheDayOfATestIsLeftOut(t *testing.T) {
	facts := func(day, column string) map[string]interface{} {
		return map[string]interface{}{"tested": "x", "unique_keys": []interface{}{map[string]interface{}{"columns": []interface{}{column}, "tested": day}, "other"}}
	}
	said := facts("2026-12-20", "id")
	bare, dated := WithoutTestDays(said)
	assert.True(t, dated)
	assert.Equal(t, map[string]interface{}{"tested": "x", "unique_keys": []interface{}{map[string]interface{}{"columns": []interface{}{"id"}}, "other"}}, bare)
	assert.Equal(t, facts("2026-12-20", "id"), said, "what a run sent stays as it was")
	assert.True(t, onlyNewDays(said, facts("2026-12-21", "id")))
	assert.False(t, onlyNewDays(said, facts("2026-12-20", "key")))
}

func TestAnAssetTakesTheTypeItsMRNNames(t *testing.T) {
	view, loose := "mrn://asset/materialized-view/postgresql/wh.raw.v", "not an mrn"
	assert.True(t, isNowOfType(&Asset{MRN: &view, Type: "Table"}, "Materialized View"))
	assert.False(t, isNowOfType(&Asset{MRN: &view, Type: "Materialized View"}, "Table"))
	assert.False(t, isNowOfType(&Asset{MRN: &view, Type: "Table"}, "View"))
	assert.False(t, isNowOfType(&Asset{MRN: &view, Type: "Table"}, ""))
	assert.False(t, isNowOfType(&Asset{MRN: &loose, Type: "Table"}, "View"))
}

func TestACommentThatOnlyNamesTheKindIsNoDescription(t *testing.T) {
	name, madeUp := "active_customers", "MySQL view shop.active_customers in database shop"
	f := ContributionFields{Name: &name, Type: "View", Providers: []string{"MySQL"}, Description: &madeUp, Metadata: map[string]interface{}{"comment": "VIEW"}}
	said, sentence := describes(RoleNative, f)
	assert.Nil(t, said)
	assert.Equal(t, &madeUp, sentence)

	f.Metadata["comment"] = "Customers with an order this year"
	said, _ = describes(RoleNative, f)
	require.NotNil(t, said)
	assert.Equal(t, "Customers with an order this year", *said)
}
