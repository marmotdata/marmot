package runs

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Written from the plan by someone who did not build it. What must hold: SQL is only ever taken off by a run that read the SQL of the views beside it, and only a change from one known text to another is told of.

type sqlTester struct {
	pool   *pgxpool.Pool
	svc    Service
	assets asset.Service
	news   *sqlHeard
	owner  string
}

func newSQLTester(t *testing.T) *sqlTester {
	t.Helper()
	e := &sqlTester{pool: pgtest.TempDB(t), owner: "schedule:1"}
	e.svc, e.assets, e.news = runsOn(e.pool)
	return e
}

// seen is a view as a plugin sends it.
type seen struct {
	sql  string
	rows int
}

type source map[string]map[string]seen // by database and view

func (s source) with(database, view string, now seen) source {
	out := maps.Clone(s)
	out[database] = maps.Clone(s[database])
	out[database][view] = now
	return out
}

// sent is the run that finds a source, with the MRNs in a zone when one is given.
func (s source) sent(zone string) oneRun {
	at := func(m string) string {
		if zone == "" {
			return m
		}
		return inZone(m, zone)
	}
	r := oneRun{Pipeline: "lab", Owner: "schedule:1", End: plugin.StatusCompleted}
	for _, d := range slices.Sorted(maps.Keys(s)) {
		database := lab("database", d)
		in := at(*database.MRN)
		database.MRN = &in
		r.Assets = append(r.Assets, database)
		for _, v := range slices.Sorted(maps.Keys(s[d])) {
			a := lab("view", v)
			m := at(*a.MRN)
			a.MRN, a.Metadata = &m, map[string]interface{}{"rows": s[d][v].rows}
			if sql := s[d][v].sql; sql != "" {
				language := "sql"
				a.Query, a.QueryLanguage = &sql, &language
			}
			r.Assets = append(r.Assets, a)
			r.Edges = append(r.Edges, edge("CONTAINS", in, m))
		}
	}
	return r
}

func (e *sqlTester) make(t *testing.T, r oneRun) runOutcome {
	t.Helper()
	out, _, err := makeRun(context.Background(), e.svc, e.news, r)
	require.NoError(t, err)
	return out
}

func (e *sqlTester) run(t *testing.T, s source, parts ...NotReadInput) runOutcome {
	t.Helper()
	r := s.sent("")
	r.Owner, r.Parts = e.owner, parts
	return e.make(t, r)
}

func (e *sqlTester) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	_, err := e.pool.Exec(context.Background(), statement, args...)
	require.NoError(t, err)
}

func (e *sqlTester) upgraded(t *testing.T) {
	t.Helper()
	e.exec(t, `UPDATE run_checkpoints SET source_fields = source_fields[1:1]`)
}

func (e *sqlTester) view(t *testing.T, name string) *asset.Asset {
	t.Helper()
	a, err := e.assets.GetByMRN(context.Background(), viewMRN(name))
	require.NoError(t, err)
	return a
}

func (e *sqlTester) shown(t *testing.T, name string) string {
	t.Helper()
	if q := e.view(t, name).Query; q != nil {
		return *q
	}
	return ""
}

// recorded is the SQL each writer has on record for a view.
func (e *sqlTester) recorded(t *testing.T, name string) map[string]string {
	t.Helper()
	list, err := e.assets.Contributions(context.Background(), e.view(t, name).ID)
	require.NoError(t, err)
	out := map[string]string{}
	for _, c := range list {
		if c.Fields.Query != nil {
			out[c.Writer] = *c.Fields.Query
		}
	}
	return out
}

// toldOfSQL lists the assets whose SQL somebody was told of.
func toldOfSQL(told []sqlToldOf) []string {
	out := []string{}
	for _, h := range told {
		if slices.Contains(h.Fields, asset.FieldQuery) || slices.Contains(h.Fields, asset.FieldQueryLanguage) {
			out = append(out, h.Name)
		}
	}
	return out
}

