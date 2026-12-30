package runs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

const (
	coreID  = "11111111-1111-1111-1111-111111111111"
	coreKey = "schedule:" + coreID
	other   = "service_account:other"
)

// twoSenders is a catalog with two tables and the pipeline core, which Marmot runs itself.
func twoSenders(t *testing.T) *docsTestEnv {
	t.Helper()
	e := newDocsTestEnv(t)
	_, err := e.pool.Exec(t.Context(), `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ($1, 'core', 'postgresql', '')`, coreID)
	require.NoError(t, err)
	e.run(t, "tables", "", docAssets, nil, nil)
	return e
}

// senders is every link there is as its type, the pipeline shown and the key of who sends it.
func (e *docsTestEnv) senders(t *testing.T) []string {
	t.Helper()
	rows, err := e.pool.Query(t.Context(), `SELECT concat_ws(' ', type, declared_by, COALESCE(sent_by, '')) FROM lineage_edges ORDER BY 1`)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

func (e *docsTestEnv) start(t *testing.T, pipeline, owner string, links ...LineageInput) *plugin.Run {
	t.Helper()
	run, err := e.service.StartRunAs(t.Context(), pipeline, "postgresql", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	if len(links) > 0 {
		_, err = e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, docAssets, links, nil, nil, nil, pipeline, "postgresql")
		require.NoError(t, err)
	}
	return run
}

func (e *docsTestEnv) end(t *testing.T, run *plugin.Run, status plugin.RunStatus) {
	t.Helper()
	require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, status, &plugin.RunSummary{}, "x"))
}

// A run left open under the pipeline's name, which sends nothing, keeps nothing that the pipeline has dropped.
func TestAnOpenRunUnderThePipelinesName(t *testing.T) {
	t.Parallel()
	e := twoSenders(t)
	e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	open := e.start(t, "core", other)
	e.run(t, "core", coreKey, docAssets, nil, nil)
	t.Logf("while it is open: %q", e.senders(t))
	e.end(t, open, plugin.StatusCompleted)
	e.run(t, "core", coreKey, docAssets, nil, nil)
	e.run(t, "core", coreKey, docAssets, nil, nil)
	assert.Empty(t, e.senders(t))
}

