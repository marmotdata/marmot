package runs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Two pipelines describe the same views. Of the two the one whose words changed last is believed, which must hold when one of them can't read the SQL, is renamed or deleted, or falls silent.

const firstWriter, secondWriter = "run:first/proxmox#schedule:" + keptPipeline, "run:second/proxmox#schedule:" + gonePipeline

func newScheduledSQLTester(t *testing.T) *sqlTester {
	t.Helper()
	e := newSQLTester(t)
	e.exec(t, `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ($1, 'first', 'proxmox', ''), ($2, 'second', 'proxmox', '')`, keptPipeline, gonePipeline)
	return e
}

// shop sends the view a with a text and other words, beside b, which has SQL unless the run could not read any.
func (e *sqlTester) shop(t *testing.T, pipeline, schedule, sql, about string, unread bool) runOutcome {
	t.Helper()
	s := source{"shop": {"a": {sql, 1}, "b": {"select 'b'", 1}}}
	if unread {
		s = withoutSQL(s)
	}
	r := s.sent("")
	r.Pipeline, r.Owner, r.End = pipeline, "schedule:"+schedule, plugin.StatusCompleted
	for _, a := range r.Assets {
		if a.Name == "a" {
			a.Metadata["about"] = about
		}
	}
	return e.make(t, r)
}

// The second pipeline has the newer text, so the asset shows it.
func twoPipelines(t *testing.T) *sqlTester {
	t.Helper()
	e := newScheduledSQLTester(t)
	e.shop(t, "first", keptPipeline, "select 'first'", "x", false)
	e.shop(t, "second", gonePipeline, "select 'second'", "x", false)
	assert.Equal(t, "select 'second'", e.shown(t, "a"))
	return e
}

func TestSQLTester_SQLThatAppearsForANewOwnerTakesNoLead(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	views := func(sql string) source { return source{"shop": {"a": {sql, 1}, "b": {"select 'b'", 1}}} }
	other := "run:other/proxmox#user:2"
	e.owner = "user:1"
	e.run(t, views(""))
	e.says(t, other, asset.RoleNative, "a", "select 'other'")
	e.owner = "user:1/home"
	e.run(t, views(""))
	assert.Equal(t, "select 'other'", e.shown(t, "a"))
	e.says(t, other, asset.RoleNative, "a", "select 'newer'")
	assert.Equal(t, "select 'newer'", e.shown(t, "a"))
	e.run(t, views("select 'own'"))
	assert.Equal(t, "select 'newer'", e.shown(t, "a"), "the owner never had another text")
}

func TestSQLTester_APipelineMadeAnewOrRenamed(t *testing.T) {
	t.Parallel()
	const anew = "00000000-0000-0000-0000-0000000000cc"
	for name, now := range map[string]struct {
		pipeline, schedule string
	}{"renamed": {"renamed", keptPipeline}, "deleted and made anew": {"first", anew}} {
		start := func(t *testing.T, e *sqlTester) string {
			if now.schedule == anew {
				e.exec(t, `DELETE FROM ingestion_schedules WHERE id = $1`, keptPipeline)
				e.exec(t, `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ($1, 'first', 'proxmox', '')`, anew)
			}
			return "run:" + now.pipeline + "/proxmox#schedule:" + now.schedule
		}
		for what, c := range map[string]struct {
			sql    string
			unread bool
			shown  string
		}{
			"reads the same":    {"select 'first'", false, "select 'first'"},
			"reads another":     {"select 'other'", false, "select 'other'"},
			"can't read it":     {"", true, "select 'first'"},
			"finds it has none": {"", false, ""},
		} {
			t.Run(name+"/alone/"+what, func(t *testing.T) {
				t.Parallel()
				e := newScheduledSQLTester(t)
				e.shop(t, "first", keptPipeline, "select 'first'", "x", false)
				writer := start(t, e)
				for range 2 {
					out := e.shop(t, now.pipeline, now.schedule, c.sql, "x", c.unread)
					assert.Equal(t, c.shown, e.shown(t, "a"))
					assert.Empty(t, toldOfSQL(out.People))
					want := map[string]string{}
					if c.shown != "" {
						want[writer] = c.shown
					}
					assert.Equal(t, want, e.recorded(t, "a"))
				}
			})
		}
		t.Run(name+"/beside a newer text/can't read it", func(t *testing.T) {
			t.Parallel()
			e := twoPipelines(t)
			start(t, e)
			for range 2 {
				out := e.shop(t, now.pipeline, now.schedule, "", "x", true)
				assert.Equal(t, "select 'second'", e.shown(t, "a"), "a run that could not read the SQL must not change it")
				assert.Empty(t, toldOfSQL(out.Agents))
			}
		})
		t.Run(name+"/beside a newer text/finds it has none", func(t *testing.T) {
			t.Parallel()
			e := twoPipelines(t)
			start(t, e)
			e.shop(t, now.pipeline, now.schedule, "", "x", false)
			assert.Equal(t, "select 'second'", e.shown(t, "a"))
			assert.Equal(t, map[string]string{secondWriter: "select 'second'"}, e.recorded(t, "a"))
		})
	}
}

