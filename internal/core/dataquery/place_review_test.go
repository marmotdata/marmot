package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plugin reads its settings in any letter case and a number for a text, and what it was told to query it keeps to.
func TestADatabaseIsNamedHoweverTheSettingIsWritten(t *testing.T) {
	for _, plugin := range []string{"postgresql", "timescale"} {
		b := newServerBench(t, plugin)
		b.table("shop", "public", "orders")
		b.table("billing", "public", "invoices")
		configs := []map[string]any{{"Query_Database": b.real("{shop}")}, {"QUERY_DATABASE": b.real("{shop}")}, {"query_database": 2024.0}}
		if plugin == "timescale" {
			configs = append(configs, map[string]any{"Database": b.real("{shop}")}, map[string]any{"database": 2024.0})
		}
		for _, config := range configs {
			b.source.Config = config
			for _, statement := range []string{"SELECT v FROM invoices", "SELECT v FROM {billing}.public.invoices"} {
				_, err := b.ask(statement)
				require.Error(t, err, config)
				assert.NotContains(t, b.server.planned, b.real("{billing}"), config)
			}
		}
	}
}

func TestADatabaseThatTheSettingsLeaveOutIsNotReached(t *testing.T) {
	b := newServerBench(t, "timescale")
	b.table("shop", "public", "orders")
	b.table("billing", "public", "invoices")
	b.table("hr", "public", "salaries")
	b.source.Config["exclude_databases"] = []any{b.real("{hr}")}
	for _, statement := range []string{"SELECT v FROM salaries", "SELECT v FROM {hr}.public.salaries", "SELECT v FROM {hr}.public.others"} {
		_, err := b.ask(statement)
		require.Error(t, err)
		assert.NotContains(t, b.server.planned, b.real("{hr}"), statement)
	}
	tables, err := b.service().ListSourceTables(t.Context(), fakePrincipal{admin: true}, "server", "", 10)
	require.NoError(t, err)
	assert.Len(t, tables, 2, "nor is it listed")
}

// Where a table is says the source's own pipeline alone, for as long as it sends the table.
func TestNobodyElsePlacesATable(t *testing.T) {
	b := newServerBench(t, "postgresql")
	b.table("shop", "public", "customers")
	b.table("billing", "public", "invoices")
	b.only("hr", "public", "customers")
	b.only("hr", "public", "salaries")
	at := b.real(`{"database": "{hr}", "schema": "public", "table_name": "customers"}`)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := b.catalog.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	unreached := func() {
		t.Helper()
		for _, statement := range []string{"SELECT v FROM salaries", "SELECT v FROM {hr}.public.salaries", "SELECT v FROM {hr}.public.customers"} {
			_, err := b.ask(statement)
			require.Error(t, err, statement)
			assert.NotContains(t, b.server.planned, b.real("{hr}"), statement)
		}
		res, err := b.ask("SELECT v FROM customers")
		require.NoError(t, err)
		assert.Equal(t, "shop", res.Rows[0][0])
	}

	exec(`UPDATE assets SET metadata = $1, sources = jsonb_build_array(jsonb_build_object('name', 'PostgreSQL', 'properties', $1::jsonb)) WHERE name = 'customers'`, at)
	exec(`INSERT INTO asset_contributions (asset_id, writer, role, fields) SELECT id, w, 'manual', jsonb_build_object('metadata', $1::jsonb) FROM assets, unnest(ARRAY['api:user:somebody', 'run:other']) w WHERE name = 'customers'`, at)
	unreached()

	b.table("hr", "public", "leavers")
	res, err := b.ask("SELECT v FROM {hr}.public.salaries")
	require.NoError(t, err)
	assert.Equal(t, "hr", res.Rows[0][0])
	exec(`DELETE FROM asset_contributions WHERE asset_id IN (SELECT id FROM assets WHERE name = 'leavers')`)
	unreached()
	_, err = b.ask("SELECT v FROM leavers")
	require.Error(t, err, "the pipeline sends it no more")
}

// The usual database may have a table that no run has read or that the pipeline's filter leaves out.
func TestANameAloneGoesOnMeaningTheTableItMeant(t *testing.T) {
	b := newServerBench(t, "postgresql")
	b.table("shop", "public", "people")
	b.only("postgres", "public", "people")
	for _, other := range []string{"billing", "hr"} {
		for statement, want := range map[string]string{"SELECT v FROM people": "postgres", "SELECT v FROM public.people": "postgres", "SELECT v FROM {shop}.public.people": "shop"} {
			res, err := b.ask(statement)
			require.NoError(t, err)
			assert.Equal(t, want, res.Rows[0][0], statement)
			assert.Equal(t, []string{b.real("{" + want + "}")}, b.server.ran, "it runs once")
		}
		// So far the catalog knew of one database
		b.table(other, "public", "invoices")
	}
	res, err := b.ask("SELECT v FROM people")
	require.NoError(t, err)
	assert.Equal(t, "postgres", res.Database)
	assert.Equal(t, b.real("people is also in {shop}. To read one there, write its database too, as in {shop}.public.people."), res.Elsewhere)
	res, err = b.ask("SELECT v FROM {shop}.public.people")
	require.NoError(t, err)
	assert.Empty(t, res.Elsewhere)
}

func TestAHiddenTableIsToldByNothing(t *testing.T) {
	b := newServerBench(t, "postgresql")
	b.table("shop", "public", "orders")
	b.table("shop", "public", "leaver")
	b.table("billing", "public", "invoices")
	look := func() (told []any) {
		t.Helper()
		hidden := []string{"postgres.public.orders", "{hr}.public.leavers"}
		for _, statement := range []string{"SELECT v FROM orders", "SELECT nothing FROM orders", "SELECT v FROM leavers"} {
			res, err := b.ask(statement, hidden...)
			told = append(told, err, b.server.planned, b.server.ran)
			if err == nil {
				told = append(told, res.Rows, res.Database, res.Elsewhere)
			}
		}
		tables, err := b.service(hidden...).ListSourceTables(t.Context(), fakePrincipal{admin: true}, "server", "leavers", 10)
		require.NoError(t, err)
		require.Len(t, tables, 1)
		return append(told, tables[0].Name)
	}
	before := look()
	b.table("postgres", "public", "orders")
	b.table("hr", "public", "leavers")
	assert.Equal(t, before, look(), "in what is said, and in how much is planned")
}

// A connection string drops the slash, and so would lead to the database of another name.
func TestADatabaseNamedWithASlashIsNotReached(t *testing.T) {
	assert.Equal(t, []string{"billing", `it's "odd"?host=x`}, reachable(nil, []string{"/shop", "//shop", `it's "odd"?host=x`, "billing", "", "rdsadmin"}))
}
