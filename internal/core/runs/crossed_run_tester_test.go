package runs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/plugin"
)

// deadlocks is how often Postgres broke one off in this test's database, also those that only a log would tell of.
func (e *wordsEnv) deadlocks() int {
	// What a session counted is only handed in once it goes.
	e.db.Reset()
	time.Sleep(1500 * time.Millisecond)
	return e.count(`SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`)
}

// Written by a tester who did not write the change: runs send the same assets with new words and edges while people save on them in every way there is.
func TestTester_ARunAndPeopleSavingDoNotLockEachOtherOut(t *testing.T) {
	e := newWordsEnv(t)
	const assets, sent = 12, 6
	send := func(n int) error {
		var in []CreateAssetInput
		var edges []LineageInput
		for i := range assets {
			a := taggedTable(fmt.Sprintf("r%d", i), "raw", fmt.Sprintf("s%d", i%3))
			a.Description = ptr(fmt.Sprintf("version %d", n))
			a.Schema = map[string]interface{}{"columns": fmt.Sprintf(`[{"name":"total","type":"int"},{"name":"c%d","type":"int"}]`, n)}
			in = append(in, a)
			if i > 0 {
				edges = append(edges, LineageInput{Source: *in[(i+n)%i].MRN, Target: *a.MRN, Type: "DEPENDS_ON"})
			}
		}
		ctx := context.Background()
		run, err := e.svc.StartRunAs(ctx, "p", "postgresql", "tester", "", plugin.RawPluginConfig{})
		if err != nil {
			return err
		}
		out, err := e.svc.ProcessEntities(sending(ctx, in), run.RunID, in, edges, nil, nil, nil, "p", "postgresql")
		if err != nil {
			return err
		}
		for _, a := range out.Assets {
			if a.Error != "" {
				return fmt.Errorf("%s: %s", a.MRN, a.Error)
			}
		}
		return e.svc.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, "")
	}
	require.NoError(t, send(0))
	var ids, mrns []string
	for i := range assets {
		a := e.find(*whTable(fmt.Sprintf("r%d", i)).MRN)
		ids, mrns = append(ids, a.ID), append(mrns, *a.MRN)
	}

	ctx, stop := context.WithTimeout(t.Context(), 3*time.Minute)
	defer stop()
	done := make(chan struct{})
	var wg sync.WaitGroup
	saved := make([]map[string]bool, assets)
	var mu sync.Mutex
	for i := range saved {
		saved[i] = map[string]bool{}
	}
	save := func(what string, f func(i, n int) error) {
		wg.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-done:
					return
				default:
				}
				i := (n*7 + len(what)) % assets
				if !assert.NoError(t, f(i, n), what) {
					return
				}
				mu.Lock()
				if what == "tag" || what == "environment" {
					saved[i][fmt.Sprintf("%s %d", what, n%30)] = true
				}
				mu.Unlock()
			}
		})
	}
	save("tag", func(i, n int) error { _, err := e.assets.AddTag(ctx, ids[i], fmt.Sprintf("tag %d", n%30)); return err })
	save("tag on and off", func(i, _ int) error {
		if _, err := e.assets.AddTag(ctx, ids[i], "brief"); err != nil {
			return err
		}
		_, err := e.assets.RemoveTag(ctx, ids[i], "brief")
		return err
	})
	save("environment", func(i, n int) error {
		name := fmt.Sprintf("environment %d", n%30)
		_, err := e.assets.Update(ctx, ids[i], asset.UpdateInput{Environments: map[string]asset.Environment{name: {Name: name}}})
		return err
	})
	save("description", func(i, n int) error {
		_, err := e.assets.Update(ctx, ids[i], asset.UpdateInput{UserDescription: ptr(fmt.Sprint("words ", n))})
		return err
	})
	save("owner", func(i, _ int) error {
		if err := e.teams.AddAssetOwner(ctx, ids[i], "user", anaID); err != nil {
			return err
		}
		return e.teams.RemoveAssetOwner(ctx, ids[i], "user", anaID)
	})
	save("term", func(i, _ int) error { return e.assets.AddTerms(ctx, ids[i], []string{orderID}, "user", anaID) })
	save("page", func(i, _ int) error {
		_, err := e.pages.CreatePage(ctx, docs.EntityTypeAsset, mrns[i], docs.CreatePageInput{Title: "Mine"}, ptr(anaID))
		return err
	})
	save("column", func(i, n int) error {
		return e.columns.SetFieldAnnotation(ctx, ids[i], assetdetail.FieldAnnotationInput{Path: "total", Description: ptr(fmt.Sprint("in pence ", n)), TermIDs: &[]string{orderID}}, "ana")
	})
	for n := range sent {
		assert.NoError(t, send(n+1), "run %d", n+1)
	}
	close(done)
	wg.Wait()

	for i, id := range ids {
		a, err := e.assets.Get(t.Context(), id)
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("version %d", sent), *a.Description)
		for what := range saved[i] {
			if _, env := a.Environments[what]; !env {
				assert.Contains(t, a.Tags, what)
			}
		}
	}
	assert.Zero(t, e.deadlocks(), "deadlocks")
}