func TestSQLTester_AnUnreadRunThatTakesTheLeadLeavesTheText(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		about        string
		silent, over bool
	}{"other words": {about: "y"}, "the other is silent": {about: "x", silent: true}, "both": {about: "y", silent: true}, "other words, a person above": {about: "y", over: true}, "silent, a person above": {about: "x", silent: true, over: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := twoPipelines(t)
			want, own := "select 'second'", "select 'second'"
			if c.over {
				e.says(t, "api:user:1", asset.RoleManual, "a", "select 'person'")
				want, own = "select 'person'", "select 'first'"
			}
			if c.silent {
				e.exec(t, `UPDATE asset_contributions SET last_seen_at = NOW() - INTERVAL '31 days' WHERE writer = $1`, secondWriter)
			}
			for range 2 {
				out := e.shop(t, "first", keptPipeline, "", c.about, true)
				assert.Equal(t, want, e.shown(t, "a"))
				assert.Equal(t, own, e.recorded(t, "a")[firstWriter])
				assert.Empty(t, toldOfSQL(out.Agents))
			}
			if c.over {
				return
			}
			// It leads now, so its own text shows once it can read it again, and the other takes nothing back without a change.
			e.shop(t, "first", keptPipeline, "select 'first'", c.about, false)
			assert.Equal(t, "select 'first'", e.shown(t, "a"))
			out := e.shop(t, "second", gonePipeline, "select 'second'", "x", false)
			assert.Equal(t, "select 'first'", e.shown(t, "a"))
			assert.Empty(t, toldOfSQL(out.Agents))
		})
	}
}

func TestSQLTester_ASilentPipelineGivesWayToOneThatReads(t *testing.T) {
	t.Parallel()
	e := twoPipelines(t)
	e.exec(t, `UPDATE asset_contributions SET last_seen_at = NOW() - INTERVAL '31 days' WHERE writer = $1`, secondWriter)
	e.shop(t, "first", keptPipeline, "select 'first'", "x", false)
	assert.Equal(t, "select 'first'", e.shown(t, "a"))
	out := e.shop(t, "second", gonePipeline, "select 'second'", "x", false)
	assert.Equal(t, "select 'first'", e.shown(t, "a"), "back with nothing new")
	assert.Empty(t, toldOfSQL(out.Agents))
	assert.Equal(t, map[string]string{firstWriter: "select 'first'", secondWriter: "select 'second'"}, e.recorded(t, "a"))
}

