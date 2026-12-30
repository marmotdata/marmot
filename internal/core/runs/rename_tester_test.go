package runs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Written from the rule by someone who did not build it: a pipeline that goes on under another name or owner and says the same changes nothing on a page, and one that says something new takes it over like any other.

// findings is what a run finds of the view a, beside another view and another database.
type findings struct {
	text   string
	rows   int
	sql    string
	unread bool // the SQL
	off    bool // the whole database
	failed bool // after it stored what it found
	more   func(*CreateAssetInput)
}

// identity is what a pipeline runs as.
type identity struct {
	name, owner string
	zone        string // the assets are in it
}

const madeAnew = "00000000-0000-0000-0000-0000000000cc"

type page struct {
	text string
	rows float64
	sql  string
}

func (e *sqlTester) finds(t *testing.T, as identity, f findings) runOutcome {
	t.Helper()
	s := source{"shop": {"a": {f.sql, f.rows}, "b": {"select 'b'", 1}}, "crm": {"c": {"select 'c'", 1}}}
	if f.unread {
		s["shop"] = withoutSQL(s)["shop"]
	}
	if f.off {
		delete(s, "shop")
	}
	r := s.sent(as.zone)
	r.Pipeline, r.Owner = as.name, as.owner
	if f.off {
		under := sqlDatabase("shop")
		if as.zone != "" {
			under = inZone(under, as.zone)
		}
		r.Parts = []NotReadInput{{Under: under, Reason: "The database is off."}}
	}
	if f.failed {
		r.End = plugin.StatusFailed
	}
	for i := range r.Assets {
		if a := &r.Assets[i]; a.Name == "a" {
			a.Description = &f.text
			if f.more != nil {
				f.more(a)
			}
		}
	}
	return e.make(t, r)
}

func (e *sqlTester) page(t *testing.T) page {
	t.Helper()
	a := e.view(t, "a")
	p := page{sql: e.shown(t, "a")}
	if a.Description != nil {
		p.text = *a.Description
	}
	p.rows, _ = a.Metadata["rows"].(float64)
	return p
}

// goesOn is how a pipeline becomes another writer: what it was, what it is one run after the other and what happens to it in between.
type goesOn struct {
	was    identity
	now    []identity
	before func(*testing.T, *sqlTester)
}

func waysToGoOn() map[string]goesOn {
	scheduled := identity{name: "first", owner: "schedule:" + keptPipeline}
	remade := func(t *testing.T, e *sqlTester) {
		e.exec(t, `DELETE FROM ingestion_schedules WHERE id = $1`, keptPipeline)
		e.exec(t, `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ($1, 'first', 'proxmox', '')`, madeAnew)
	}
	return map[string]goesOn{
		"renamed":               {was: scheduled, now: []identity{{name: "renamed", owner: scheduled.owner}}},
		"renamed twice":         {was: scheduled, now: []identity{{name: "renamed", owner: scheduled.owner}, {name: "again", owner: scheduled.owner}}},
		"made anew":             {was: scheduled, now: []identity{{name: "first", owner: "schedule:" + madeAnew}}, before: remade},
		"an owner":              {was: identity{name: "first"}, now: []identity{{name: "first", owner: "user:1"}}},
		"a schedule":            {was: identity{name: "first"}, now: []identity{scheduled}},
		"a zone":                {was: identity{name: "first", owner: "user:1"}, now: []identity{{name: "first", owner: "user:1/home", zone: "home"}}},
		"a zone not on the MRN": {was: identity{name: "first", owner: "user:1"}, now: []identity{{name: "first", owner: "user:1/home"}}},
		"an owner, then a zone": {was: identity{name: "first"}, now: []identity{{name: "first", owner: "user:1"}, {name: "first", owner: "user:1/home", zone: "home"}}},
		"a schedule, renamed":   {was: identity{name: "first"}, now: []identity{scheduled, {name: "renamed", owner: scheduled.owner}}},
	}
}

var secondPipeline = identity{name: "second", owner: "schedule:" + gonePipeline}

