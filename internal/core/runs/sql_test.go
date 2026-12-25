package runs

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// sqlNews notes what people and agents hear of.
type sqlNews struct{ people, agents []string }

func (o *sqlNews) OnAssetUpdated(_ context.Context, a *asset.Asset, _ string, _ []string) {
	o.people = append(o.people, *a.Name)
}
func (o *sqlNews) OnAssetDeleted(context.Context, *asset.Asset) {}
func (o *sqlNews) AssetCreated(context.Context, *asset.Asset)   {}
func (o *sqlNews) AssetUpdated(_ context.Context, a *asset.Asset, _ []string) {
	o.agents = append(o.agents, *a.Name)
}
func (o *sqlNews) AssetDeleted(context.Context, *asset.Asset) {}

type sqlEnv struct {
	*notReadEnv
	told *sqlNews
}

func newSQLEnv(t *testing.T) *sqlEnv {
	t.Helper()
	e := &sqlEnv{newNotReadEnv(t), &sqlNews{}}
	e.assets.SetNotificationObserver(e.told)
	e.assets.AddChangeObserver(e.told)
	return e
}

func sqlDatabase(name string) string { return labMRN("database", name) }

func viewMRN(name string) string { return labMRN("view", name) }

// views are the databases of a source and the views in them, each with its SQL or none.
func views(databases map[string]map[string]string) harvest {
	var h harvest
	for _, d := range slices.Sorted(maps.Keys(databases)) {
		h.assets = append(h.assets, lab("database", d))
		for _, v := range slices.Sorted(maps.Keys(databases[d])) {
			a := lab("view", v)
			if sql := databases[d][v]; sql != "" {
				language := "sql"
				a.Query, a.QueryLanguage = &sql, &language
			}
			h.assets = append(h.assets, a)
			h.edges = append(h.edges, edge("CONTAINS", sqlDatabase(d), viewMRN(v)))
		}
	}
	return h
}

func sqlShop(sql map[string]string) harvest { return views(map[string]map[string]string{"shop": sql}) }

func (e *sqlEnv) stored(t *testing.T, name string) *asset.Asset {
	t.Helper()
	found, err := e.assets.GetByMRNs(context.Background(), []string{viewMRN(name)})
	require.NoError(t, err)
	require.NotNil(t, found[viewMRN(name)])
	return found[viewMRN(name)]
}

func (e *sqlEnv) sql(t *testing.T, name string) string {
	t.Helper()
	a := e.stored(t, name)
	if a.Query == nil {
		assert.Nil(t, a.QueryLanguage, "a language without SQL")
		return ""
	}
	return *a.Query
}

// contributed is the SQL each writer has on record for a view.
func (e *sqlEnv) contributed(t *testing.T, name string) []string {
	t.Helper()
	contributions, err := e.assets.Contributions(context.Background(), e.stored(t, name).ID)
	require.NoError(t, err)
	var out []string
	for _, c := range contributions {
		if c.Fields.Query != nil {
			out = append(out, *c.Fields.Query)
		}
	}
	return out
}

func (e *sqlEnv) exec(t *testing.T, statement string) {
	t.Helper()
	_, err := e.pool.Exec(context.Background(), statement)
	require.NoError(t, err)
}

// asLastRelease leaves the checkpoints as the release before runs noted the SQL wrote them.
func (e *sqlEnv) asLastRelease(t *testing.T) {
	t.Helper()
	e.exec(t, `UPDATE run_checkpoints SET source_fields = source_fields[1:1]`)
}

// run gives the assets the run reports as anything but unchanged, and forgets what was told before it.
func (e *sqlEnv) run(t *testing.T, h harvest, parts ...NotReadInput) []string {
	t.Helper()
	*e.told = sqlNews{}
	reported := []string{}
	for _, a := range e.harvest(t, h, parts...).Assets {
		if a.Status != StatusUnchanged {
			reported = append(reported, a.Name+" "+a.Status)
		}
	}
	return reported
}

func (e *sqlEnv) silent(t *testing.T) {
	t.Helper()
	assert.Empty(t, e.told.people)
	assert.Empty(t, e.told.agents)
}

func TestSQL_TheFirstRunAfterAnUpgradeSaysNothing(t *testing.T) {
	t.Parallel()
	for name, now := range map[string]map[string]string{
		"the same SQL": {"a": "select 1", "b": "select 2"},
		"other SQL":    {"a": "select 10", "b": "select 20"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSQLEnv(t)
			e.run(t, sqlShop(map[string]string{"a": "select 1", "b": "select 2"}))
			e.asLastRelease(t)
			before := e.stored(t, "a").UpdatedAt

			assert.Empty(t, e.run(t, sqlShop(now)))
			e.silent(t)
			assert.Equal(t, before, e.stored(t, "a").UpdatedAt)
			assert.Equal(t, now["a"], e.sql(t, "a"))
			assert.Equal(t, []string{now["a"]}, e.contributed(t, "a"))

			assert.Equal(t, []string{"a updated"}, e.run(t, sqlShop(map[string]string{"a": "select 100", "b": now["b"]})))
			assert.Equal(t, []string{"a"}, e.told.agents)
			assert.Equal(t, "select 100", e.sql(t, "a"))
			assert.Empty(t, e.run(t, sqlShop(map[string]string{"a": "select 100", "b": now["b"]})))
			e.silent(t)
		})
	}
}

