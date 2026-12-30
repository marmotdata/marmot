package runs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/docs"
)

// The seventh round, by the tester of the sixth: what a person saves on the asset that goes in a merge is on the one that is kept, or the person is told it was not saved.

func TestTester7_SavingOnTheAssetThatGoesInAMerge(t *testing.T) {
	t.Parallel()
	for _, w := range humanWords {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("old"), whTable("new"))
			from, into := e.find(*whTable("old").MRN), e.find(*whTable("new").MRN).ID

			// The merge moves the old MRNs of an asset last, so holding one stops it when all else has been moved.
			e.exec(`INSERT INTO mrn_aliases (alias, kind, entity_id) VALUES ('mrn://asset/table/postgresql/older', 'asset', $1)`, from.ID)
			hold, err := e.db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = hold.Rollback(context.Background()) }()
			tag, err := hold.Exec(t.Context(), `SELECT 1 FROM mrn_aliases WHERE entity_id = $1 FOR UPDATE`, from.ID)
			require.NoError(t, err)
			require.EqualValues(t, 1, tag.RowsAffected())

			merged, saved := make(chan error, 1), make(chan error, 1)
			go func() { _, err := e.assets.Merge(context.Background(), from.ID, into); merged <- err }()
			require.True(t, e.blocked(1, 5*time.Second), "the merge waits")
			go func() { saved <- w.write(e, from) }()
			waits := e.blocked(2, 300*time.Millisecond)
			require.NoError(t, hold.Rollback(t.Context()))
			failed := <-saved
			assert.NoError(t, <-merged, "the merge")
			held := e.count(w.held, into)
			t.Logf("the save waits: %v, its error: %v, on the kept asset: %d", waits, failed, held)
			assert.True(t, failed != nil || held > 0, "saved without an error and gone")
			assert.False(t, deadlocked(failed), "deadlock")
		})
	}
}

func TestTester7_ManySavesOnAssetsThatGo(t *testing.T) {
	t.Parallel()
	// Without the mend about one round in ten lost a save. For the full number: MARMOT_TEST_STRESS_ROUNDS=150 go test -run ManySavesOnAssetsThatGo ./internal/core/runs
	rounds := stressRounds(t, 30)
	e := newWordsEnv(t)
	var mu sync.Mutex
	lost, locks, refused := map[string]int{}, map[string]int{}, map[string]int{}
	for round := range rounds {
		var all []CreateAssetInput
		for i := range humanWords {
			all = append(all, whTable(fmt.Sprintf("old%dx%d", round, i)), whTable(fmt.Sprintf("new%dx%d", round, i)))
		}
		e.run(wordsRun{pipeline: fmt.Sprintf("p%d", round)}, all...)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, w := range humanWords {
			from, into := e.find(*all[2*i].MRN), e.find(*all[2*i+1].MRN).ID
			if round%2 == 0 {
				require.NoError(t, w.write(e, from), "said before too")
			}
			wg.Go(func() {
				var mergeErr, saveErr error
				var both sync.WaitGroup
				both.Go(func() { <-start; _, mergeErr = e.assets.Merge(context.Background(), from.ID, into) })
				late := time.Duration(rand.IntN(12)) * time.Millisecond //nolint:gosec // G404: jitter for a test
				both.Go(func() { <-start; time.Sleep(late); saveErr = w.write(e, from) })
				both.Wait()
				var held int
				err := e.db.QueryRow(context.Background(), w.held, into).Scan(&held)
				mu.Lock()
				defer mu.Unlock()
				assert.NoError(t, err)
				if deadlocked(mergeErr) || deadlocked(saveErr) {
					locks[w.name]++
					for _, err := range []error{mergeErr, saveErr} {
						var pg *pgconn.PgError
						if errors.As(err, &pg) {
							t.Logf("%s: %v, %s, %s", w.name, err, pg.Detail, pg.Where)
						}
					}
				} else {
					assert.NoError(t, mergeErr, w.name)
				}
				if saveErr != nil {
					refused[w.name]++
				} else if mergeErr == nil && held == 0 {
					lost[w.name]++
				}
			})
		}
		close(start)
		wg.Wait()
	}
	t.Logf("refused, of %d each: %v", rounds, refused)
	assert.Empty(t, locks, "deadlocks")
	assert.Empty(t, lost, "saved without an error and gone")
}

// Tags people put on both assets are in one contribution, which the merge joins in one step and moves in a later one.
func TestTester7_ATagOnTheKeptAssetBetweenTheStepsOfAMerge(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	from, into := e.find(*whTable("old").MRN).ID, e.find(*whTable("new").MRN).ID
	require.NoError(t, e.tags("hers")(from))
	e.exec(`INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, '', 'email', true)`, from)

	hold, err := e.db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = hold.Rollback(context.Background()) }()
	tag, err := hold.Exec(t.Context(), `SELECT 1 FROM asset_field_annotations WHERE asset_id = $1 FOR UPDATE`, from)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	merged, saved := make(chan error, 1), make(chan error, 1)
	go func() { _, err := e.assets.Merge(context.Background(), from, into); merged <- err }()
	require.True(t, e.blocked(1, 5*time.Second), "the merge waits")
	go func() { saved <- e.tags("his")(into) }()
	t.Logf("the save waits too: %v", e.blocked(2, 300*time.Millisecond))
	require.NoError(t, hold.Rollback(t.Context()))
	assert.NoError(t, <-saved, "the save")
	assert.NoError(t, <-merged, "the merge")
	assert.Subset(t, e.find(*whTable("new").MRN).Tags, []string{"hers", "his"})
}

// The page is saved in two steps, finding the asset and writing the page, and the merge can finish in between.
func TestTester7_APageForAnAssetThatHasJustGone(t *testing.T) {
	t.Parallel()
	e := newWordsEnv(t)
	e.run(wordsRun{}, whTable("old"), whTable("new"))
	repo := docs.NewPostgresRepository(e.db)
	m, err := repo.ResolveEntity(t.Context(), docs.EntityTypeAsset, *whTable("old").MRN)
	require.NoError(t, err)
	_, err = e.assets.Merge(t.Context(), e.find(*whTable("old").MRN).ID, e.find(*whTable("new").MRN).ID)
	require.NoError(t, err)
	_, err = repo.CreatePage(t.Context(), docs.EntityTypeAsset, m, docs.CreatePageInput{Title: "Mine"}, nil)
	assert.True(t, err != nil || e.count(`SELECT count(*) FROM doc_pages p JOIN assets a ON a.mrn = p.entity_id`) == 1, "saved without an error where nobody sees it")
}