func (e *sqlTester) says(t *testing.T, writer, role, view, sql string) {
	t.Helper()
	language := "sql"
	_, err := e.assets.Contribute(context.Background(), e.view(t, view).ID, writer, role, asset.ContributionFields{Query: &sql, QueryLanguage: &language}, true)
	require.NoError(t, err)
}

func twoDatabases() source {
	return source{"shop": {"a": {"select 1", 1}, "b": {"select 2", 1}}, "crm": {"c": {"select 3", 1}, "d": {"select 4", 1}}}
}

// shopUnread is the same source while the SQL of the shop's views can't be read; their row counts change as they do in every run.
func shopUnread(rows int) source {
	return source{"shop": {"a": {"", rows}, "b": {"", rows}}, "crm": twoDatabases()["crm"]}
}

func withoutSQL(s source) source {
	out := source{}
	for d, views := range s {
		out[d] = map[string]seen{}
		for v, was := range views {
			out[d][v] = seen{"", was.rows}
		}
	}
	return out
}

// A run stores what it reads before it ends, so when it fails afterwards the next one compares with the run before, which knew of no SQL. That says nothing about what is on record.
func TestSQLTester_AnUnreadRunAfterAFailedOneKeepsIt(t *testing.T) {
	t.Parallel()
	for name, rows := range map[string]int{"nothing else changed": 1, "a row count changed": 2} {
		t.Run(name, func(t *testing.T) {
			e := newSQLTester(t)
			e.run(t, withoutSQL(twoDatabases()))
			failed := twoDatabases().sent("")
			failed.End = plugin.StatusFailed
			e.make(t, failed)
			require.Equal(t, "select 1", e.shown(t, "a"))

			out := e.run(t, shopUnread(rows))
			assert.Equal(t, "select 1", e.shown(t, "a"))
			assert.Empty(t, toldOfSQL(out.Agents))
		})
	}
}

// The source goes back to what it was before the failed run, which is what the next run compares with, while the failed run's text is on record.
func TestSQLTester_WhatAFailedRunStoredDoesNotStay(t *testing.T) {
	t.Parallel()
	for name, was := range map[string]string{"back to the text before": "select 1", "back to none": ""} {
		t.Run(name, func(t *testing.T) {
			e := newSQLTester(t)
			before := twoDatabases().with("shop", "a", seen{was, 1})
			e.run(t, before)
			failed := before.with("shop", "a", seen{"select 'tried'", 1}).sent("")
			failed.End = plugin.StatusFailed
			e.make(t, failed)
			require.Equal(t, "select 'tried'", e.shown(t, "a"))
			for range 3 {
				e.run(t, before)
			}
			assert.Equal(t, was, e.shown(t, "a"))
		})
	}
}

// Merging two assets of one pipeline leaves two checkpoints for one asset, and the one of the asset without SQL may be the one that counts.
func TestSQLTester_AnUnreadRunAfterAMergeKeepsIt(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	ctx := context.Background()
	was := twoDatabases().with("shop", "0-old", seen{"", 1}).with("shop", "z-old", seen{"", 1})
	e.run(t, was)
	for _, m := range [][2]string{{"0-old", "a"}, {"z-old", "b"}} {
		_, err := e.assets.Merge(ctx, e.view(t, m[0]).ID, e.view(t, m[1]).ID)
		require.NoError(t, err)
	}
	require.Equal(t, "select 1", e.shown(t, "a"))
	require.Equal(t, "select 2", e.shown(t, "b"))
	out := e.run(t, shopUnread(2))
	assert.Equal(t, "select 1", e.shown(t, "a"))
	assert.Equal(t, "select 2", e.shown(t, "b"))
	assert.Empty(t, toldOfSQL(out.Agents))
}

