package runs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// The second look at stored SQL: a source that returns to an earlier text, and SQL that is taken off beside other writes.

const labWriter = "run:lab/proxmox#schedule:1"

func TestSQLTester_BackToAnEarlierText(t *testing.T) {
	t.Parallel()
	one := twoDatabases()
	two := one.with("shop", "a", seen{"select 100", 1})
	for name, between := range map[string]func(*testing.T, *sqlTester){
		"at once":              func(*testing.T, *sqlTester) {},
		"after an unread run":  func(t *testing.T, e *sqlTester) { e.run(t, shopUnread(1)) },
		"after unread, busier": func(t *testing.T, e *sqlTester) { e.run(t, shopUnread(7)); e.run(t, shopUnread(1)) },
		"after a failed run": func(t *testing.T, e *sqlTester) {
			r := shopUnread(3).sent("")
			r.End = plugin.StatusFailed
			e.make(t, r)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSQLTester(t)
			e.run(t, one)
			for range 2 {
				for _, now := range []source{two, one} {
					between(t, e)
					out := e.run(t, now)
					assert.Equal(t, StatusUpdated, out.Status["a"])
					assert.Equal(t, []string{"a"}, toldOfSQL(out.Agents))
					assert.Equal(t, now["shop"]["a"].sql, e.shown(t, "a"))
					assert.Empty(t, toldOfSQL(e.run(t, now).Agents), "told once")
				}
			}
			// Gone and back again is no change from one known text to another.
			for _, sql := range []string{"", "select 1", "", "select 100"} {
				out := e.run(t, one.with("shop", "a", seen{sql, 1}))
				assert.Equal(t, sql, e.shown(t, "a"))
				assert.Empty(t, toldOfSQL(out.Agents))
			}
		})
	}
}

// What is on record is compared by a digest that Postgres makes of what it stored and Go of what was sent. If they differ for some text, that view is told of in every run.
func TestSQLTester_AnUnusualTextIsNotAChange(t *testing.T) {
	t.Parallel()
	texts := map[string]string{
		"quotes":      `select 'it''s', "Col", E'\n\\', $$a$$ from "T" where a <> b && c > 1`,
		"line ends":   "select 1\r\n\tfrom t\r\n\r\n",
		"spaces":      "  select 1  \n",
		"accents":     "select 'é', 'e\u0301', '日本語', '😀', '\u2028\u2029\u00a0\ufeff'",
		"controls":    "select '\x01\x1f\x7f'",
		"replacement": "select '\ufffd'",
		"long":        "select '" + strings.Repeat("x\\\"é", 200_000) + "'",
		"looks empty": "null",
		"a newline":   "\n",
	}
	for name, sql := range texts {
		for _, language := range []*string{nil, new("sql"), new("")} {
			t.Run(fmt.Sprintf("%s/%v", name, language), func(t *testing.T) {
				t.Parallel()
				e := newSQLTester(t)
				r := twoDatabases().with("shop", "a", seen{sql, 1}).sent("")
				for i := range r.Assets {
					if r.Assets[i].Name == "a" {
						r.Assets[i].QueryLanguage = language
					}
				}
				e.make(t, r)
				require.Equal(t, sql, e.shown(t, "a"))
				for i := range 3 {
					if i == 1 {
						e.upgraded(t)
					}
					out := e.make(t, r)
					assert.Equal(t, StatusUnchanged, out.Status["a"], i)
					assert.Empty(t, out.Agents, i)
				}
				assert.Equal(t, sql, e.shown(t, "a"))
			})
		}
	}
}

// Links are resolved before anything is stored now, so one that names nothing must not fail the run.
func TestSQLTester_AnOddLinkDoesNotFailTheRun(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	r := shopUnread(2).sent("")
	for _, odd := range []string{"", "nonsense", "mrn://", "mrn://asset", "mrn://asset/view/proxmox", "mrn://run/x/y/z", "mrn://view/proxmox/%zz", "mrn://asset/view/proxmox@/x", strings.Repeat("a/", 5000)} {
		r.Edges = append(r.Edges, edge("CONTAINS", odd, viewMRN("a")), edge("contains", viewMRN("a"), odd), edge("CONTAINS", odd, odd))
	}
	out := e.make(t, r)
	assert.Equal(t, StatusUpdated, out.Status["a"])
	assert.Equal(t, "select 1", e.shown(t, "a"))
}

