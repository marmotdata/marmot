package runs

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// Written by a tester who did not write the change: the first run of two pipelines makes assets while two others put the same tags on what they had already sent. Every asset arrives, with its tags.
func TestTester_AFirstRunArrivesWholeBesideRunsThatAddTheSameTags(t *testing.T) {
	e := newWordsEnv(t)
	const assets = 150
	send := func(pipeline string, tags ...string) []string {
		var in []CreateAssetInput
		for i := range assets {
			in = append(in, taggedTable(fmt.Sprintf("%s_%d", pipeline, i), tags...))
		}
		ctx := context.Background()
		run, err := e.svc.StartRunAs(ctx, pipeline, "postgresql", "tester", "", plugin.RawPluginConfig{})
		if !assert.NoError(t, err) {
			return nil
		}
		out, err := e.svc.ProcessEntities(sending(ctx, in), run.RunID, in, nil, nil, nil, nil, pipeline, "postgresql")
		if !assert.NoError(t, err) {
			return nil
		}
		var failed []string
		for _, a := range out.Assets {
			if a.Error != "" {
				failed = append(failed, a.MRN+" "+a.Error)
			}
		}
		assert.NoError(t, e.svc.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
		return failed
	}
	for _, p := range []string{"old1", "old2"} {
		require.Empty(t, send(p))
	}
	var wg sync.WaitGroup
	for _, p := range []string{"old1", "old2", "new1", "new2"} {
		wg.Go(func() {
			failed := send(p, "orders", "daily")
			assert.Empty(t, failed, "%d of %d assets of %s failed", len(failed), assets, p)
		})
	}
	wg.Wait()
	assert.Equal(t, 4*assets, e.count(`SELECT count(*) FROM assets WHERE tags @> '{orders,daily}'`), "assets with their tags")
	assert.Zero(t, e.deadlocks())
}