// A pipeline that had a zone for a while finds its assets under MRNs with the zone in them, which its own MRNs lead to. The links it sends name them the old way.
func TestSQLTester_AnUnreadDatabaseKeepsItAfterTheAssetsMoved(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	e.make(t, twoDatabases().sent("home"))
	e.run(t, twoDatabases())
	require.Contains(t, *e.view(t, "a").MRN, "@home", "the asset moved")
	require.Equal(t, "select 1", e.shown(t, "a"))

	e.run(t, shopUnread(1))
	assert.Equal(t, "select 1", e.shown(t, "a"))
	assert.Equal(t, "select 3", e.shown(t, "c"))
}

// Only the views moved, one in each database, as when each was merged into another asset.
func TestSQLTester_AnUnreadDatabaseKeepsItAfterSomeViewsMoved(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	for _, v := range []string{"a", "c"} {
		require.NoError(t, e.assets.MoveMRN(context.Background(), e.view(t, v).ID, viewMRN("new-"+v), "renamed"))
	}
	e.run(t, twoDatabases())
	e.run(t, shopUnread(1))
	assert.Equal(t, "select 1", e.shown(t, "a"))
	assert.Equal(t, "select 2", e.shown(t, "b"))
}

// The release before kept an asset's text when a run came without it, but not the writer's record of it, so the text of such an asset is on no record at all. With SQL_RELEASE_BINARY that release makes the two runs itself.
func onNoRecord(t *testing.T) *sqlTester {
	t.Helper()
	e := newSQLTester(t)
	if os.Getenv("SQL_RELEASE_BINARY") != "" {
		e.byOldRelease(t, twoDatabases().sent(""))
		e.byOldRelease(t, shopUnread(2).sent(""))
	} else {
		e.run(t, twoDatabases())
		e.run(t, twoDatabases().with("shop", "a", seen{"select 1", 2}).with("shop", "b", seen{"select 2", 2}))
		e.exec(t, `UPDATE asset_contributions SET fields = fields - 'query' - 'query_language' WHERE asset_id = $1`, e.view(t, "a").ID)
		e.upgraded(t)
	}
	require.Equal(t, "select 1", e.shown(t, "a"))
	require.Empty(t, e.recorded(t, "a"))
	return e
}

func TestSQLTester_TextOnNoRecordStaysWhileItIsUnread(t *testing.T) {
	t.Parallel()
	for name, rows := range map[string]int{"nothing else changed": 2, "a row count changed": 3} {
		t.Run(name, func(t *testing.T) {
			e := onNoRecord(t)
			out := e.run(t, shopUnread(rows))
			assert.Equal(t, "select 1", e.shown(t, "a"))
			assert.Empty(t, toldOfSQL(out.Agents))
		})
	}
}

func TestSQLTester_TextOnNoRecordStaysWhenAPersonAddsATag(t *testing.T) {
	t.Parallel()
	e := onNoRecord(t)
	*e.news = sqlHeard{}
	_, err := e.assets.Contribute(context.Background(), e.view(t, "a").ID, "api:user:1", asset.RoleManual, asset.ContributionFields{Tags: []string{"mine"}}, false)
	require.NoError(t, err)
	assert.Equal(t, "select 1", e.shown(t, "a"))
	assert.Empty(t, toldOfSQL(e.news.agents))
	assert.Empty(t, toldOfSQL(e.news.people))
}

