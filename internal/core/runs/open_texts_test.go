package runs

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
)

// pageSource finds one page, and says that it is open when it can tell.
type pageSource struct{ tells bool }

func (pageSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return config, nil
}

func (s pageSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	mrn, name := "mrn://asset/page/confluence/7", "Refunds"
	r := &plugin.DiscoveryResult{
		Assets:        []asset.Asset{{Name: &name, MRN: &mrn, Type: "Page", Providers: []string{"Confluence"}}},
		Documentation: []assetdocs.Documentation{{MRN: mrn, Source: "Confluence", Content: "Within 30 days."}},
	}
	if s.tells {
		r.Statistics = []plugin.Statistic{{AssetMRN: mrn, MetricName: assetdocs.OpenStatistic, Value: 1}}
	}
	return r, nil
}

// Nobody does anything but update: the text opens with the first run of a plugin that marks it.
func TestATextOpensWithTheFirstRunOfAPluginThatMarksIt(t *testing.T) {
	e := newDocsTestEnv(t)
	schedules := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	registry := plugin.NewRegistry()
	schedule, err := schedules.CreateSchedule(t.Context(), "wiki", "atlassian", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	run := func(tells bool) assetdocs.Documentation {
		registry.Replace(pluginsdk.Meta{ID: "atlassian"}, pageSource{tells: tells})
		job, err := schedules.CreateJobRun(t.Context(), &schedule.ID, "scheduler")
		require.NoError(t, err)
		require.NoError(t, newWorker(schedules, e.service, nil, registry, false).executeJob(context.Background(), job))
		got := e.stored(t, "mrn://asset/page/confluence/7")
		require.Len(t, got, 1)
		return got["run:wiki/atlassian|confluence"]
	}

	old := run(false)
	assert.False(t, old.Open())
	d := run(true)
	assert.True(t, d.Open())
	assert.True(t, old.UpdatedAt.Equal(d.UpdatedAt), "without writing the text again")
	d = run(false)
	assert.False(t, d.Open(), "a login that can't tell any more closes it")
}

// recordedMetrics keeps the names of the statistics of assets.
type recordedMetrics struct {
	recorderStub
	names *[]string
}

func (r recordedMetrics) RecordCustomMetrics(_ context.Context, ms []metrics.Metric) error {
	for _, m := range ms {
		*r.names = append(*r.names, m.Name)
	}
	return nil
}

func TestAMarkOpensOnlyTheTextItCameWith(t *testing.T) {
	e := newDocsTestEnv(t)
	var names []string
	e.service.(*service).metricsRecorder = recordedMetrics{names: &names}
	push := func(owner, content string, stats ...StatisticInput) assetdocs.Documentation {
		run, err := e.service.StartRunAs(t.Context(), "wiki", "atlassian", "tester", owner, plugin.RawPluginConfig{})
		require.NoError(t, err)
		_, err = e.service.ProcessEntities(t.Context(), run.RunID, []CreateAssetInput{tableInput("orders"), tableInput("customers")}, nil,
			[]DocumentationInput{{AssetMRN: ordersMRN, Type: "confluence", Content: content}}, stats, nil, "wiki", "atlassian")
		require.NoError(t, err)
		require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
		return e.stored(t, ordersMRN)["run:wiki/atlassian|confluence"]
	}
	open := StatisticInput{AssetMRN: ordersMRN, MetricName: assetdocs.OpenStatistic, Value: 1}
	const theirs, mine = "user:a", "user:b"
	d := push(mine, "mine")
	assert.False(t, d.Open())
	d = push(mine, "mine", StatisticInput{AssetMRN: customersMRN, MetricName: assetdocs.OpenStatistic, Value: 1}, StatisticInput{AssetMRN: ordersMRN, MetricName: assetdocs.OpenStatistic})
	assert.False(t, d.Open(), "the mark of another asset, and one that says no")
	push(theirs, "canary")
	d = push(theirs, "canary 2")
	require.Equal(t, "canary 2", d.Content)
	d = push(mine, "mine", open)
	require.Equal(t, "canary 2", d.Content, "what I send has not changed, so it doesn't replace theirs")
	assert.False(t, d.Open(), "and opens nothing that somebody else's run stored")
	d = push(mine, "mine 2", open, StatisticInput{AssetMRN: ordersMRN, MetricName: "rows", Value: 7})
	assert.Equal(t, "mine 2", d.Content)
	assert.True(t, d.Open())
	assert.Equal(t, []string{"rows"}, names, "a mark is no statistic")
}

func TestACommunityPluginCannotMarkItsTexts(t *testing.T) {
	e := newDocsTestEnv(t)
	const source = "run:wiki/alice:atlassian|confluence"
	require.NoError(t, e.service.(*service).storeDocumentation(t.Context(), ordersMRN, source, "canary", StatusCreated, true))
	for _, d := range e.stored(t, ordersMRN) {
		assert.False(t, d.Open())
	}
	var marked int
	require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT count(*) FROM documentation WHERE open_as_of IS NOT NULL`).Scan(&marked))
	assert.Zero(t, marked)
}