// A row count that changes with every run makes the asset updated, which must not carry the SQL along.
func TestSQL_TheFirstRunAfterAnUpgradeSaysNothingBesideOtherChanges(t *testing.T) {
	t.Parallel()
	e := newSQLEnv(t)
	counted := func(rows int, sql string) harvest {
		h := sqlShop(map[string]string{"a": sql})
		h.assets[1].Metadata = map[string]interface{}{"rows": rows}
		return h
	}
	e.run(t, counted(1, "select 1"))
	e.asLastRelease(t)
	assert.Equal(t, []string{"a updated"}, e.run(t, counted(2, "select 2")))
	e.silent(t)
	assert.Equal(t, "select 2", e.sql(t, "a"))
	e.run(t, counted(3, "select 3"))
	assert.Equal(t, []string{"a"}, e.told.agents)
}

func TestSQL_APluginThatStartsToSendItIsSilent(t *testing.T) {
	t.Parallel()
	for name, upgraded := range map[string]bool{"with the server": true, "after the server": false} {
		t.Run(name, func(t *testing.T) {
			e := newSQLEnv(t)
			e.run(t, sqlShop(map[string]string{"a": "", "b": ""}))
			if upgraded {
				e.asLastRelease(t)
			}
			assert.Empty(t, e.run(t, sqlShop(map[string]string{"a": "select 1", "b": "select 2"})))
			e.silent(t)
			assert.Equal(t, "select 1", e.sql(t, "a"))
		})
	}
}

func TestSQL_WhatTheSourceTookAwayGoes(t *testing.T) {
	t.Parallel()
	e := newSQLEnv(t)
	e.run(t, sqlShop(map[string]string{"a": "select 1", "b": "select 2"}))
	assert.Empty(t, e.run(t, sqlShop(map[string]string{"a": "", "b": "select 2"})))
	e.silent(t)
	assert.Empty(t, e.sql(t, "a"))
	assert.Empty(t, e.contributed(t, "a"))
	assert.Equal(t, "select 2", e.sql(t, "b"))
}

func TestSQL_ARunThatCouldNotReadTheViewsKeepsIt(t *testing.T) {
	t.Parallel()
	both := map[string]map[string]string{"shop": {"a": "select 1", "b": "select 2"}, "crm": {"c": "select 3"}}
	unread := map[string]map[string]string{"shop": {"a": "", "b": ""}, "crm": {"c": "select 3"}}
	for name, prepare := range map[string]func(*testing.T, *sqlEnv){
		"after a run of this release":     func(*testing.T, *sqlEnv) {},
		"in the first after the upgrade":  func(t *testing.T, e *sqlEnv) { e.asLastRelease(t) },
		"by an owner's first run":         func(_ *testing.T, e *sqlEnv) { e.owner = "user:1" },
		"by an owner's first run, zoned":  func(_ *testing.T, e *sqlEnv) { e.owner = "user:1/home" },
		"after runs that had no owner":    func(_ *testing.T, e *sqlEnv) { e.owner = "schedule:2" },
		"after an earlier run without it": func(t *testing.T, e *sqlEnv) { e.run(t, views(unread)) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newSQLEnv(t)
			switch name {
			case "by an owner's first run", "after runs that had no owner":
				e.owner = ""
			case "by an owner's first run, zoned":
				e.owner = "user:1"
			}
			e.run(t, views(both))
			prepare(t, e)
			for range 2 {
				e.run(t, views(unread))
				e.silent(t)
				assert.Equal(t, "select 1", e.sql(t, "a"))
				assert.Equal(t, "select 3", e.sql(t, "c"))
			}
			assert.Empty(t, e.run(t, views(both)), "read again and the same")
			e.silent(t)

			changed := maps.Clone(both)
			changed["shop"] = map[string]string{"a": "select 9", "b": "select 2"}
			e.run(t, views(unread))
			assert.Equal(t, []string{"a updated"}, e.run(t, views(changed)))
			assert.Equal(t, []string{"a"}, e.told.agents)
		})
	}
}

// Anything else that changed is still stored while the SQL is unread.
func TestSQL_AnotherChangeKeepsUnreadSQL(t *testing.T) {
	t.Parallel()
	e := newSQLEnv(t)
	e.run(t, sqlShop(map[string]string{"a": "select 1"}))
	h := sqlShop(map[string]string{"a": ""})
	words := "Orders by day"
	h.assets[1].Description = &words
	assert.Equal(t, []string{"a updated"}, e.run(t, h))
	assert.Equal(t, "select 1", e.sql(t, "a"))
	assert.Equal(t, words, *e.stored(t, "a").Description)
}