// Taking the earlier owner's word off is what removes the text from the asset here, which must be as quiet as everything else.
func TestSQLTester_AnOwnersFirstRunIsSilentAboutSQL(t *testing.T) {
	t.Parallel()
	for name, owners := range map[string][2]string{"runs had no owner": {"", "user:1"}, "a zone is new": {"user:1", "user:1/home"}, "a schedule after none": {"", "schedule:2"}} {
		for what, now := range map[string]source{
			"the same": twoDatabases(),
			"other":    twoDatabases().with("shop", "a", seen{"select 100", 2}),
			"gone":     twoDatabases().with("shop", "a", seen{"", 2}),
			"unread":   shopUnread(2),
		} {
			for upgrade, first := range map[string]bool{"first after the upgrade": true, "later": false} {
				if what == "other" && !first {
					continue // known to known is told of
				}
				t.Run(name+"/"+what+"/"+upgrade, func(t *testing.T) {
					t.Parallel()
					e := newSQLTester(t)
					zone := ""
					first1 := twoDatabases().sent("")
					first1.Owner = owners[0]
					_, _, err := makeRun(context.Background(), e.svc, e.news, first1)
					require.NoError(t, err)
					if first {
						e.upgraded(t)
					}
					if strings.HasSuffix(owners[1], "/home") {
						zone = "home"
					}
					r := now.sent(zone)
					r.Owner = owners[1]
					out := e.make(t, r)
					assert.Empty(t, toldOfSQL(out.Agents))
					assert.Empty(t, toldOfSQL(out.People))
					want := now["shop"]["a"].sql
					if what == "unread" {
						want = "select 1"
					}
					assert.Equal(t, want, e.shown(t, "a"))
				})
			}
		}
	}
}

// Two pipelines read the same views and only the second one has read the newest text. A run of the first that can't read it must not put its older text back.
func TestSQLTester_AnUnreadRunDoesNotPutItsOlderTextBack(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	second := twoDatabases().with("shop", "a", seen{"select 100", 1}).sent("")
	second.Pipeline, second.Owner = "second", "schedule:2"
	e.make(t, second)
	require.Equal(t, "select 100", e.shown(t, "a"))

	out := e.run(t, shopUnread(2))
	assert.Equal(t, "select 100", e.shown(t, "a"))
	assert.Empty(t, toldOfSQL(out.Agents))
}

// SQL that others gave an asset is none of a pipeline's business.
func TestSQLTester_OthersSQLStays(t *testing.T) {
	t.Parallel()
	writers := map[string][2]string{
		"OpenLineage":       {"openlineage", asset.RoleReference},
		"OpenLineage's job": {"openlineage", asset.RoleNative},
		"a person":          {"api:user:1", asset.RoleManual},
		"a service account": {"api:service_account:1", asset.RoleManual},
		"before writers":    {"legacy", asset.RoleManual},
		"a community one":   {"run:p/alice:foo#schedule:9", asset.RoleCommunity},
	}
	for name, w := range writers {
		for how, upgraded := range map[string]bool{"first after the upgrade": true, "later": false} {
			t.Run(name+"/"+how, func(t *testing.T) {
				t.Parallel()
				e := newSQLTester(t)
				before := twoDatabases().with("shop", "a", seen{"", 1})
				e.run(t, before)
				e.says(t, w[0], w[1], "a", "select 'theirs'")
				if upgraded {
					e.upgraded(t)
				}
				for i, s := range []source{before, shopUnread(1), shopUnread(3), before.with("shop", "a", seen{"", 4})} {
					out := e.run(t, s)
					assert.Equal(t, "select 'theirs'", e.shown(t, "a"), i)
					assert.Equal(t, map[string]string{w[0]: "select 'theirs'"}, e.recorded(t, "a"), i)
					assert.Empty(t, toldOfSQL(out.Agents), i)
				}
				e.owner = "schedule:2"
				e.run(t, before)
				assert.Equal(t, "select 'theirs'", e.shown(t, "a"), "another owner")
			})
		}
	}
}

