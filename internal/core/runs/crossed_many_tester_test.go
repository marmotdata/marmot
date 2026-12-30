package runs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

// Written by a tester who did not write the change: people, pipelines, moves and lineage write at random to a few assets that share tags. No two may lock each other out, and every tag and environment that was saved must be there.
func TestTester_EverythingWritesToAFewAssetsAtOnce(t *testing.T) {
	rounds := stressRounds(t, 10)
	e := newWordsEnv(t)
	x := &index{e: e, rows: map[string]string{}}
	e.assets.SetSearchObserver(x)
	edges := lineage.NewService(lineage.NewPostgresRepository(e.db), e.assets)
	const assets, writers, each = 5, 12, 8
	locks, errs := map[string]int{}, map[string]int{}
	for round := range rounds {
		var in []CreateAssetInput
		for i := range assets {
			in = append(in, taggedTable(fmt.Sprintf("m%d_%d", round, i), "raw", fmt.Sprintf("s%d", i%2)))
		}
		e.run(wordsRun{}, in...)
		ids, mrns := make([]string, assets), make([]string, assets)
		for i := range in {
			ids[i], mrns[i] = e.find(*in[i].MRN).ID, *in[i].MRN
		}
		var mu sync.Mutex
		var wg sync.WaitGroup
		type said struct{ id, tag, env string }
		var kept []said
		for w := range writers {
			wg.Go(func() {
				ctx := context.Background()
				for j := range each {
					at, other := rand.IntN(assets), rand.IntN(assets) //nolint:gosec // only spreads the writers
					id, name := ids[at], fmt.Sprintf("w%d_%d", w, j)
					var what string
					var err error
					var s said
					switch rand.IntN(10) { //nolint:gosec // as above
					case 0, 1:
						what, s = "tag", said{id: id, tag: name}
						_, err = e.assets.AddTag(ctx, id, name)
					case 2, 3:
						what, s = "environment", said{id: id, env: name}
						_, err = e.assets.Update(ctx, id, asset.UpdateInput{Environments: map[string]asset.Environment{name: {Name: name}}})
					case 4:
						what, s = "pipeline", said{id: id, tag: name}
						_, err = e.assets.Contribute(ctx, id, "run:"+name+"/postgresql", asset.RoleNative, asset.ContributionFields{Type: "Table", Name: ptr(name), Tags: []string{name, "s0", "s1"}}, true)
					case 5:
						what = "move"
						err = e.assets.MoveMRN(ctx, id, mrns[at]+"."+name, "renamed")
					case 6:
						what = "owner"
						if err = e.teams.AddAssetOwner(ctx, id, "user", anaID); err == nil {
							err = e.teams.RemoveAssetOwner(ctx, id, "user", anaID)
						}
						if err != nil && !deadlocked(err) {
							err = nil // two may add and take off the one owner at once
						}
					case 7:
						what = "term"
						err = e.assets.AddTerms(ctx, id, []string{orderID}, "user", anaID)
					case 8:
						what = "note"
						_, err = e.notes.Create(ctx, e.ana, notes.CreateInput{Kind: "guide", Title: name + id, Content: "Read this", Links: []knowledge.LinkInput{{TargetID: id}}, Via: "mcp"})
					case 9:
						what = "lineage"
						a, aerr := e.assets.Get(ctx, id)
						b, berr := e.assets.Get(ctx, ids[other])
						if aerr == nil && berr == nil && at != other {
							_, err = edges.CreateDirectLineage(ctx, *a.MRN, *b.MRN, "DIRECT", "")
							if err != nil && !deadlocked(err) {
								err = nil // the MRN may have moved on
							}
						}
					}
					mu.Lock()
					switch {
					case deadlocked(err):
						locks[what]++
					case err != nil:
						errs[what+": "+err.Error()]++
					case s.id != "":
						kept = append(kept, s)
					}
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		for _, s := range kept {
			a, err := e.assets.Get(t.Context(), s.id)
			require.NoError(t, err)
			if s.tag != "" {
				assert.Contains(t, a.Tags, s.tag)
			} else {
				assert.Contains(t, a.Environments, s.env)
			}
		}
		gone, missing, stale := x.differs(ids...)
		assert.Zero(t, gone+missing+stale, "the index in round %d", round)
	}
	assert.Empty(t, locks, "deadlocks")
	assert.Zero(t, e.deadlocks(), "deadlocks, also those only a log would tell of")
	assert.Empty(t, errs)
	// What is counted for the summary still adds up.
	assert.Zero(t, e.count(`SELECT count(*) FROM (SELECT tag, count(*) n FROM asset_tags GROUP BY tag) r FULL JOIN (SELECT key, count FROM summary_counts WHERE dimension = 'tag' AND count <> 0) s ON s.key = r.tag WHERE s.count IS DISTINCT FROM r.n`), "tags counted wrong")
}
