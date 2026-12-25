package runs

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

func shopResult(tables bool) *plugin.DiscoveryResult {
	db, table := "shop", "orders"
	dbMRN, tableMRN := "mrn://asset/database/postgresql/shop", "mrn://asset/table/postgresql/shop.public.orders"
	r := &plugin.DiscoveryResult{Assets: []asset.Asset{{Name: &db, MRN: &dbMRN, Type: "Database", Providers: []string{"PostgreSQL"}}}}
	if tables {
		r.Assets = append(r.Assets, asset.Asset{Name: &table, MRN: &tableMRN, Type: "Table", Providers: []string{"PostgreSQL"}})
		r.Lineage = []lineage.LineageEdge{{Source: dbMRN, Target: tableMRN, Type: "CONTAINS"}}
	}
	return r
}

type testerPipeline struct {
	t         *testing.T
	e         *notReadEnv
	schedules *ScheduleService
	schedule  *Schedule
}

func newTesterPipeline(t *testing.T, id string, results ...*plugin.DiscoveryResult) *testerPipeline {
	t.Helper()
	var features []string
	if strings.HasSuffix(id, "unread") {
		features = []string{plugin.FeatureNotRead}
	}
	e := newNotReadEnv(t)
	schedules := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	meta := pluginsdk.Meta{ID: id, Features: features, AssetSchemas: []pluginsdk.AssetSchema{{DisplayName: "Database"}, {DisplayName: "Table"}}}
	plugin.GetRegistry().Replace(meta, &labSource{results: results})
	schedule, err := schedules.CreateSchedule(context.Background(), "shop "+id, id, map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	return &testerPipeline{t: t, e: e, schedules: schedules, schedule: schedule}
}

func (p *testerPipeline) run() []string { return p.runs().Warnings }

func (p *testerPipeline) runs() *JobRun {
	p.t.Helper()
	ctx := context.Background()
	run, err := p.schedules.CreateJobRun(ctx, &p.schedule.ID, "scheduler")
	require.NoError(p.t, err)
	require.NoError(p.t, newWorker(p.schedules, p.e.service, nil, plugin.GetRegistry(), false).executeJob(ctx, run))
	run, err = p.schedules.GetJobRun(ctx, run.ID)
	require.NoError(p.t, err)
	require.Equal(p.t, JobStatusSucceeded, run.Status)
	return run
}

// A filter that now leaves everything out is why the run found nothing, so the run must not blame the login.
func TestTesterAFilterAddedLaterIsNamedAsTheCause(t *testing.T) {
	p := newTesterPipeline(t, "tester-filter", shopResult(true), shopResult(true))
	assert.Empty(t, p.run())

	_, err := p.e.pool.Exec(context.Background(), `UPDATE ingestion_schedules SET config = '{"filter":{"include":["^sales_"]}}' WHERE id = $1`, p.schedule.ID)
	require.NoError(t, err)
	got := p.run()
	t.Log(got)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "filter")
}

// callout is what runs/[id]/+page.svelte shows for a pipeline with this many runs whose latest is run.
func callout(run *JobRun, runs int) string {
	if (run.FoundNothing || runs == 1) && len(run.Warnings) > 0 {
		return run.Warnings[0]
	}
	return ""
}

func TestTesterAnEmptyDatabaseIsSaidUntilItHoldsSomething(t *testing.T) {
	p := newTesterPipeline(t, "tester-empty-db", shopResult(false), shopResult(false), shopResult(true), shopResult(false), shopResult(false), shopResult(true))
	for i, want := range []string{"but nothing inside", "but nothing inside", "", "kept the 1 asset", "kept the 1 asset", ""} {
		run := p.runs()
		t.Logf("run %d: found nothing %v, warnings %q", i+1, run.FoundNothing, run.Warnings)
		got := callout(run, i+1)
		if want == "" {
			assert.Empty(t, got, "run %d", i+1)
		} else {
			assert.Contains(t, got, want, "run %d", i+1)
		}
		listed, _, err := p.schedules.ListJobRuns(context.Background(), &p.schedule.ID, nil, 1, 0)
		require.NoError(t, err)
		assert.Equal(t, run.FoundNothing, listed[0].FoundNothing, "the page reads the list")
	}
}

// A part the login may never read is the same on every run, and the pipeline is healthy.
func TestTesterAnUnreadPartDoesNotNag(t *testing.T) {
	result := func() *plugin.DiscoveryResult {
		r := shopResult(true)
		r.NotRead = []plugin.NotRead{{Under: "mrn://asset/schema/postgresql/shop.hr", Reason: "The login may not read the schema hr."}}
		return r
	}
	p := newTesterPipeline(t, "tester-unread", result(), result())
	assert.NotEmpty(t, callout(p.runs(), 1), "said once")
	second := p.runs()
	assert.NotEmpty(t, second.Warnings)
	assert.Empty(t, callout(second, 2))
}

// The filter has always left out scratch tables. When the login loses sight of the real ones, the run must still say that it kept them, as the filter is not why they are missing.
func TestTesterTheFilterDoesNotHideWhatWasKept(t *testing.T) {
	table := func(name string) asset.Asset {
		m := "mrn://asset/table/postgresql/" + name
		return asset.Asset{Name: &name, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}}
	}
	p := newTesterPipeline(t, "tester-kept",
		&plugin.DiscoveryResult{Assets: []asset.Asset{table("orders"), table("refunds"), table("tmp_1")}},
		&plugin.DiscoveryResult{Assets: []asset.Asset{table("tmp_1")}})
	_, err := p.e.pool.Exec(context.Background(), `UPDATE ingestion_schedules SET config = '{"filter":{"exclude":["^tmp_"]}}' WHERE id = $1`, p.schedule.ID)
	require.NoError(t, err)
	assert.Empty(t, p.run())
	got := p.run()
	t.Log(got)
	assert.True(t, p.e.has(t, "mrn://asset/table/postgresql/orders"), "kept")
	assert.Contains(t, strings.Join(got, "\n"), "kept the 2 assets")
}

// What the test shows goes through no redaction, unlike a run's warnings.
func TestTesterAConnectionTestNamesOnlyTheHolder(t *testing.T) {
	t.Parallel()
	source := fakeSource{discover: func(context.Context) (*plugin.DiscoveryResult, error) { return shopResult(false), nil }}
	meta := pluginsdk.Meta{AssetSchemas: []pluginsdk.AssetSchema{{DisplayName: "Table"}}}
	got := TestConnection(context.Background(), meta, source, plugin.RawPluginConfig{"password": "shop"}, 0)
	t.Log(got.Warnings)
	require.Len(t, got.Warnings, 1)
}