// Several writers describe the asset, and which text shows must change without a word in the first run.
func TestSQLTester_TheFirstRunIsSilentWithSeveralWriters(t *testing.T) {
	t.Parallel()
	for name, w := range map[string][2]string{"above": {"api:user:1", asset.RoleManual}, "beside": {"run:other/proxmox#schedule:9", asset.RoleNative}, "below": {"openlineage", asset.RoleReference}} {
		for what, now := range map[string]seen{"same": {"select 1", 1}, "same, more rows": {"select 1", 2}, "other": {"select 9", 1}, "other, more rows": {"select 9", 2}, "gone, more rows": {"", 2}} {
			t.Run(name+"/"+what, func(t *testing.T) {
				e := newSQLTester(t)
				e.run(t, twoDatabases())
				e.says(t, w[0], w[1], "a", "select 'theirs'")
				e.upgraded(t)
				before := e.view(t, "a").UpdatedAt
				out := e.run(t, twoDatabases().with("shop", "a", now))
				assert.Empty(t, toldOfSQL(out.Agents))
				assert.Empty(t, out.People)
				status := StatusUnchanged
				if now.rows != 1 {
					status = StatusUpdated
				} else {
					assert.Equal(t, before, e.view(t, "a").UpdatedAt)
				}
				assert.Equal(t, status, out.Status["a"])
				recorded := e.recorded(t, "a")
				assert.Equal(t, "select 'theirs'", recorded[w[0]])
				assert.Equal(t, now.sql, recorded["run:lab/proxmox#schedule:1"])
				// Of two pipelines the one whose words changed last is believed. A run that finds the text it had on record brings nothing new, also the first after an upgrade, so it does not take the asset back from the other.
				if name == "above" || now.sql == "" || name == "beside" && now.sql == "select 1" {
					assert.Equal(t, "select 'theirs'", e.shown(t, "a"))
				} else {
					assert.Equal(t, now.sql, e.shown(t, "a"))
				}
			})
		}
	}
}

// Attach-only assets have no SQL of their own to send and must leave that of the table's own pipeline alone.
func TestSQLTester_AttachOnlyLeavesItAlone(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	contract := func(rows int) oneRun {
		a := lab("view", "a")
		a.AttachOnly, a.Metadata, a.Tags = true, map[string]interface{}{"contract": rows}, []string{"contract"}
		return oneRun{Pipeline: "contracts", Owner: "schedule:7", End: plugin.StatusCompleted, Assets: []CreateAssetInput{a}}
	}
	for i := range 4 {
		if i == 2 {
			e.upgraded(t)
		}
		out := e.make(t, contract(i/2))
		assert.Equal(t, "select 1", e.shown(t, "a"))
		assert.Empty(t, toldOfSQL(out.Agents))
	}
	assert.Equal(t, "select 1", e.shown(t, "a"))
	e.make(t, oneRun{Pipeline: "contracts", Owner: "schedule:7", End: plugin.StatusCompleted, Assets: []CreateAssetInput{lab("database", "other")}})
	assert.Equal(t, "select 1", e.shown(t, "a"), "after the contract went")
}

// What an asset's own type and container say decides, not the rest of the run.
func TestSQLTester_WhatCountsAsUnread(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	r := shopUnread(1).sent("")
	// A materialised view of the same database came with SQL, and so did a view of a database inside no one.
	q, language := "select 'm'", "sql"
	m := lab("materialized-view", "m")
	m.Query, m.QueryLanguage = &q, &language
	loose := lab("view", "loose")
	loose.Query, loose.QueryLanguage = &q, &language
	r.Assets = append(r.Assets, m, loose)
	r.Edges = append(r.Edges, edge("CONTAINS", sqlDatabase("shop"), *m.MRN), edge("DEPENDS_ON", sqlDatabase("shop"), *loose.MRN))
	e.make(t, r)
	assert.Equal(t, "select 1", e.shown(t, "a"))
	assert.Equal(t, "select 2", e.shown(t, "b"))

	// The run finds that a has none while b has.
	e.run(t, twoDatabases().with("shop", "a", seen{"", 1}))
	assert.Empty(t, e.shown(t, "a"))
	assert.Equal(t, "select 2", e.shown(t, "b"))
}