// The pipeline with the older text sees nothing new and can't read the views. When someone then writes a tag, the text the other pipeline read last must stay.
func TestSQLTester_AnUnreadRunDoesNotMakeItsOlderTextTheLatest(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	second := twoDatabases().with("shop", "a", seen{"select 100", 1}).sent("")
	second.Pipeline, second.Owner = "second", "schedule:2"
	e.make(t, second)
	require.Equal(t, "select 100", e.shown(t, "a"))
	e.run(t, shopUnread(1))
	require.Equal(t, "select 100", e.shown(t, "a"))

	*e.news = sqlHeard{}
	_, err := e.assets.Contribute(context.Background(), e.view(t, "a").ID, "api:user:1", asset.RoleManual, asset.ContributionFields{Tags: []string{"mine"}}, false)
	require.NoError(t, err)
	assert.Equal(t, "select 100", e.shown(t, "a"))
	assert.Empty(t, toldOfSQL(e.news.agents))
	assert.Empty(t, toldOfSQL(e.news.people))
}

// Another writer is between reading what is on record and writing the asset while the SQL is taken off. What it writes was read before, and nobody has it on record any more.
func TestSQLTester_SQLTakenOffBesideAnotherWriteStaysOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, off := range map[string]func(*testing.T, *sqlTester, string){
		"by a run": func(t *testing.T, e *sqlTester, _ string) {
			e.run(t, twoDatabases().with("shop", "a", seen{"", 1}))
		},
		"by a run, more rows": func(t *testing.T, e *sqlTester, _ string) {
			e.run(t, twoDatabases().with("shop", "a", seen{"", 2}))
		},
		"by its writer's next word": func(t *testing.T, e *sqlTester, id string) {
			_, err := e.assets.Contribute(ctx, id, labWriter, asset.RoleNative, asset.ContributionFields{Name: new("a")}, true)
			require.NoError(t, err)
		},
		"with its writer": func(t *testing.T, e *sqlTester, id string) {
			_, err := e.assets.Withdraw(ctx, id, labWriter)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSQLTester(t)
			e.run(t, twoDatabases())
			other := withoutSQL(twoDatabases()).sent("")
			other.Pipeline, other.Owner = "other", "schedule:9"
			e.make(t, other)
			id := e.view(t, "a").ID
			repo := &between{PostgresRepository: asset.NewPostgresRepository(e.pool, recorderStub{})}
			repo.then = func() { off(t, e, id) }
			_, err := asset.NewService(repo).Contribute(ctx, id, "openlineage", asset.RoleReference, asset.ContributionFields{Name: new("a"), Tags: []string{"t"}}, true)
			require.NoError(t, err)
			require.Empty(t, e.recorded(t, "a"))
			assert.Empty(t, e.shown(t, "a"), "right after")
			e.make(t, other)
			assert.Empty(t, e.shown(t, "a"), "after a run of a pipeline that sends no SQL at all")
			e.run(t, twoDatabases().with("shop", "a", seen{"", 2}))
			assert.Empty(t, e.shown(t, "a"), "after the next run that reads SQL")
		})
	}
}

// Every way of writing to one asset at once. No call may fail, and at rest the asset shows what is on record.
func TestSQLTester_TakingSQLOffAtTheSameTime(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	ctx := context.Background()
	e.run(t, twoDatabases())
	id, language := e.view(t, "a").ID, "sql"
	stale, lost := 0, 0
	const rounds = 80
	for i := range rounds {
		text := func(who string) asset.ContributionFields {
			q := fmt.Sprintf("select '%s %d'", who, i)
			return asset.ContributionFields{Name: new("a"), Query: &q, QueryLanguage: &language}
		}
		none := asset.ContributionFields{Name: new("a"), Tags: []string{fmt.Sprint(i)}}
		// Before each round three writers have SQL, and in it two or all of them take theirs off.
		for _, w := range []string{"one", "two", "lab"} {
			_, err := e.assets.Contribute(ctx, id, "run:"+w+"/proxmox#schedule:1", asset.RoleNative, text(w), true)
			require.NoError(t, err)
		}
		var wait sync.WaitGroup
		do := func(f func() error) { wait.Go(func() { assert.NoError(t, f()) }) }
		do(func() error {
			_, err := e.assets.Contribute(ctx, id, "run:one/proxmox#schedule:1", asset.RoleNative, none, true)
			return err
		})
		if i%2 == 0 {
			do(func() error {
				_, err := e.assets.StoreSQL(ctx, id, "run:two/proxmox#schedule:1", nil, nil)
				return err
			})
		}
		do(func() error {
			_, err := e.assets.Contribute(ctx, id, "openlineage", asset.RoleReference, none, true)
			return err
		})
		do(func() error {
			_, err := e.assets.Withdraw(ctx, id, labWriter)
			return err
		})
		do(func() error {
			q := text("three")
			_, err := e.assets.Contribute(ctx, id, "run:three/proxmox#schedule:1", asset.RoleCommunity, none, true)
			if err == nil && i%4 == 1 {
				_, err = e.assets.StoreSQL(ctx, id, "run:three/proxmox#schedule:1", q.Query, &language)
			}
			return err
		})
		wait.Wait()
		list, err := e.assets.Contributions(ctx, id)
		require.NoError(t, err)
		want, shown := "", e.shown(t, "a")
		if q := asset.MergeContributions(list).Query; q != nil {
			want = *q
		}
		switch {
		case shown == want:
		case shown == "":
			lost++
			t.Logf("round %d: shows nothing, on record is %q", i, want)
		default:
			stale++
			t.Logf("round %d: shows %q, on record is %q", i, shown, want)
		}
		_, err = e.assets.StoreSQL(ctx, id, "run:three/proxmox#schedule:1", nil, nil)
		require.NoError(t, err)
	}
	assert.Zero(t, lost, "rounds of %d after which SQL that is on record is not shown", rounds)
	assert.Zero(t, stale, "rounds of %d after which another text than the one on record is shown", rounds)
}

