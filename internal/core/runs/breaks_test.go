package runs

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// runOnce runs one pipeline of source and returns the job and every end that was heard of. begun is told of the job before it starts.
func runOnce(t *testing.T, svc *ScheduleService, runsSvc Service, source plugin.Source, begun func(id string)) (*JobRun, []*plugin.Run) {
	t.Helper()
	ctx := t.Context()
	heard := &finishes{}
	svc.SetFinishObserver(heard)
	runsSvc.SetFinishObserver(heard)
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: "test-breaks"}, source)
	s := NewScheduler(svc, runsSvc, nil, plugin.GetRegistry(), nil, nil)
	s.ctx, s.cancel = context.WithCancel(context.WithoutCancel(ctx))
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.jobDispatcher() }()
	t.Cleanup(func() { s.cancel(); <-stopped })
	p, err := svc.CreateSchedule(ctx, "breaks", "test-breaks", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	job, err := svc.CreateJobRun(ctx, &p.ID, "scheduler")
	require.NoError(t, err)
	begun(job.ID)
	s.jobQueue <- job
	require.Eventually(t, func() bool { return len(heard.ended()) > 0 && s.activeWorkers.Load() == 0 }, 20*time.Second, 20*time.Millisecond)
	job, err = svc.GetJobRun(ctx, job.ID)
	require.NoError(t, err)
	return job, heard.ended()
}

// deafPages is a broadcaster that breaks once a run is over.
type deafPages struct{ NoopBroadcaster }

func (*deafPages) BroadcastJobRunCompleted(*JobRun) { panic("the row of Ada") }

func TestAFinishedRunStaysAsItEndedWhenTellingPagesPanics(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	svc.SetBroadcaster(&deafPages{})
	source := &gatedSource{}
	source.set(nil, "orders")
	job, ended := runOnce(t, svc, e.service, source, func(string) {})
	assert.Equal(t, JobStatusSucceeded, job.Status)
	require.Len(t, ended, 1)
	assert.Equal(t, plugin.StatusCompleted, ended[0].Status)
	require.NotNil(t, ended[0].Summary)
	assert.Equal(t, 1, ended[0].Summary.AssetsCreated)
}

// cancelsItself is a source whose run somebody cancels just before it breaks.
type cancelsItself struct {
	panickingSource
	cancel func()
}

func (s *cancelsItself) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	s.cancel()
	panic("the row of Ada")
}

func TestACancelledRunThatPanicsStaysCancelled(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	source := &cancelsItself{}
	job, ended := runOnce(t, svc, e.service, source, func(id string) { source.cancel = func() { assert.NoError(t, svc.CancelJobRun(t.Context(), id)) } })
	assert.Equal(t, JobStatusCancelled, job.Status)
	require.Len(t, ended, 1)
	assert.Equal(t, plugin.StatusCancelled, ended[0].Status)
	assert.Empty(t, ended[0].ErrorMessage)
}

// deafToChanges breaks when it hears of one of the new assets.
type deafToChanges struct{ asset.ChangeObserver }

func (deafToChanges) AssetCreated(_ context.Context, a *asset.Asset) {
	if *a.Name == "customers" {
		panic("the row of Ada")
	}
}

func TestAListenerThatPanicsOnAnAssetLeavesTheRunWhole(t *testing.T) {
	pool := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorderStub{}))
	assets.AddChangeObserver(deafToChanges{})
	runsSvc := NewService(NewPostgresRepository(pool), assets, lineage.NewService(lineage.NewPostgresRepository(pool), assets), nil, assetdocs.NewService(assetdocs.NewPostgresRepository(pool)), recorderStub{})
	source := &gatedSource{}
	source.set(nil, "orders", "customers", "payments")
	job, ended := runOnce(t, NewScheduleService(NewSchedulePostgresRepository(pool)), runsSvc, source, func(string) {})
	assert.Equal(t, JobStatusSucceeded, job.Status)
	require.Len(t, ended, 1)
	assert.Equal(t, plugin.StatusCompleted, ended[0].Status)
	assert.Equal(t, 3, ended[0].Summary.AssetsCreated)
}

// deafToDeletions breaks when it hears of an asset that goes.
type deafToDeletions struct{ asset.NotificationObserver }

func (deafToDeletions) OnAssetDeleted(context.Context, *asset.Asset) { panic("the row of Ada") }

func TestAListenerThatPanicsOnAWithdrawnAssetLeavesTheRunWhole(t *testing.T) {
	pool := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorderStub{}))
	assets.SetNotificationObserver(deafToDeletions{})
	e := &docsTestEnv{pool: pool, service: NewService(NewPostgresRepository(pool), assets, lineage.NewService(lineage.NewPostgresRepository(pool), assets), nil, assetdocs.NewService(assetdocs.NewPostgresRepository(pool)), recorderStub{})}
	table := func(name string) CreateAssetInput {
		mrn := "mrn://asset/table/postgresql/" + name
		return CreateAssetInput{Name: name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}}
	}
	e.run(t, "breaks", "schedule:1", []CreateAssetInput{table("orders"), table("customers")}, nil, nil)
	e.run(t, "breaks", "schedule:1", []CreateAssetInput{table("orders")}, nil, nil)
	var names []string
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT array_agg(name) FROM assets WHERE NOT is_stub`).Scan(&names))
	assert.Equal(t, []string{"orders"}, names, "and the asset that is gone went")
}

// noRepository panics whatever it is asked.
type noRepository struct{ ScheduleRepository }

// What looks after runs beside them goes on after a round of it that panics, and does not take a run for lost or unwanted because of it.
func TestTheLoopsBesideARunOutliveAPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := NewScheduleService(noRepository{})
		s := NewScheduler(svc, nil, nil, nil, nil, nil)
		assert.Panics(t, func() { _ = svc.RenewJobRun(t.Context(), "r1") })
		s.checkPendingJobs()
		s.cleanUpLeases()

		ctx, cancel := context.WithCancel(t.Context())
		stopped := func(string) { t.Error("the run was stopped") }
		w := &worker{service: svc, watchInterval: time.Second, renewInterval: time.Second}
		go w.renewRun(ctx, func() { stopped("renewing") }, "r1")
		go w.watchRun(ctx, func(error) { stopped("watching") }, "r1")
		defer svc.KeepIngest(ctx, "r2")()
		time.Sleep(5 * time.Minute)
		cancel()
		synctest.Wait()
	})
}