// Unread parts and empty runs carry what is known of the SQL along, however long they last.
func TestSQLTester_UnreadPartsAndEmptyRunsBetween(t *testing.T) {
	t.Parallel()
	part := NotReadInput{Under: sqlDatabase("shop"), Reason: "The database shop is off."}
	crm := source{"crm": twoDatabases()["crm"]}
	for name, between := range map[string]func(*testing.T, *sqlTester){
		"unread part": func(t *testing.T, e *sqlTester) { e.run(t, crm, part) },
		"empty run":   func(t *testing.T, e *sqlTester) { e.run(t, source{}) },
		"empty database": func(t *testing.T, e *sqlTester) {
			r := source{"shop": {}, "crm": twoDatabases()["crm"]}.sent("")
			r.Unsure = true
			e.make(t, r)
		},
		"failed run": func(t *testing.T, e *sqlTester) {
			r := shopUnread(5).sent("")
			r.End = plugin.StatusFailed
			e.make(t, r)
		},
		"unread part, then its views": func(t *testing.T, e *sqlTester) { e.run(t, crm, part); e.run(t, shopUnread(2)) },
	} {
		for how, upgraded := range map[string]bool{"first after the upgrade": true, "later": false} {
			t.Run(name+"/"+how, func(t *testing.T) {
				e := newSQLTester(t)
				e.run(t, twoDatabases())
				if upgraded {
					e.upgraded(t)
				}
				for range 2 {
					between(t, e)
					assert.Equal(t, "select 1", e.shown(t, "a"))
				}
				out := e.run(t, twoDatabases().with("shop", "a", seen{"select 10", 1}))
				assert.Equal(t, "select 10", e.shown(t, "a"))
				told := toldOfSQL(out.Agents)
				if !upgraded {
					assert.Equal(t, []string{"a"}, told)
				} else {
					assert.Empty(t, told, "no run since the upgrade read the shop's SQL")
				}
				assert.Empty(t, toldOfSQL(e.run(t, twoDatabases().with("shop", "a", seen{"select 10", 1})).Agents), "told once")
			})
		}
	}
}

// A database that refuses a write must not make the run forget or lose anything, and the next run catches up.
func TestSQLTester_AWriteThatFails(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"assets", "asset_contributions"} {
		for what, now := range map[string]seen{"changed": {"select 10", 1}, "gone": {"", 1}, "changed, more rows": {"select 10", 2}} {
			for how, upgraded := range map[string]bool{"first after the upgrade": true, "later": false} {
				t.Run(table+"/"+what+"/"+how, func(t *testing.T) {
					t.Parallel()
					e := newSQLTester(t)
					e.run(t, twoDatabases())
					if upgraded {
						e.upgraded(t)
					}
					id, column := e.view(t, "a").ID, "id"
					if table == "asset_contributions" {
						column = "asset_id"
					}
					e.exec(t, fmt.Sprintf(`CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.%s = '%s' THEN RAISE EXCEPTION 'refused'; END IF; RETURN NEW; END $$`, column, id))
					e.exec(t, `CREATE TRIGGER refuse BEFORE UPDATE ON `+table+` FOR EACH ROW EXECUTE FUNCTION refuse()`)
					s := twoDatabases().with("shop", "a", now)
					out := e.run(t, s)
					assert.Equal(t, StatusFailed, out.Status["a"])
					assert.Equal(t, StatusUnchanged, out.Status["b"])
					assert.Equal(t, "select 1", e.shown(t, "a"))
					e.exec(t, `DROP TRIGGER refuse ON `+table)
					e.run(t, s)
					assert.Equal(t, now.sql, e.shown(t, "a"))
					assert.Empty(t, toldOfSQL(e.run(t, s).Agents))
					assert.Equal(t, "select 2", e.shown(t, "b"))
				})
			}
		}
	}
}