func eachWayToGoOn(t *testing.T, test func(*testing.T, *sqlTester, goesOn)) {
	t.Helper()
	for name, way := range waysToGoOn() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			if way.before == nil {
				way.before = func(*testing.T, *sqlTester) {}
			}
			test(t, e, way)
		})
	}
}

func quiet(t *testing.T, out runOutcome, when any) {
	t.Helper()
	for _, told := range [][]sqlToldOf{out.Agents, out.People} {
		assert.False(t, slices.ContainsFunc(told, func(h sqlToldOf) bool { return h.Name == "a" }), "%v: told of %v", when, told)
	}
}

func TestRenameTester_TheSameWordsChangeNothing(t *testing.T) {
	t.Parallel()
	eachWayToGoOn(t, func(t *testing.T, e *sqlTester, way goesOn) {
		e.finds(t, way.was, findings{text: "first", rows: 1, sql: "select 1"})
		e.finds(t, secondPipeline, findings{text: "second", rows: 2, sql: "select 2"})
		want := page{"second", 2, "select 2"}
		require.Equal(t, want, e.page(t))
		way.before(t, e)
		for _, now := range way.now {
			for rows := 1; rows < 4; rows++ {
				quiet(t, e.finds(t, now, findings{text: "first", rows: rows, sql: "select 1"}), now)
				assert.Equal(t, want, e.page(t), "%v", now)
			}
		}
		last := way.now[len(way.now)-1]
		e.finds(t, last, findings{text: "news", rows: 9, sql: "select 1"})
		assert.Equal(t, page{"news", 9, "select 1"}, e.page(t))
		e.finds(t, secondPipeline, findings{text: "second", rows: 2, sql: "select 2"})
		assert.Equal(t, page{"news", 9, "select 1"}, e.page(t), "the other says nothing new")
	})
}

// The one that leads goes on leading, with the numbers it finds now.
func TestRenameTester_TheLeaderGoesOnLeading(t *testing.T) {
	t.Parallel()
	eachWayToGoOn(t, func(t *testing.T, e *sqlTester, way goesOn) {
		e.finds(t, secondPipeline, findings{text: "second", rows: 2, sql: "select 2"})
		e.finds(t, way.was, findings{text: "first", rows: 1, sql: "select 1"})
		require.Equal(t, page{"first", 1, "select 1"}, e.page(t))
		way.before(t, e)
		rows := 10
		for _, now := range way.now {
			for range 2 {
				rows++
				e.finds(t, now, findings{text: "first", rows: rows, sql: "select 1"})
				assert.Equal(t, page{"first", float64(rows), "select 1"}, e.page(t), "%v", now)
			}
		}
		e.finds(t, secondPipeline, findings{text: "second", rows: 3, sql: "select 2"})
		assert.Equal(t, page{"first", float64(rows), "select 1"}, e.page(t), "the other says nothing new")
	})
}

// A run that could not read all, or that failed, is no news either, and nor is the one that then reads the same.
func TestRenameTester_AfterARunThatFoundLess(t *testing.T) {
	t.Parallel()
	for name, less := range map[string]findings{"the part is off": {off: true}, "the SQL can't be read": {text: "first", rows: 1, unread: true}, "it fails": {text: "first", rows: 1, sql: "select 1", failed: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachWayToGoOn(t, func(t *testing.T, e *sqlTester, way goesOn) {
				e.finds(t, way.was, findings{text: "first", rows: 1, sql: "select 1"})
				e.finds(t, secondPipeline, findings{text: "second", rows: 2, sql: "select 2"})
				want := page{"second", 2, "select 2"}
				way.before(t, e)
				for _, now := range way.now {
					for i, f := range []findings{less, less, {text: "first", rows: 1, sql: "select 1"}, less} {
						quiet(t, e.finds(t, now, f), i)
						assert.Equal(t, want, e.page(t), "%v, run %d", now, i)
					}
				}
				e.finds(t, way.now[len(way.now)-1], findings{text: "news", rows: 9, sql: "select 1"})
				assert.Equal(t, page{"news", 9, "select 1"}, e.page(t))
			})
		})
	}
}

