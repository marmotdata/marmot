package asset

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Written by a tester who did not write the change: assets that share a few types, providers and tags are made, changed, hidden, shown and deleted at once. Nobody may be locked out, and the totals come out as a count of what is left.
func TestTester_TheTotalsStayRightWhileAssetsAreMadeChangedAndDeletedAtOnce(t *testing.T) {
	db := pgtest.TempDB(t)
	s := NewService(NewPostgresRepository(db, quietRecorder{}))
	const writers, each = 10, 60
	some := func(of ...string) []string {
		of = slices.Clone(of)
		rand.Shuffle(len(of), func(i, j int) { of[i], of[j] = of[j], of[i] })
		return of[:1+rand.IntN(len(of))] //nolint:gosec // only spreads the writers
	}
	var mu sync.Mutex
	locked := map[string]int{}
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			ctx := context.Background()
			var ids []string
			for i := range each {
				tags, kind, provider := some("a", "b", "c", "d", "e", "f"), some("Table", "View", "Topic")[0], some("PostgreSQL", "MySQL", "Kafka")[:1]
				what, err := "make", error(nil)
				switch n := rand.IntN(10); { //nolint:gosec // as above
				case len(ids) < 3 || n < 2:
					name := fmt.Sprintf("t%d_%d", w, i)
					mrn := "mrn://asset/table/postgresql/" + name
					var made *Asset
					if made, err = s.Create(ctx, CreateInput{Name: &name, MRN: &mrn, Type: kind, Providers: provider, Tags: tags, CreatedBy: "p", Writer: "run:p/postgresql", Role: RoleNative}); err == nil {
						ids = append(ids, made.ID)
					}
				case n < 7:
					what = "change"
					_, err = s.Contribute(ctx, ids[rand.IntN(len(ids))], "run:p/postgresql", RoleNative, ContributionFields{Type: kind, Providers: provider, Tags: tags}, true) //nolint:gosec // as above
				case n < 9:
					what = "hide or show"
					_, err = db.Exec(ctx, `UPDATE assets SET is_stub = NOT is_stub WHERE id = $1`, ids[0])
				default:
					what, err = "delete", s.Delete(ctx, ids[0])
					ids = ids[1:]
				}
				var pg *pgconn.PgError
				if errors.As(err, &pg) && pg.Code == "40P01" {
					mu.Lock()
					locked[what]++
					mu.Unlock()
				} else {
					assert.NoError(t, err, what)
				}
			}
		})
	}
	wg.Wait()
	assert.Empty(t, locked, "deadlocks in %d writes", writers*each)
	rows, err := db.Query(t.Context(), `
		WITH really AS (
			SELECT 'entity_type' AS dimension, 'asset' AS key FROM assets WHERE NOT is_stub
			UNION ALL SELECT 'type', type FROM assets WHERE NOT is_stub
			UNION ALL SELECT 'provider', unnest(providers) FROM assets WHERE NOT is_stub
			UNION ALL SELECT 'tag', unnest(tags) FROM assets WHERE NOT is_stub
		), counted AS (SELECT dimension, key, count(*) AS n FROM really GROUP BY 1, 2)
		SELECT concat_ws(' ', dimension, key, 'is', COALESCE(c.n, 0), 'and the total says', s.count) FROM counted c
		FULL JOIN (SELECT * FROM summary_counts WHERE count <> 0 AND (dimension <> 'entity_type' OR key = 'asset')) s USING (dimension, key)
		WHERE c.n IS DISTINCT FROM s.count`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var wrong string
		require.NoError(t, rows.Scan(&wrong))
		t.Error(wrong)
	}
	require.NoError(t, rows.Err())
}