// When a pipeline stops, only its own text goes.
func TestSQLTester_WithdrawalsAndMerges(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	ctx := context.Background()
	e.run(t, twoDatabases())
	e.says(t, "openlineage", asset.RoleReference, "a", "select 'theirs'")
	other := oneRun{Pipeline: "other", Owner: "schedule:9", End: plugin.StatusCompleted, Assets: []CreateAssetInput{lab("view", "a"), lab("view", "x")}}
	e.make(t, other)
	assert.Equal(t, "select 1", e.shown(t, "a"))
	s := twoDatabases()
	delete(s["shop"], "a")
	e.run(t, s)
	assert.Equal(t, "select 'theirs'", e.shown(t, "a"), "the reader that is left has none, OpenLineage has")

	_, err := e.assets.Merge(ctx, e.view(t, "b").ID, e.view(t, "x").ID)
	require.NoError(t, err)
	assert.Equal(t, "select 2", e.shown(t, "b"), "the text of the merged one comes along")
	e.run(t, s)
	assert.Equal(t, "select 2", e.shown(t, "b"))
}

// --- at the same time ---

// between lets something happen after an update was asked for and before it holds the asset, which is the last moment at which something can.
type between struct {
	*asset.PostgresRepository
	then func()
}

func (r *between) Hold(ctx context.Context, id string, do func(asset.Repository) error) error {
	if then := r.then; then != nil {
		r.then = nil
		then()
	}
	return r.PostgresRepository.Hold(ctx, id, do)
}

// Every run and every OpenLineage event that updates an asset writes its sources in an update of their own, which takes the SQL it read a moment before along. Nothing mends that later, as the run that stored the new text calls it unchanged from then on.
func TestSQLTester_AnotherWritersSourcesDoNotBringOldSQLBack(t *testing.T) {
	t.Parallel()
	for how, upgraded := range map[string]bool{"first after the upgrade": true, "later": false} {
		t.Run(how, func(t *testing.T) {
			e := newSQLTester(t)
			e.run(t, twoDatabases())
			if upgraded {
				e.upgraded(t)
			}
			now := twoDatabases().with("shop", "a", seen{"select 100", 1})
			repo := &between{PostgresRepository: asset.NewPostgresRepository(e.pool, recorderStub{})}
			repo.then = func() { e.run(t, now) }
			_, err := asset.NewService(repo).Update(context.Background(), e.view(t, "a").ID, asset.UpdateInput{Sources: []asset.AssetSource{{Name: "other"}}, SkipNotification: true})
			require.NoError(t, err)
			for range 3 {
				e.run(t, now)
			}
			assert.Equal(t, "select 100", e.recorded(t, "a")["run:lab/proxmox#schedule:1"])
			assert.Equal(t, "select 100", e.shown(t, "a"))
		})
	}
}

// The same with whole runs and no help: two pipelines read the same views while one stores new SQL.
func TestSQLTester_RunsAtTheSameTime(t *testing.T) {
	t.Parallel()
	for name, sources := range map[string][]asset.AssetSource{"without sources": nil, "with sources": {{Name: "Proxmox"}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newSQLTester(t)
			ctx := context.Background()
			big := func(sql string, rows int) source {
				s := source{"shop": {}}
				for i := range 150 {
					s["shop"][fmt.Sprintf("v%d", i)] = seen{sql, rows}
				}
				return s
			}
			with := func(s source, pipeline string) oneRun {
				r := s.sent("")
				r.Pipeline, r.Owner = pipeline, "schedule:"+pipeline
				for i := range r.Assets {
					r.Assets[i].Sources = sources
				}
				return r
			}
			e.make(t, with(big("select 'one'", 0), "one"))
			e.make(t, with(big("", 0), "two"))
			for round := range 4 {
				e.upgraded(t)
				text := fmt.Sprintf("select 'one %d'", round)
				var wait sync.WaitGroup
				for _, r := range []oneRun{with(big(text, 0), "one"), with(big("", round+1), "two")} {
					wait.Go(func() {
						svc, _, news := runsOn(e.pool)
						_, _, err := makeRun(ctx, svc, news, r)
						assert.NoError(t, err)
					})
				}
				wait.Wait()
				behind := 0
				for i := range 150 {
					if e.shown(t, fmt.Sprintf("v%d", i)) != text {
						behind++
					}
				}
				assert.Zero(t, behind, "round %d: views that show another text than the only one on record", round)
			}
		})
	}
}

