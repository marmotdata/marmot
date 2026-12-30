package runs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/docs"
)

// The sixth round, by a tester who wrote neither the change nor the earlier rounds: the locks of a merge, and the search index beside them.

// blocked waits until n sessions of this database wait for a lock, and reports whether they came to.
func (e *wordsEnv) blocked(n int, within time.Duration) bool {
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if e.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) >= n {
			return true
		}
	}
	return false
}

// A person saves on the asset that is kept while the other is merged into it: both must go through, whatever the moment.
func TestTester6_SavingOnTheKeptAssetDuringAMerge(t *testing.T) {
	t.Parallel()
	note := func(e *wordsEnv, id string, terms *[]string) error {
		return e.columns.SetFieldAnnotation(context.Background(), id, assetdetail.FieldAnnotationInput{Path: "total", Description: ptr("In pence"), TermIDs: terms}, "ana")
	}
	for _, c := range []struct {
		name  string
		write func(e *wordsEnv, id string) error
		held  string
	}{
		{"a tag", func(e *wordsEnv, id string) error { return e.tags("mine")(id) }, `asset_contributions WHERE writer = 'ui' AND asset_id = $1`},
		{"an owner", func(e *wordsEnv, id string) error {
			return e.teams.AddAssetOwner(context.Background(), id, "user", anaID)
		}, `asset_owners WHERE asset_id = $1`},
		{"a term", func(e *wordsEnv, id string) error {
			return e.assets.AddTerms(context.Background(), id, []string{orderID}, "user", anaID)
		}, `asset_terms WHERE asset_id = $1`},
		{"a column note", func(e *wordsEnv, id string) error { return note(e, id, nil) }, `asset_field_annotations WHERE asset_id = $1`},
		{"a pipeline's first write", func(e *wordsEnv, id string) error {
			return e.contributes("run:late/postgresql", asset.ContributionFields{Type: "Table", Tags: []string{"late"}})(id)
		}, `asset_contributions WHERE writer = 'run:late/postgresql' AND asset_id = $1`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("old"), whTable("new"))
			from, into := e.find(*whTable("old").MRN).ID, e.find(*whTable("new").MRN).ID
			require.NoError(t, c.write(e, from))

			// Another session holds a row the merge moves, so the merge stands still in the middle.
			hold, err := e.db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = hold.Rollback(context.Background()) }()
			tag, err := hold.Exec(t.Context(), `SELECT 1 FROM `+c.held+` FOR UPDATE`, from)
			require.NoError(t, err)
			require.EqualValues(t, 1, tag.RowsAffected())

			merged, saved := make(chan error, 1), make(chan error, 1)
			go func() { _, err := e.assets.Merge(context.Background(), from, into); merged <- err }()
			require.True(t, e.blocked(1, 5*time.Second), "the merge waits")
			go func() { saved <- c.write(e, into) }()
			t.Logf("the save waits too: %v", e.blocked(2, 300*time.Millisecond))
			require.NoError(t, hold.Rollback(t.Context()))
			assert.NoError(t, <-saved, "the save")
			assert.NoError(t, <-merged, "the merge")
		})
	}
}

// index keeps what a search would find, reading Postgres again at each event as the real one does.
type index struct {
	mu   sync.Mutex
	e    *wordsEnv
	rows map[string]string
}

const indexed = `SELECT entity_id, concat_ws('|', name, description, array_to_string(ARRAY(SELECT unnest(tags) ORDER BY 1), ','), mrn, search_text::text) FROM search_index WHERE type = 'asset'`

func (x *index) read(ctx context.Context, id string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	rows, err := x.e.db.Query(ctx, indexed+` AND entity_id = $1`, id)
	if err != nil {
		panic(err)
	}
	defer rows.Close()
	delete(x.rows, id)
	for rows.Next() {
		var id, row string
		if err := rows.Scan(&id, &row); err != nil {
			panic(err)
		}
		x.rows[id] = row
	}
}
func (x *index) OnEntityChanged(_ context.Context, _, id string) { x.read(context.Background(), id) }
func (x *index) OnEntityDeleted(_ context.Context, _, id string) { x.read(context.Background(), id) }

func (x *index) differs(ids ...string) (gone, missing, stale int) {
	x.e.t.Helper()
	real := map[string]string{}
	rows, err := x.e.db.Query(x.e.t.Context(), indexed+` AND entity_id = ANY($1)`, ids)
	require.NoError(x.e.t, err)
	defer rows.Close()
	for rows.Next() {
		var id, row string
		require.NoError(x.e.t, rows.Scan(&id, &row))
		real[id] = row
	}
	for _, id := range ids {
		was, in := x.rows[id]
		is, there := real[id]
		switch {
		case in && !there:
			gone++
		case !in && there:
			missing++
		case was != is:
			stale++
			x.e.t.Logf("the index has %q, Postgres %q", was, is)
		}
	}
	return gone, missing, stale
}

// stressRounds is how often a test of many writers at once goes round, which MARMOT_TEST_STRESS_ROUNDS sets.
func stressRounds(t *testing.T, usual int) int {
	t.Helper()
	v := os.Getenv("MARMOT_TEST_STRESS_ROUNDS")
	if v == "" {
		return usual
	}
	rounds, err := strconv.Atoi(v)
	require.NoError(t, err)
	return rounds
}