// Who else describes the asset: a person above, a mention below, a pipeline that fell silent.
func TestRenameTester_BesideOtherRanks(t *testing.T) {
	t.Parallel()
	for name, other := range map[string]struct{ writer, role string }{"a person": {"api:user:1", asset.RoleManual}, "a mention": {"openlineage", asset.RoleReference}, "a community plugin": {"run:theirs/other#user:7", asset.RoleCommunity}, "one that is silent": {"run:theirs/proxmox#user:7", asset.RoleNative}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachWayToGoOn(t, func(t *testing.T, e *sqlTester, way goesOn) {
				e.finds(t, way.was, findings{text: "first", rows: 1, sql: "select 1"})
				text, sql, language := "theirs", "select 'theirs'", "sql"
				id := e.view(t, "a").ID
				_, err := e.assets.Contribute(context.Background(), id, other.writer, other.role, asset.ContributionFields{Description: &text, Query: &sql, QueryLanguage: &language}, true)
				require.NoError(t, err)
				if name == "one that is silent" {
					require.Equal(t, page{"theirs", 1, sql}, e.page(t))
					e.exec(t, `UPDATE asset_contributions SET last_seen_at = NOW() - INTERVAL '31 days' WHERE writer = $1`, other.writer)
				}
				record := func() (said string) {
					require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT row(c.*)::text FROM asset_contributions c WHERE asset_id = $1 AND writer = $2`, id, other.writer).Scan(&said))
					return said
				}
				before := record()
				way.before(t, e)
				want := page{"first", 1, "select 1"}
				if other.role == asset.RoleManual {
					want = page{"theirs", 1, sql}
				}
				for _, now := range way.now {
					for range 2 {
						e.finds(t, now, findings{text: "first", rows: 1, sql: "select 1"})
						assert.Equal(t, want, e.page(t), "%v", now)
					}
				}
				assert.Equal(t, before, record())
			})
		})
	}
}

// A release before did not note when words changed. Then the time counts at which a writer first described the asset.
func TestRenameTester_WordsFromBeforeTheirTimeWasNoted(t *testing.T) {
	t.Parallel()
	eachWayToGoOn(t, func(t *testing.T, e *sqlTester, way goesOn) {
		e.finds(t, way.was, findings{text: "first", rows: 1, sql: "select 1"})
		e.finds(t, secondPipeline, findings{text: "second", rows: 2, sql: "select 2"})
		e.exec(t, `UPDATE asset_contributions SET changed_at = NULL`)
		e.upgraded(t)
		way.before(t, e)
		for _, now := range way.now {
			quiet(t, e.finds(t, now, findings{text: "first", rows: 1, sql: "select 1"}), now)
			assert.Equal(t, page{"second", 2, "select 2"}, e.page(t), "%v", now)
		}
	})
}

// The leader is deleted, the other runs and so shows, and the leader is made anew. It finds what it did, so the page is as it was before it went.
func TestRenameTester_MadeAnewAfterAnotherRan(t *testing.T) {
	t.Parallel()
	for name, leads := range map[string]bool{"it led": true, "the other led": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			way := waysToGoOn()["made anew"]
			first, second := findings{text: "first", rows: 1, sql: "select 1"}, findings{text: "second", rows: 2, sql: "select 2"}
			want := page{"second", 2, "select 2"}
			if leads {
				e.finds(t, secondPipeline, second)
				e.finds(t, way.was, first)
				want = page{"first", 1, "select 1"}
			} else {
				e.finds(t, way.was, first)
				e.finds(t, secondPipeline, second)
			}
			e.exec(t, `DELETE FROM ingestion_schedules WHERE id = $1`, keptPipeline)
			e.finds(t, secondPipeline, second)
			assert.Equal(t, page{"second", 2, "select 2"}, e.page(t), "a deleted pipeline comes last")
			way.before(t, e)
			for range 2 {
				e.finds(t, way.now[0], first)
				assert.Equal(t, want, e.page(t))
				e.finds(t, secondPipeline, second)
				assert.Equal(t, want, e.page(t))
			}
		})
	}
}

// What people took off the asset stays off whoever runs the pipeline, until a person puts it back.
func TestRenameTester_WhatPeopleTookOffStaysOff(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]bool{"read at once": false, "off at first": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachWayToGoOn(t, func(t *testing.T, e *sqlTester, way goesOn) {
				ctx := context.Background()
				term := ""
				require.NoError(t, e.pool.QueryRow(ctx, `INSERT INTO glossary_terms (name, definition) VALUES ('Order', 'What a customer buys') RETURNING id`).Scan(&term))
				f := findings{text: "first", rows: 1, sql: "select 1", more: func(a *CreateAssetInput) {
					a.Tags, a.ExternalLinks, a.Terms = []string{"daily", "kept"}, []map[string]string{{"name": "wiki", "url": "https://wiki.example"}, {"name": "code", "url": "https://code.example"}}, []string{"Order"}
				}}
				has := func() string {
					a := e.view(t, "a")
					terms, err := e.assets.GetTerms(ctx, a.ID)
					require.NoError(t, err)
					links := []string{}
					for _, l := range a.ExternalLinks {
						links = append(links, l.Name)
					}
					tags := slices.Sorted(slices.Values(a.Tags))
					slices.Sort(links)
					return fmt.Sprintf("tags %v links %v terms %d", tags, links, len(terms))
				}
				e.finds(t, way.was, f)
				id := e.view(t, "a").ID
				require.NoError(t, e.assets.AddTerms(ctx, id, []string{term}, "proxmox", ""))
				require.Equal(t, "tags [daily kept] links [code wiki] terms 1", has())
				_, err := e.assets.RemoveTag(ctx, id, "daily")
				require.NoError(t, err)
				require.NoError(t, e.assets.TakeLinksOff(ctx, id, "https://wiki.example"))
				_, err = e.assets.Update(ctx, id, asset.UpdateInput{ExternalLinks: []asset.ExternalLink{{Name: "code", URL: "https://code.example"}}})
				require.NoError(t, err)
				require.NoError(t, e.assets.RemoveTerm(ctx, id, term))
				want := "tags [kept] links [code] terms 0"
				require.Equal(t, want, has())
				way.before(t, e)
				for _, now := range way.now {
					if off {
						e.finds(t, now, findings{off: true})
						assert.Equal(t, want, has(), "%v, not read", now)
					}
					for range 2 {
						e.finds(t, now, f)
						require.NoError(t, e.assets.AddTerms(ctx, id, []string{term}, "proxmox", ""))
						assert.Equal(t, want, has(), "%v", now)
					}
				}
				_, err = e.assets.AddTag(ctx, id, "daily")
				require.NoError(t, err)
				e.finds(t, way.now[len(way.now)-1], f)
				assert.Contains(t, has(), "tags [daily kept]", "a person wants it again")
			})
		})
	}
}

// A person who tries a zone and goes back has said nothing new either.
func TestRenameTester_BackToTheEarlierOwner(t *testing.T) {
	t.Parallel()
	for name, zone := range map[string]string{"the asset in the zone": "home", "not on the MRN": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			f := findings{text: "first", rows: 1, sql: "select 1"}
			e.finds(t, identity{name: "first", owner: "user:1"}, f)
			e.finds(t, secondPipeline, findings{text: "second", rows: 2, sql: "select 2"})
			for _, now := range []identity{{name: "first", owner: "user:1/home", zone: zone}, {name: "first", owner: "user:1"}, {name: "first", owner: "user:1/home", zone: zone}} {
				quiet(t, e.finds(t, now, f), now)
				assert.Equal(t, page{"second", 2, "select 2"}, e.page(t), "%v", now)
			}
		})
	}
}

// The earlier owner's record stays where the asset is not in the new owner's zone, though that owner may never run again. What it counted must not stay on the page.
func TestRenameTester_AnOwnerThatNeverRunsAgainDoesNotKeepItsNumbersOnThePage(t *testing.T) {
	t.Parallel()
	e := newScheduledSQLTester(t)
	at := func(rows int, day string) findings {
		return findings{text: "first", rows: rows, sql: "select 1", more: func(a *CreateAssetInput) {
			a.Metadata["last_loaded"] = day
			a.ExternalLinks = []map[string]string{{"name": "run", "url": "https://runs.example/" + day}}
		}}
	}
	check := func(rows int, day string) {
		t.Helper()
		a := e.view(t, "a")
		assert.InDelta(t, rows, a.Metadata["rows"], 0)
		assert.Equal(t, day, a.Metadata["last_loaded"])
		if assert.Len(t, a.ExternalLinks, 1) {
			assert.Equal(t, "https://runs.example/"+day, a.ExternalLinks[0].URL)
		}
	}
	home := identity{name: "first", owner: "user:1/home"}
	e.finds(t, identity{name: "first", owner: "user:1"}, at(1, "2026-12-01"))
	e.finds(t, home, at(2, "2026-12-02"))
	check(2, "2026-12-02")
	e.exec(t, `UPDATE asset_contributions SET last_seen_at = NOW() - INTERVAL '31 days' WHERE writer = 'run:first/proxmox#user:1'`)
	e.finds(t, home, at(3, "2026-12-03"))
	check(3, "2026-12-03")
}

// The first run of a new owner could not read the part and so was handed what the runs before owners said of it. What people took off that stays off when the next run brings other words.
func TestRenameTester_WhatPeopleTookOffStaysOffAfterAHandOver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, rest := range map[string]findings{"the same words": {text: "first", rows: 1, sql: "select 1"}, "other words": {text: "news", rows: 1, sql: "select 1"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			sends := func(f findings) findings {
				f.more = func(a *CreateAssetInput) {
					a.Tags, a.ExternalLinks = []string{"daily", "kept"}, []map[string]string{{"name": "wiki", "url": "https://wiki.example"}, {"name": "code", "url": "https://code.example"}}
				}
				return f
			}
			e.finds(t, identity{name: "first"}, sends(findings{text: "first", rows: 1, sql: "select 1"}))
			id := e.view(t, "a").ID
			_, err := e.assets.RemoveTag(ctx, id, "daily")
			require.NoError(t, err)
			require.NoError(t, e.assets.TakeLinksOff(ctx, id, "https://wiki.example"))
			owner := identity{name: "first", owner: "user:1"}
			e.finds(t, owner, findings{off: true})
			e.finds(t, owner, sends(rest))
			a := e.view(t, "a")
			assert.Equal(t, []string{"kept"}, a.Tags)
			if assert.Len(t, a.ExternalLinks, 1) {
				assert.Equal(t, "code", a.ExternalLinks[0].Name)
			}
		})
	}
}

// Two owners who both go on running say the same but for what they count. Neither may take the page from the other at every run.
func TestRenameTester_TwoOwnersThatBothRunDoNotTakeTurns(t *testing.T) {
	t.Parallel()
	for name, leads := range map[string]bool{"they lead": true, "another leads": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			person, home := identity{name: "first", owner: "user:1"}, identity{name: "first", owner: "user:1/home"}
			at := func(rows int) findings { return findings{text: "first", rows: rows, sql: "select 1"} }
			other := findings{text: "second", rows: 2, sql: "select 2"}
			if leads {
				e.finds(t, secondPipeline, other)
			}
			e.finds(t, person, at(1))
			if !leads {
				e.finds(t, secondPipeline, other)
			}
			want := func(rows float64) page {
				if !leads {
					return page{"second", 2, "select 2"}
				}
				return page{"first", rows, "select 1"}
			}
			for i := range 4 {
				e.finds(t, home, at(200+i))
				assert.Equal(t, want(float64(200+i)), e.page(t), "home")
				quiet(t, e.finds(t, person, at(100+i)), "the person without a zone")
				assert.Equal(t, want(float64(200+i)), e.page(t), "not in the zone")
			}
			if leads {
				e.exec(t, `UPDATE asset_contributions SET last_seen_at = NOW() - INTERVAL '31 days' WHERE writer = 'run:first/proxmox#user:1/home'`)
				e.finds(t, person, at(300))
				assert.Equal(t, want(300), e.page(t), "home has not run for long")
			}
		})
	}
}

// Whoever runs the pipeline now, a tag that a person puts on again shows, and one that nobody sends any more does not come back.
func TestRenameTester_ATagTakenOffAndPutOnAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ off, sent bool }{"sent": {false, true}, "not sent": {false, false}, "handed over, sent": {true, true}, "handed over, not sent": {true, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachWayToGoOn(t, func(t *testing.T, e *sqlTester, way goesOn) {
				sends := func(text string, tags ...string) findings {
					return findings{text: text, rows: 1, sql: "select 1", more: func(a *CreateAssetInput) { a.Tags = tags }}
				}
				e.finds(t, way.was, sends("first", "daily", "kept"))
				id := e.view(t, "a").ID
				_, err := e.assets.RemoveTag(context.Background(), id, "daily")
				require.NoError(t, err)
				way.before(t, e)
				tags := []string{"kept"}
				if c.sent {
					tags = append(tags, "daily")
				}
				for _, now := range way.now {
					if c.off {
						e.finds(t, now, findings{off: true})
					}
					for _, text := range []string{"first", "news " + now.name, "more " + now.name} {
						e.finds(t, now, sends(text, tags...))
						assert.Equal(t, []string{"kept"}, e.view(t, "a").Tags, "%v", now)
					}
				}
				_, err = e.assets.AddTag(context.Background(), id, "daily")
				require.NoError(t, err)
				for _, text := range []string{"first", "news", "news"} {
					assert.ElementsMatch(t, []string{"daily", "kept"}, e.view(t, "a").Tags)
					e.finds(t, way.now[len(way.now)-1], sends(text, tags...))
				}
				assert.ElementsMatch(t, []string{"daily", "kept"}, e.view(t, "a").Tags)
			})
		})
	}
}

// A pipeline gets another name and then its old one back while another one leads. It says the same all along, so it neither takes the page nor is told of.
func TestRenameTester_RenamedAndBack(t *testing.T) {
	t.Parallel()
	e := newScheduledSQLTester(t)
	first := identity{name: "first", owner: "schedule:" + keptPipeline}
	own := findings{text: "first", rows: 1, sql: "select 1"}
	e.finds(t, first, own)
	e.finds(t, secondPipeline, findings{text: "second", rows: 2, sql: "select 2"})
	for _, now := range []identity{{name: "renamed", owner: first.owner}, first, {name: "renamed", owner: first.owner}} {
		quiet(t, e.finds(t, now, own), now)
		assert.Equal(t, page{"second", 2, "select 2"}, e.page(t), "%v", now)
	}
}

// A person sets a zone and takes it away again, while somebody else's pipeline has found something newer. What the person said before is compared with, not the words of the other, be it one of the same name or one whose name begins like it.
func TestRenameTester_AZoneAndBackBesideSomeoneElse(t *testing.T) {
	t.Parallel()
	for name, other := range map[string]identity{
		"a pipeline of the same name": {name: "first", owner: "schedule:" + keptPipeline},
		"another person":              {name: "first", owner: "user:2"},
		"a name that begins like it":  {name: "first/proxmox#x", owner: "user:2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			own, person := findings{text: "first", rows: 1, sql: "select 1"}, identity{name: "first", owner: "user:1"}
			e.finds(t, person, own)
			e.finds(t, identity{name: "first", owner: "user:1/home", zone: "home"}, own)
			e.finds(t, other, findings{text: "someone else's", rows: 3, sql: "select 3"})
			want := page{"someone else's", 3, "select 3"}
			require.Equal(t, want, e.page(t))
			quiet(t, e.finds(t, person, own), "back")
			assert.Equal(t, want, e.page(t))
		})
	}
}