// The last pipeline leaves an asset while a person's tag is being written. What people wrote on stays as its last source left it, SQL included.
func TestSQLTester_AnAssetOnlyPeopleWriteOnKeepsItsSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tag := asset.ContributionFields{Tags: []string{"mine"}}
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during the write %v", during), func(t *testing.T) {
			e := newSQLTester(t)
			e.run(t, twoDatabases())
			id := e.view(t, "a").ID
			_, err := e.assets.Contribute(ctx, id, "api:user:1", asset.RoleManual, tag, true)
			require.NoError(t, err)
			leave := func() {
				_, err := e.assets.Withdraw(ctx, id, labWriter)
				require.NoError(t, err)
			}
			repo := &between{PostgresRepository: asset.NewPostgresRepository(e.pool, recorderStub{})}
			if during {
				repo.then = leave
			} else {
				leave()
			}
			for range 2 {
				_, err = asset.NewService(repo).Contribute(ctx, id, "api:user:1", asset.RoleManual, tag, true)
				require.NoError(t, err)
			}
			require.Empty(t, e.recorded(t, "a"))
			assert.Equal(t, "select 1", e.shown(t, "a"))
		})
	}
}

// A person's SQL shows above the pipeline's. The pipeline's own stays on its record while it can't read the view, and shows again when the person's goes.
func TestSQLTester_AnUnreadRunBelowAnotherTextKeepsItsOwn(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	e.run(t, twoDatabases())
	e.says(t, "api:user:1", asset.RoleManual, "a", "select 'theirs'")
	for _, rows := range []int{1, 2, 2} {
		out := e.run(t, shopUnread(rows))
		assert.Empty(t, toldOfSQL(out.Agents))
		assert.Equal(t, "select 'theirs'", e.shown(t, "a"))
		assert.Equal(t, map[string]string{"api:user:1": "select 'theirs'", labWriter: "select 1"}, e.recorded(t, "a"))
	}
	_, err := e.assets.Withdraw(context.Background(), e.view(t, "a").ID, "api:user:1")
	require.NoError(t, err)
	assert.Equal(t, "select 1", e.shown(t, "a"))
}

// One pipeline stores newer texts while the other can't read the views. No text may go, and the next run of the first leaves the newest everywhere.
func TestSQLTester_AnUnreadRunBesideOneThatReads(t *testing.T) {
	t.Parallel()
	e := newSQLTester(t)
	const count = 120
	all := func(pipeline, sql string) oneRun {
		s := source{"shop": {}}
		for i := range count {
			s["shop"][fmt.Sprintf("v%d", i)] = seen{sql, 1}
		}
		r := s.sent("")
		r.Pipeline, r.Owner = pipeline, "schedule:"+pipeline
		return r
	}
	e.make(t, all("blind", "select 'old'"))
	e.make(t, all("reads", "select 'round 0'"))
	for round := 1; round <= 6; round++ {
		text := fmt.Sprintf("select 'round %d'", round)
		var wait sync.WaitGroup
		for _, r := range []oneRun{all("blind", ""), all("reads", text)} {
			wait.Go(func() {
				svc, _, news := runsOn(e.pool)
				_, _, err := makeRun(context.Background(), svc, news, r)
				assert.NoError(t, err)
			})
		}
		wait.Wait()
		shown := map[string]int{}
		for i := range count {
			shown[e.shown(t, fmt.Sprintf("v%d", i))]++
		}
		t.Logf("round %d, right after: %v", round, shown)
		assert.Zero(t, shown[""])
		e.make(t, all("reads", text))
		for i := range count {
			assert.Equal(t, text, e.shown(t, fmt.Sprintf("v%d", i)))
		}
	}
}
