package asset

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheSentenceAPluginWritesForTheAssetIsMadeUp(t *testing.T) {
	type meta = map[string]interface{}
	for _, c := range []struct {
		name, kind, provider, said string
		metadata                   meta
	}{
		{"orders", "Table", "PostgreSQL", "PostgreSQL table marts.orders in database shop", meta{"schema": "marts", "table_name": "orders", "database": "shop"}},
		{"orders", "Table", "PostgreSQL", "PostgreSQL table marts.orders in database shop", nil},
		{"orders", "Table", "PostgreSQL", "TimescaleDB hypertable marts.orders in database shop", meta{"schema": "marts", "table_name": "orders", "database": "shop"}},
		{"orders", "Table", "MySQL", "MySQL table shop.orders in database shop", nil},
		{"add_tax(numeric)", "Function", "RisingWave", "RisingWave function shop.add_tax(numeric) in database dev", nil},
		{"events", "Table", "BigQuery", "BigQuery external table raw.events in project acme-prod", nil},
		{"users", "Collection", "MongoDB", "MongoDB collection app.users", nil},
		{"logs-app", "Data Stream", "Elasticsearch", "Elasticsearch data stream logs-app in cluster es.main", nil},
		{"petstore", "Service", "OpenAPI", "OpenAPI service: petstore", nil},
		{"orders/new", "Queue", "AMQP", "AMQP queue for channel ordersNew", meta{"channel_name": "ordersNew"}},
	} {
		assert.True(t, isMadeUp(ContributionFields{Name: &c.name, Type: c.kind, Providers: []string{c.provider}, Description: &c.said, Metadata: c.metadata}), c.said)
	}
	name := "orders"
	for _, said := range []string{
		"One row per order", "Orders", "Table of refunds", "PostgreSQL table marts.orders in database shop, one row per order", "PostgreSQL table marts.refunds in database shop",
		"PostgreSQL table of the finance team in database shop", "Deprecated table orders", "Orders in database shop that finance closes each month",
	} {
		assert.False(t, isMadeUp(ContributionFields{Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &said}), said)
	}
	other := "PostgreSQL table staging.orders in database shop"
	assert.False(t, isMadeUp(ContributionFields{Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &other, Metadata: meta{"schema": "marts"}}), "it is about another table")
}

func TestWhatSomeoneWroteWinsOverWhatASourceMadeUp(t *testing.T) {
	name, now := "orders", time.Now()
	from := func(writer, role, said string, changed time.Time) Contribution {
		return Contribution{Writer: writer, Role: role, ChangedAt: changed, LastSeenAt: now, Fields: ContributionFields{Name: &name, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &said}}
	}
	madeUp := from("pg", RoleNative, "PostgreSQL table marts.orders in database shop", now.Add(-time.Hour))
	docs := from("dbt", RoleNative, "One row per order", now)
	assert.Equal(t, "One row per order", *MergeContributions([]Contribution{madeUp, docs}).Description)
	assert.Equal(t, "One row per order", *MergeContributions([]Contribution{madeUp, from("om", RoleFederated, "One row per order", now)}).Description)
	assert.Equal(t, *madeUp.Fields.Description, *MergeContributions([]Contribution{madeUp}).Description)
	commented := madeUp
	commented.Fields.Metadata = map[string]interface{}{"comment": "Closed each night"}
	assert.Equal(t, "Closed each night", *MergeContributions([]Contribution{commented}).Description)
	assert.Equal(t, "One row per order", *MergeContributions([]Contribution{commented, from("ol", RoleReference, "x", now), from("later", RoleNative, "One row per order", now)}).Description)
	comment := from("pg", RoleNative, "Written in the database", now.Add(time.Hour))
	assert.Equal(t, "Written in the database", *MergeContributions([]Contribution{docs, comment}).Description)
	assert.Equal(t, "By hand", *MergeContributions([]Contribution{docs, comment, from("ui", RoleManual, "By hand", now)}).Description)
}

func TestTheSourceThatChangedItsWordsLastIsBelieved(t *testing.T) {
	now := time.Now()
	a, b := "a", "b"
	quiet := Contribution{Writer: "z", Role: RoleNative, ChangedAt: now.Add(-48 * time.Hour), LastSeenAt: now, Fields: ContributionFields{Description: &a}}
	changed := Contribution{Writer: "y", Role: RoleNative, ChangedAt: now.Add(-24 * time.Hour), LastSeenAt: now.Add(-time.Hour), Fields: ContributionFields{Description: &b}}
	assert.Equal(t, b, *MergeContributions([]Contribution{quiet, changed}).Description, "who ran last doesn't matter")
	assert.Equal(t, b, *MergeContributions([]Contribution{changed, quiet}).Description)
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