// StoreSQL beside tags, OpenLineage and another pipeline on one asset: nothing on record is lost and the asset is the merge of it.
func TestSQLTester_WritersOfOneAssetAtTheSameTime(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	ctx := context.Background()
	e.run(t, twoDatabases())
	id, language := e.view(t, "a").ID, "sql"
	const rounds = 60
	var wait sync.WaitGroup
	each := func(do func(i int) error) {
		wait.Go(func() {
			for i := range rounds {
				assert.NoError(t, do(i))
			}
		})
	}
	e.says(t, "run:two/proxmox#schedule:2", asset.RoleNative, "a", "x")
	each(func(i int) error {
		q := fmt.Sprintf("select 'mine %d'", i)
		_, err := e.assets.StoreSQL(ctx, id, "run:lab/proxmox#schedule:1", &q, &language)
		return err
	})
	each(func(i int) error {
		var q *string
		if i%2 == 0 {
			s := fmt.Sprintf("select 'two %d'", i)
			q = &s
		}
		_, err := e.assets.StoreSQL(ctx, id, "run:two/proxmox#schedule:2", q, q)
		return err
	})
	each(func(i int) error {
		q := fmt.Sprintf("select 'ol %d'", i)
		_, err := e.assets.Contribute(ctx, id, "openlineage", asset.RoleReference, asset.ContributionFields{Query: &q, Metadata: map[string]interface{}{"ol": i}}, true)
		return err
	})
	each(func(i int) error {
		_, err := e.assets.Contribute(ctx, id, "api:user:1", asset.RoleManual, asset.ContributionFields{Tags: []string{"mine", fmt.Sprintf("t%d", i)}}, true)
		return err
	})
	wait.Wait()

	list, err := e.assets.Contributions(ctx, id)
	require.NoError(t, err)
	got := e.recorded(t, "a")
	last := rounds - 1
	assert.Equal(t, map[string]string{"run:lab/proxmox#schedule:1": fmt.Sprintf("select 'mine %d'", last), "openlineage": fmt.Sprintf("select 'ol %d'", last)}, got)
	merged, a := asset.MergeContributions(list), e.view(t, "a")
	assert.Equal(t, *merged.Query, *a.Query)
	assert.Contains(t, a.Tags, "mine")
	assert.InDelta(t, last, a.Metadata["ol"], 0)
}

// Taking a pipeline's SQL off beside a person who writes some.
func TestSQLTester_APersonWritesSQLWhileARunTakesItsOwnOff(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	ctx := context.Background()
	all := source{"shop": {"keeps": {"select 0", 1}}}
	for i := range 60 {
		all["shop"][fmt.Sprintf("v%d", i)] = seen{"select 1", 1}
	}
	e.run(t, all)
	gone := source{"shop": {"keeps": {"select 0", 1}}}
	for i := range 60 {
		gone["shop"][fmt.Sprintf("v%d", i)] = seen{"", 1}
	}
	var wait sync.WaitGroup
	wait.Go(func() {
		svc, _, news := runsOn(e.pool)
		r := gone.sent("")
		r.Owner = e.owner
		_, _, err := makeRun(ctx, svc, news, r)
		assert.NoError(t, err)
	})
	wait.Go(func() {
		for i := range 60 {
			q := fmt.Sprintf("select 'person %d'", i)
			a, err := e.assets.GetByMRN(ctx, viewMRN(fmt.Sprintf("v%d", i)))
			if assert.NoError(t, err) {
				_, err = e.assets.Contribute(ctx, a.ID, "api:service_account:1", asset.RoleManual, asset.ContributionFields{Query: &q}, true)
				assert.NoError(t, err)
			}
		}
	})
	wait.Wait()
	for i := range 60 {
		v := fmt.Sprintf("v%d", i)
		assert.Equal(t, fmt.Sprintf("select 'person %d'", i), e.shown(t, v), v)
	}
}