// What a deleted pipeline said stays while no other has a text, and an unread run is no reason for it to go.
func TestSQLTester_ADeletedPipelinesTextStaysWhileNobodyElseHasOne(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]string{"the other has none": "", "the other has one": "select 'first'"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			e.shop(t, "first", keptPipeline, first, "x", false)
			e.shop(t, "second", gonePipeline, "select 'second'", "x", false)
			e.exec(t, `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
			want := "select 'second'"
			if first != "" {
				want = first // a deleted pipeline comes after the others
			}
			for _, unread := range []bool{true, true, false, true} {
				out := e.shop(t, "first", keptPipeline, first, "x", unread)
				assert.Equal(t, want, e.shown(t, "a"))
				assert.Empty(t, toldOfSQL(out.People))
				assert.Equal(t, first, e.recorded(t, "a")[firstWriter])
				assert.Equal(t, "select 'second'", e.recorded(t, "a")[secondWriter])
			}
		})
	}
}

// SQL that appears is not told of, also where the same run changes other words and so takes the asset over from the other pipeline.
func TestSQLTester_SQLThatAppearsBesideOtherWordsIsNotToldOf(t *testing.T) {
	t.Parallel()
	for name, upgraded := range map[string]bool{"later": false, "first after the upgrade": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			e.shop(t, "first", keptPipeline, "", "x", false)
			e.shop(t, "second", gonePipeline, "select 'second'", "x", false)
			if upgraded {
				e.upgraded(t)
			}
			out := e.shop(t, "first", keptPipeline, "select 'first'", "y", false)
			assert.Equal(t, "select 'first'", e.shown(t, "a"))
			assert.Empty(t, toldOfSQL(out.Agents))
			assert.Empty(t, toldOfSQL(out.People))
		})
	}
}

// refuse has the database refuse every update the trigger names, until it is dropped.
func (e *sqlTester) refuse(t *testing.T, on string) {
	t.Helper()
	e.exec(t, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	e.exec(t, `CREATE TRIGGER refuse BEFORE UPDATE ON `+on+` EXECUTE FUNCTION refuse()`)
}

// The SQL that appears is stored after the rest. Where either write is refused, or the run ends there, the next run makes up for it as quietly, and what changes later is told of.
func TestSQLTester_SQLThatAppearsIsStoredByTheNextRunWhenAWriteFails(t *testing.T) {
	t.Parallel()
	for table, on := range map[string]string{"asset_contributions": ` FOR EACH ROW WHEN (NEW.fields->>'query' = 'select ''first''')`, "assets": ` FOR EACH ROW`} {
		for _, about := range []string{"x", "y"} {
			for _, end := range []plugin.RunStatus{plugin.StatusCompleted, plugin.StatusFailed} {
				for name, upgraded := range map[string]bool{"later": false, "first after the upgrade": true} {
					t.Run(table+"/"+about+"/"+string(end)+"/"+name, func(t *testing.T) {
						t.Parallel()
						e := newScheduledSQLTester(t)
						e.shop(t, "first", keptPipeline, "", "x", false)
						e.shop(t, "second", gonePipeline, "select 'second'", "x", false)
						if upgraded {
							e.upgraded(t)
						}
						e.refuse(t, table+on)
						r := source{"shop": {"a": {"select 'first'", 1}, "b": {"select 'b'", 1}}}.sent("")
						r.Pipeline, r.Owner, r.End = "first", "schedule:"+keptPipeline, end
						for _, a := range r.Assets {
							if a.Name == "a" {
								a.Metadata["about"] = about
							}
						}
						e.make(t, r)
						assert.Equal(t, "select 'second'", e.shown(t, "a"))
						if table != "assets" || about == "y" {
							assert.NotContains(t, e.recorded(t, "a"), firstWriter, "it was refused")
						}
						e.exec(t, `DROP TRIGGER refuse ON `+table)

						want := "select 'second'"
						if about == "y" {
							want = "select 'first'"
						}
						for range 2 {
							out := e.shop(t, "first", keptPipeline, "select 'first'", about, false)
							assert.Equal(t, want, e.shown(t, "a"))
							assert.Equal(t, map[string]string{firstWriter: "select 'first'", secondWriter: "select 'second'"}, e.recorded(t, "a"))
							assert.Empty(t, toldOfSQL(out.Agents))
						}
						out := e.shop(t, "first", keptPipeline, "select 'changed'", about, false)
						assert.Equal(t, StatusUpdated, out.Status["a"])
						assert.Equal(t, "select 'changed'", e.shown(t, "a"))
						assert.Equal(t, []string{"a"}, toldOfSQL(out.Agents))
					})
				}
			}
		}
	}
}

func TestSQLTester_ARenamedPipelineThatCannotReadKeepsItsText(t *testing.T) {
	t.Parallel()
	const renamed = "run:renamed/proxmox#schedule:" + keptPipeline
	for name, person := range map[string]bool{"its text shows": false, "a person's text shows": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newScheduledSQLTester(t)
			e.shop(t, "second", gonePipeline, "select 'second'", "x", false)
			e.shop(t, "first", keptPipeline, "select 'first'", "x", false)
			want := "select 'first'"
			if person {
				want = "select 'person'"
				e.says(t, "api:user:1", asset.RoleManual, "a", want)
			}
			for range 2 {
				out := e.shop(t, "renamed", keptPipeline, "", "x", true)
				assert.Equal(t, want, e.shown(t, "a"))
				assert.Empty(t, toldOfSQL(out.Agents))
				recorded := e.recorded(t, "a")
				delete(recorded, "api:user:1")
				assert.Equal(t, map[string]string{renamed: "select 'first'", secondWriter: "select 'second'"}, recorded)
			}
			if person {
				_, err := e.assets.Withdraw(context.Background(), e.view(t, "a").ID, "api:user:1")
				require.NoError(t, err)
				assert.Equal(t, "select 'first'", e.shown(t, "a"))
			}
		})
	}
}

// Runs of an earlier release left texts that nobody has on record. A new owner takes such a text off once it finds that the view has none, and not before.
func TestSQLTester_ANewOwnerTakesOffATextOnNoRecord(t *testing.T) {
	t.Parallel()
	views := source{"shop": {"a": {"", 1}, "b": {"select 'b'", 1}}}
	for name, owners := range map[string][2]string{"from none": {"", "user:1"}, "a zone": {"user:1", "user:1/home"}, "another person": {"user:1", "user:2"}} {
		for how, between := range map[string]func(*testing.T, *sqlTester){
			"the first run reads": func(*testing.T, *sqlTester) {},
			"after an unread run": func(t *testing.T, e *sqlTester) { e.run(t, withoutSQL(views)) },
			"after a write that failed": func(t *testing.T, e *sqlTester) {
				e.refuse(t, "assets FOR EACH ROW")
				e.run(t, views)
				e.exec(t, `DROP TRIGGER refuse ON assets`)
			},
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				t.Parallel()
				e := newSQLTester(t)
				e.owner = owners[0]
				e.run(t, views)
				e.exec(t, `UPDATE assets SET query = 'select ''left''', query_language = 'sql' WHERE id = $1`, e.view(t, "a").ID)
				e.owner = owners[1]
				between(t, e)
				assert.Equal(t, "select 'left'", e.shown(t, "a"), "no run found that there is none")
				if name == "another person" && how == "the first run reads" {
					// Nothing is taken over from another person, so this is the first run of a new writer, which leaves the text to its next one.
					e.run(t, views)
				}
				out := e.run(t, views)
				assert.Empty(t, e.shown(t, "a"))
				assert.Empty(t, e.recorded(t, "a"))
				assert.Empty(t, toldOfSQL(out.Agents))
			})
		}
	}
}