// Everything that locks an asset meets on two assets that are merged both ways.
func TestTester6_TwoAssetsMergedBothWaysWhileAllElseWrites(t *testing.T) {
	t.Parallel()
	// The lock this test was written for failed about one round in eight. For the full number: MARMOT_TEST_STRESS_ROUNDS=300 go test -run TwoAssetsMergedBothWays ./internal/core/runs
	rounds := stressRounds(t, 40)
	type op struct {
		what string
		do   func(ctx context.Context, e *wordsEnv, id, mrn string) error
	}
	p := WriterKey("p", "postgresql", "")
	quiet := []op{
		{"withdraw", func(ctx context.Context, e *wordsEnv, id, _ string) error {
			_, err := e.assets.Withdraw(ctx, id, p)
			return err
		}},
		{"page", func(ctx context.Context, e *wordsEnv, _, mrn string) error {
			_, err := e.pages.CreatePage(ctx, docs.EntityTypeAsset, mrn, docs.CreatePageInput{Title: "Mine"}, ptr(anaID))
			return err
		}},
		{"tag off", func(ctx context.Context, e *wordsEnv, id, _ string) error {
			_, err := e.assets.RemoveTag(ctx, id, "raw")
			return err
		}},
		{"pipeline", func(ctx context.Context, e *wordsEnv, id, _ string) error {
			_, err := e.assets.Contribute(ctx, id, p, asset.RoleNative, asset.ContributionFields{Name: ptr("n"), Type: "Table", Tags: []string{"raw", "sent"}}, true)
			return err
		}},
		{"description", func(ctx context.Context, e *wordsEnv, id, _ string) error {
			_, err := e.assets.Update(ctx, id, asset.UpdateInput{UserDescription: ptr("mine " + id)})
			return err
		}},
		{"drop fields", func(ctx context.Context, e *wordsEnv, id, _ string) error {
			return e.assets.DropContributedFields(ctx, id, []string{p, "ui"}, []string{"description"})
		}},
	}
	tag := op{"tag on", func(ctx context.Context, e *wordsEnv, id, _ string) error {
		_, err := e.assets.AddTag(ctx, id, "mine "+id)
		return err
	}}
	for _, c := range []struct {
		name  string
		ops   []op
		merge bool
	}{
		{"without a merge", append(slices.Clone(quiet), tag), false},
		{"with merges and no new row", quiet, true},
		{"with merges and tags", append(slices.Clone(quiet), tag), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newWordsEnv(t)
			x := &index{e: e, rows: map[string]string{}}
			e.assets.SetSearchObserver(x)
			locks, errs, lost := map[string]int{}, map[string]int{}, map[string]int{}
			var gone, missing, stale int
			for round := range rounds {
				a, b := taggedTable(fmt.Sprintf("a%d", round), "raw"), taggedTable(fmt.Sprintf("b%d", round), "raw")
				e.run(wordsRun{}, a, b)
				ids := []string{e.find(*a.MRN).ID, e.find(*b.MRN).ID}
				var mu sync.Mutex
				var wg sync.WaitGroup
				start, good := make(chan struct{}), map[string]bool{}
				do := func(what, id string, f func(ctx context.Context) error) {
					wg.Go(func() {
						<-start
						err := f(context.Background())
						mu.Lock()
						defer mu.Unlock()
						switch {
						case deadlocked(err):
							locks[what]++
						case err != nil:
							errs[what+": "+strings.NewReplacer(ids[0], "ID", ids[1], "ID").Replace(errors.Unwrap(fmt.Errorf("%w", err)).Error())]++
						default:
							good[what+id] = true
						}
					})
				}
				for i, in := range []CreateAssetInput{a, b} {
					for _, o := range c.ops {
						do(o.what, ids[i], func(ctx context.Context) error { return o.do(ctx, e, ids[i], *in.MRN) })
					}
					if c.merge {
						do("merge", ids[i], func(ctx context.Context) error { _, err := e.assets.Merge(ctx, ids[i], ids[1-i]); return err })
					}
				}
				close(start)
				wg.Wait()
				// A description saved on the asset that is kept replaces what a merge has just brought over, so one of two is enough.
				if (good["description"+ids[0]] || good["description"+ids[1]]) && e.count(`SELECT count(*) FROM assets WHERE id = ANY($1) AND user_description LIKE '%mine%'`, ids) == 0 {
					lost["description"]++
				}
				for _, id := range ids {
					if good["tag on"+id] && e.count(`SELECT count(*) FROM assets WHERE id = ANY($1) AND $2 = ANY(tags)`, ids, "mine "+id) == 0 {
						lost["tag"]++
					}
				}
				g, m, s := x.differs(ids...)
				gone, missing, stale = gone+g, missing+m, stale+s
			}
			for _, k := range slices.Sorted(maps.Keys(errs)) {
				t.Logf("%4d %s", errs[k], k)
			}
			t.Logf("index: %d gone but found, %d there but not found, %d out of date", gone, missing, stale)
			assert.Empty(t, locks, "deadlocks in %d rounds", rounds)
			assert.Empty(t, lost, "saved without an error and gone")
			assert.Zero(t, gone, "gone and still in the index")
			assert.Zero(t, missing, "kept and not in the index")
			assert.Zero(t, stale, "out of date in the index")
		})
	}
}