// A second run left open under one's own name doesn't keep the pipeline's key on a link that only that sender still says.
func TestAnOpenRunUnderOnesOwnName(t *testing.T) {
	t.Parallel()
	e := twoSenders(t)
	e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	e.run(t, "mine", other, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	e.start(t, "mine", other)
	e.run(t, "core", coreKey, docAssets, nil, nil)
	assert.Equal(t, []string{"FEEDS mine " + other}, e.senders(t))
}

// Nor does a run that somebody never completed under the pipeline's name, which said the same as one of the pipeline's that was cut short.
func TestAnUnfinishedRunBesideOneCutShort(t *testing.T) {
	t.Parallel()
	for _, end := range []plugin.RunStatus{plugin.StatusRunning, plugin.StatusFailed, plugin.StatusCancelled} {
		t.Run(string(end), func(t *testing.T) {
			t.Parallel()
			e := twoSenders(t)
			e.run(t, "core", coreKey, docAssets, nil, nil)
			if run := e.start(t, "core", other, linkOf("FEEDS")); end != plugin.StatusRunning {
				e.end(t, run, end)
			}
			e.end(t, e.start(t, "core", coreKey, linkOf("FEEDS")), plugin.StatusFailed)
			e.run(t, "core", coreKey, docAssets, nil, nil)
			assert.NotContains(t, fmt.Sprint(e.senders(t)), coreKey)
		})
	}
}

func TestARenamedPipeline(t *testing.T) {
	t.Parallel()
	rename := func(t *testing.T, e *docsTestEnv, to string) {
		_, err := e.pool.Exec(t.Context(), `UPDATE ingestion_schedules SET name = $1`, to)
		require.NoError(t, err)
	}
	t.Run("drops a link with its first run under the new name", func(t *testing.T) {
		t.Parallel()
		e := twoSenders(t)
		e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		rename(t, e, "second")
		e.run(t, "second", coreKey, docAssets, nil, nil)
		e.run(t, "second", coreKey, docAssets, nil, nil)
		assert.Empty(t, e.senders(t))
	})
	t.Run("finds nothing with its first run under the new name", func(t *testing.T) {
		t.Parallel()
		for _, found := range [][]CreateAssetInput{nil, docAssets[:1]} {
			e := twoSenders(t)
			e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
			rename(t, e, "second")
			e.run(t, "second", coreKey, found, nil, nil)
			assert.Equal(t, []string{"FEEDS core " + coreKey}, e.senders(t), "%d assets", len(found))
		}
	})
	t.Run("still sends it", func(t *testing.T) {
		t.Parallel()
		e := twoSenders(t)
		e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		rename(t, e, "second")
		e.run(t, "mine", other, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		e.run(t, "mine", other, docAssets, nil, nil)
		assert.Equal(t, []string{"FEEDS core " + coreKey}, e.senders(t))
		e.run(t, "second", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		_, err := e.service.DestroyPipeline(t.Context(), "core")
		require.NoError(t, err)
		assert.Equal(t, []string{"FEEDS second " + coreKey}, e.senders(t))
	})
	t.Run("dropped it under its second name and has a third", func(t *testing.T) {
		t.Parallel()
		e := twoSenders(t)
		e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		rename(t, e, "second")
		e.run(t, "second", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		e.run(t, "second", coreKey, docAssets, nil, nil)
		require.Empty(t, e.senders(t))
		rename(t, e, "third")
		e.run(t, "mine", other, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		e.run(t, "mine", other, docAssets, nil, nil)
		assert.NotContains(t, fmt.Sprint(e.senders(t)), coreKey)
	})
}

func TestARecreatedPipeline(t *testing.T) {
	t.Parallel()
	const again = "33333333-3333-3333-3333-333333333333"
	e := twoSenders(t)
	e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	_, err := e.pool.Exec(t.Context(), `UPDATE ingestion_schedules SET id = $1`, again)
	require.NoError(t, err)
	e.run(t, "core", "schedule:"+again, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	e.run(t, "core", "schedule:"+again, docAssets, nil, nil)
	t.Logf("after the new pipeline of that name dropped it: %q", e.senders(t))
	assert.Empty(t, e.senders(t))
}

// Two assets that had the same link are merged, and the pipeline drops it.
func TestTwoLinksOfMergedAssets(t *testing.T) {
	t.Parallel()
	e := twoSenders(t)
	other := tableInput("other")
	three := append(slices.Clone(docAssets), other)
	links := []LineageInput{linkOf("FEEDS"), {Source: tableMRN("other"), Target: ordersMRN, Type: "FEEDS"}}
	e.run(t, "tables", "", three, nil, nil)
	e.run(t, "core", coreKey, docAssets, links, nil)
	ids := stringsOf(t, e.pool, `SELECT id FROM assets WHERE name IN ('other', 'customers') ORDER BY name`)
	_, err := e.pool.Exec(t.Context(), `SELECT marmot_merge_assets($1, $2)`, ids[1], ids[0])
	require.NoError(t, err)
	e.run(t, "core", coreKey, docAssets, links, nil)
	t.Logf("merged: %q", e.senders(t))
	e.run(t, "core", coreKey, docAssets, nil, nil)
	assert.Empty(t, e.senders(t))
}

// A push may rename an asset again and again, each time leaving a name behind.
func TestAssetsWithManyNames(t *testing.T) {
	t.Parallel()
	const names = 400
	e := twoSenders(t)
	var types []LineageInput
	for i := range 20 {
		types = append(types, linkOf(fmt.Sprintf("R%d", i)))
	}
	e.run(t, "core", coreKey, docAssets, append(types, linkOf("FEEDS")), nil)
	for _, m := range []string{ordersMRN, customersMRN} {
		_, err := e.pool.Exec(t.Context(), `INSERT INTO mrn_aliases (alias, kind, entity_id, reason) SELECT $1 || '-' || n, 'asset', (SELECT id FROM assets WHERE mrn = $1), 'moved' FROM generate_series(1, $2::int) n`, m, names)
		require.NoError(t, err)
	}
	began := time.Now()
	e.run(t, "core", coreKey, docAssets, types, nil)
	t.Logf("dropping one of 21 links between two assets with %d names each: %v", names, time.Since(began).Round(time.Millisecond))
}

// More names than are looked up hide neither what the pipeline still sends nor that it stopped.
func TestMoreNamesThanAreLookedUp(t *testing.T) {
	t.Parallel()
	e := twoSenders(t)
	e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	for _, m := range []string{ordersMRN, customersMRN} {
		_, err := e.pool.Exec(t.Context(), `INSERT INTO mrn_aliases (alias, kind, entity_id, reason) SELECT $1 || '-' || n, 'asset', (SELECT id FROM assets WHERE mrn = $1), 'moved' FROM generate_series(1, 50) n`, m)
		require.NoError(t, err)
	}
	hidden := []LineageInput{{Source: customersMRN + "-7", Target: ordersMRN + "-7", Type: "FEEDS"}}
	if linkOf("FEEDS").Source == ordersMRN {
		hidden[0].Source, hidden[0].Target = ordersMRN+"-7", customersMRN+"-7"
	}
	e.run(t, "mine", other, docAssets, hidden, nil)
	e.run(t, "mine", other, docAssets, nil, nil)
	// Its declarer is only put right when core runs again, so the name mustn't let anybody delete it.
	_, err := e.service.DestroyPipeline(t.Context(), "mine")
	require.NoError(t, err)
	left := e.senders(t)
	t.Logf("after mine is destroyed: %q", left)
	require.Len(t, left, 1)
	require.True(t, strings.HasPrefix(left[0], "FEEDS ") && strings.HasSuffix(left[0], " "+coreKey), left[0])
	e.run(t, "core", coreKey, docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	require.Equal(t, []string{"FEEDS core " + coreKey}, e.senders(t))
	e.run(t, "core", coreKey, docAssets, nil, nil)
	assert.NotContains(t, fmt.Sprint(e.senders(t)), coreKey)
}

// linkSenders is a pipeline of Marmot's and somebody who may only push, on a pair of their own.
type linkSenders struct {
	*pairOf
	id   string
	open []*plugin.Run
	did  []string
	// last is what core's last run sent, however it ended, and since what its last completed run and all those after it did.
	last, since []string
}

func (a *linkSenders) push(ctx context.Context, pipeline, owner string, types []string, end plugin.RunStatus) error {
	run, err := a.e.service.StartRunAs(ctx, pipeline+a.n, "postgresql", "tester", owner, plugin.RawPluginConfig{})
	if err != nil {
		return err
	}
	var links []LineageInput
	for _, kind := range types {
		links = append(links, LineageInput{Source: a.source, Target: a.target, Type: kind})
	}
	if end != plugin.StatusRunning || len(types) > 0 {
		if _, err := a.e.service.ProcessEntities(ReadInFull(ctx), run.RunID, a.assets, links, nil, nil, nil, pipeline+a.n, "postgresql"); err != nil {
			return err
		}
	}
	if end == plugin.StatusRunning {
		a.open = append(a.open, run)
		return nil
	}
	return a.e.service.CompleteRun(ctx, run.RunID, end, &plugin.RunSummary{}, "x")
}

func (a *linkSenders) step(ctx context.Context, rnd *rand.Rand) error {
	pick := func(of ...[]string) []string { return of[rnd.IntN(len(of))] }
	ends := []plugin.RunStatus{plugin.StatusCompleted, plugin.StatusCompleted, plugin.StatusCompleted, plugin.StatusFailed, plugin.StatusCancelled}
	end := ends[rnd.IntN(len(ends))]
	key := "schedule:" + a.id
	switch rnd.IntN(8) {
	case 0, 1, 2:
		types := pick(nil, []string{"FEEDS"}, []string{"FEEDS"}, []string{"FEEDS", "DEPLOYS"}, []string{"DEPLOYS"})
		a.did = append(a.did, fmt.Sprintf("core sends %v and is %s", types, end))
		if a.last = types; end == plugin.StatusCompleted {
			a.since = nil
		}
		a.since = append(a.since, types...)
		return a.push(ctx, "core", key, types, end)
	case 3, 4, 5:
		types := pick(nil, []string{"feeds"}, []string{"FEEDS"}, []string{"FEEDS", "DEPLOYS"}, []string{"REFERENCES"})
		pipeline, owner := []string{"core", "mine", "mine"}[rnd.IntN(3)], []string{other, other + "/zone"}[rnd.IntN(2)]
		if rnd.IntN(3) == 0 {
			end = plugin.StatusRunning
		}
		a.did = append(a.did, fmt.Sprintf("%s as %s sends %v and is %s", owner, pipeline, types, end))
		return a.push(ctx, pipeline, owner, types, end)
	case 6:
		if len(a.open) == 0 {
			return nil
		}
		run := a.open[0]
		a.open = a.open[1:]
		a.did = append(a.did, fmt.Sprintf("the open run of %s is %s", strings.TrimSuffix(run.PipelineName, a.n), end))
		return a.e.service.CompleteRun(ctx, run.RunID, end, &plugin.RunSummary{}, "x")
	}
	a.did = append(a.did, "mine is destroyed")
	_, err := a.e.service.DestroyPipeline(ctx, "mine"+a.n)
	return err
}

// wrong is what of the links isn't as core left it. What a run dropped that didn't complete may be core's again until its next completed one.
func (a *linkSenders) wrong(ctx context.Context) (string, error) {
	links, err := a.stored(ctx)
	if err != nil {
		return "", err
	}
	key := "schedule:" + a.id
	for _, kind := range []string{"FEEDS", "DEPLOYS", "REFERENCES"} {
		said, may := slices.Contains(a.last, kind), slices.Contains(a.since, kind)
		link, there := links[kind]
		switch {
		case said && !there:
			return kind + " vanished", nil
		case said && link[1] != key:
			return kind + " lost its key", nil
		case !said && !may && link[1] == key:
			return kind + " has the key of a pipeline that dropped it", nil
		}
	}
	for kind := range links {
		if !slices.Contains([]string{"FEEDS", "DEPLOYS", "REFERENCES"}, kind) {
			return kind + " is a type nobody sent", nil
		}
	}
	return "", nil
}

// Whatever somebody does who may only push, what core says stays with its key, and what it dropped doesn't have it.
func TestAnyOrderOfTwoSenders(t *testing.T) {
	t.Parallel()
	const orders, steps = 400, 9
	e := newDocsTestEnv(t)
	pairs := make([]*linkSenders, orders)
	var all []CreateAssetInput
	for i := range pairs {
		n := fmt.Sprintf("-%d", i)
		p := &pairOf{e: e, n: n, assets: []CreateAssetInput{tableInput("from" + n), tableInput("to" + n)}, source: tableMRN("from" + n), target: tableMRN("to" + n)}
		pairs[i], all = &linkSenders{pairOf: p, id: uuid.NewString()}, append(all, p.assets...)
		_, err := e.pool.Exec(t.Context(), `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ($1, $2, 'postgresql', '')`, pairs[i].id, "core"+n)
		require.NoError(t, err)
	}
	e.run(t, "tables", "", all, nil, nil)
	g, ctx := errgroup.WithContext(t.Context())
	g.SetLimit(8)
	found := make([]string, orders)
	for i, a := range pairs {
		g.Go(func() error {
			rnd := rand.New(rand.NewPCG(uint64(i), 7)) //nolint:gosec // a repeatable test
			for range steps {
				if err := a.step(ctx, rnd); err != nil {
					return fmt.Errorf("%v: %w", a.did, err)
				}
				wrong, err := a.wrong(ctx)
				if err != nil {
					return err
				}
				if wrong != "" {
					found[i] = wrong
					return nil
				}
			}
			// Whatever is left open, a completed run of core's that sends nothing takes its key off everything.
			a.did, a.last, a.since = append(a.did, "at last core sends [] and is completed"), nil, nil
			if err := a.push(ctx, "core", "schedule:"+a.id, nil, plugin.StatusCompleted); err != nil {
				return err
			}
			wrong, err := a.wrong(ctx)
			found[i] = wrong
			return err
		})
	}
	require.NoError(t, g.Wait())
	kinds, shortest := map[string]int{}, map[string]*linkSenders{}
	for i, wrong := range found {
		if wrong == "" {
			continue
		}
		kinds[wrong]++
		if s := shortest[wrong]; s == nil || len(pairs[i].did) < len(s.did) {
			shortest[wrong] = pairs[i]
		}
	}
	for wrong, n := range kinds {
		assert.Failf(t, wrong, "%d times, such as %s", n, strings.Join(shortest[wrong].did, "; "))
	}
}

var _ = lineage.SentBySchedule
