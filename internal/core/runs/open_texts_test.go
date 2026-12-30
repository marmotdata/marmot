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
	assert.False(t, old.ReadAt.Before(old.UpdatedAt))
	d := run(true)
	assert.True(t, d.Open())
	assert.True(t, old.UpdatedAt.Equal(d.UpdatedAt), "without writing the text again")
	assert.True(t, d.ReadAt.After(old.ReadAt), "a run that finds the text as it was has read it too")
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

// A page that only some may see by now is no longer found. When Marmot keeps it, as the run may just not have been able to read it, its text closes until a run finds it again.
func TestATextThatARunKeptWithoutFindingItIsClosed(t *testing.T) {
	const space, handbook = "mrn://asset/space/confluence/fin", "mrn://asset/space/confluence/hr"
	pages := []string{"mrn://asset/page/confluence/7", "mrn://asset/page/confluence/8"}
	for name, notRead := range map[string][]NotReadInput{
		"none of its kind":        nil,
		"a part it was kept from": {{Under: space, Reason: "The space answered 403."}},
	} {
		e := newDocsTestEnv(t)
		send := func(found bool, notRead ...NotReadInput) {
			run, err := e.service.StartRunAs(t.Context(), "wiki", "atlassian", "tester", "schedule:1", plugin.RawPluginConfig{})
			require.NoError(t, err)
			var assets []CreateAssetInput
			for _, m := range []string{space, handbook} {
				assets = append(assets, CreateAssetInput{Name: m, MRN: &m, Type: "Space", Providers: []string{"Confluence"}})
			}
			var links []LineageInput
			var docs []DocumentationInput
			var marks []StatisticInput
			for _, m := range pages {
				if found {
					assets = append(assets, CreateAssetInput{Name: m, MRN: &m, Type: "Page", Providers: []string{"Confluence"}})
					links = append(links, LineageInput{Source: space, Target: m, Type: "CONTAINS"})
					docs = append(docs, DocumentationInput{AssetMRN: m, Type: "confluence", Content: "Within 30 days."})
					marks = append(marks, StatisticInput{AssetMRN: m, MetricName: assetdocs.OpenStatistic, Value: 1})
				}
			}
			_, err = e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, assets, links, docs, marks, nil, "wiki", "atlassian", notRead...)
			require.NoError(t, err)
			require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
		}
		for _, step := range []struct {
			found, open bool
		}{{true, true}, {false, false}, {false, false}, {true, true}} {
			if step.found {
				send(true)
			} else {
				send(false, notRead...)
			}
			for _, m := range pages {
				got := e.stored(t, m)
				require.Len(t, got, 1, "%s: the text is kept", name)
				d := got["run:wiki/atlassian|confluence"]
				assert.Equal(t, step.open, d.Open(), "%s: %+v", name, step)
				var searched bool
				require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT `+assetdocs.OpenSQL("w")+` FROM document_words w JOIN assets a ON a.id = w.of_id WHERE a.mrn = $1`, m).Scan(&searched))
				assert.Equal(t, step.open, searched, "%s: %+v", name, step)
			}
		}
	}
}

// Two people run the same pipeline, and the one who can no longer tell who may see the page sends it as it was.
func TestARunThatCannotTellClosesATextWhateverItSays(t *testing.T) {
	e := newDocsTestEnv(t)
	const source = "run:wiki/atlassian|confluence"
	s := e.service.(*service)
	require.NoError(t, s.storeDocumentation(t.Context(), ordersMRN, source, "as one laptop writes it", StatusCreated, true))
	require.NoError(t, s.storeDocumentation(t.Context(), ordersMRN, source, "as the other does", StatusUnchanged, false))
	d := e.stored(t, ordersMRN)[source]
	assert.Equal(t, "as one laptop writes it", d.Content)
	assert.False(t, d.Open())
	require.NoError(t, s.storeDocumentation(t.Context(), ordersMRN, source, "as the other does", StatusUnchanged, true))
	d = e.stored(t, ordersMRN)[source]
	assert.False(t, d.Open(), "a mark opens only the text it came with")
}