func TestSQL_OfTwoWriters(t *testing.T) {
	t.Parallel()
	e := newSQLEnv(t)
	e.run(t, sqlShop(map[string]string{"a": "select 1", "b": "select 2"}))
	ctx := context.Background()
	theirs, language := "select 'theirs'", "sql"
	id := e.stored(t, "a").ID
	_, err := e.assets.Contribute(ctx, id, "openlineage", asset.RoleReference, asset.ContributionFields{Query: &theirs, QueryLanguage: &language}, true)
	require.NoError(t, err)
	assert.Equal(t, "select 1", e.sql(t, "a"), "the lesser one doesn't show")

	*e.told = sqlNews{}
	theirs = "select 'other'"
	_, err = e.assets.Contribute(ctx, id, "openlineage", asset.RoleReference, asset.ContributionFields{Query: &theirs, QueryLanguage: &language}, true)
	require.NoError(t, err)
	e.silent(t)

	e.run(t, sqlShop(map[string]string{"a": "", "b": "select 2"}))
	assert.Equal(t, theirs, e.sql(t, "a"), "the other one's shows once the first has none")
}

// Of two pipelines with equal say the one whose words changed last is believed, and a change needs a before.
func TestSQL_OnlyAChangeOfTheTextTakesTheLead(t *testing.T) {
	t.Parallel()
	for name, moreRows := range map[string]bool{"the SQL alone": false, "beside a row count": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newSQLEnv(t)
			rows := 0
			send := func(sql string) {
				h := sqlShop(map[string]string{"a": sql, "b": "select 2"})
				if moreRows {
					rows++
				}
				for i := range h.assets {
					h.assets[i].Metadata = map[string]interface{}{"row_count": rows}
				}
				e.run(t, h)
			}
			send("")
			theirs, language := "select 'theirs'", "sql"
			_, err := e.assets.Contribute(context.Background(), e.stored(t, "a").ID, "run:other/proxmox#user:2", asset.RoleNative, asset.ContributionFields{Query: &theirs, QueryLanguage: &language}, true)
			require.NoError(t, err)
			for _, step := range []struct{ what, sent, shown string }{
				{"appears", "select 1", theirs},
				{"stays", "select 1", theirs},
				{"goes", "", theirs},
				{"stays away", "", theirs},
				{"comes back the same", "select 1", theirs},
				{"goes again", "", theirs},
				{"comes back as another", "select 9", "select 9"},
				{"stays the other", "select 9", "select 9"},
			} {
				send(step.sent)
				assert.Equal(t, step.shown, e.sql(t, "a"), step.what)
				want := []string{theirs}
				if step.sent != "" {
					want = append(want, step.sent)
				}
				assert.ElementsMatch(t, want, e.contributed(t, "a"), step.what)
			}
		})
	}
}

func TestSQL_AnUnreadPartRemembersIt(t *testing.T) {
	t.Parallel()
	part := NotReadInput{Under: sqlDatabase("shop"), Reason: "The database shop is off."}
	for name, owners := range map[string][2]string{"the same owner": {"user:1", "user:1"}, "an earlier owner": {"user:1", "user:1/home"}} {
		t.Run(name, func(t *testing.T) {
			e := newSQLEnv(t)
			e.owner = owners[0]
			full := map[string]map[string]string{"shop": {"a": "select 1"}, "crm": {"c": "select 3"}}
			e.run(t, views(full))
			e.owner = owners[1]
			e.run(t, views(map[string]map[string]string{"crm": full["crm"]}), part)
			e.silent(t)
			assert.Equal(t, "select 1", e.sql(t, "a"))
			full["shop"] = map[string]string{"a": "select 2"}
			assert.Contains(t, e.run(t, views(full)), "a updated")
			assert.Equal(t, "select 2", e.sql(t, "a"))
		})
	}
}

func TestSQL_GoingBackARelease(t *testing.T) {
	t.Parallel()
	e := newSQLEnv(t)
	e.run(t, sqlShop(map[string]string{"a": "select 1"}))
	var fields []string
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT source_fields FROM run_checkpoints WHERE entity_mrn = $1`, viewMRN("a")).Scan(&fields))
	require.Len(t, fields, 3)
	assert.Equal(t, (&service{}).hashAsset(sqlShop(map[string]string{"a": "select 1"}).assets[1]), fields[0], "what the last release compares")
	assert.Empty(t, heldFor(&plugin.RunCheckpoint{SourceFields: fields}), "what the last release takes for an earlier owner")
	e.asLastRelease(t)
	assert.Empty(t, e.run(t, sqlShop(map[string]string{"a": "select 2"})))
	e.silent(t)
}

func TestSQL_ChangedLanguageAlone(t *testing.T) {
	t.Parallel()
	e := newSQLEnv(t)
	h := sqlShop(map[string]string{"a": "select 1"})
	e.run(t, h)
	other := "postgresql"
	h.assets[1].QueryLanguage = &other
	assert.Equal(t, []string{"a updated"}, e.run(t, h))
	assert.Equal(t, other, *e.stored(t, "a").QueryLanguage)
	assert.WithinDuration(t, time.Now(), e.stored(t, "a").UpdatedAt, time.Minute)
}
