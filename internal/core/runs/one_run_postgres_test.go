package runs

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// gatedSource finds what the source holds when it is asked, and answers once its gate is open.
type gatedSource struct {
	mu     sync.Mutex
	tables []string
	asked  int
	gate   chan struct{}
}

func (s *gatedSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (s *gatedSource) Discover(ctx context.Context, _ plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	s.mu.Lock()
	s.asked++
	tables, gate := slices.Clone(s.tables), s.gate
	s.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	found := &plugin.DiscoveryResult{}
	for _, name := range tables {
		mrn := "mrn://asset/table/postgresql/" + name
		found.Assets = append(found.Assets, asset.Asset{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}})
	}
	return found, nil
}

func (s *gatedSource) set(gate chan struct{}, tables ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate, s.tables = gate, tables
}

// gateNow is the gate of the run that is being read.
func (s *gatedSource) gateNow() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gate
}

func (s *gatedSource) timesAsked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

func TestAPipelineRunsOnceAtATimeOnTwoServers(t *testing.T) {
	e := newDocsTestEnv(t)
	ctx := t.Context()
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	source := &gatedSource{}
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: "test-one-run"}, source)
	plugin.GetLoadState().MarkReady()
	for range 2 {
		// The runs here take longer than the lease, which a server that is there renews.
		s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, &SchedulerConfig{DB: e.pool, SchedulerInterval: 100 * time.Millisecond, LeaseExpiry: time.Second, ClaimExpiry: 100 * time.Millisecond})
		require.NoError(t, s.Start(context.WithoutCancel(ctx)))
		t.Cleanup(s.Stop)
	}
	p, err := svc.CreateSchedule(ctx, "one-run", "test-one-run", map[string]any{}, "0 2 * * *", true, false, false, nil)
	require.NoError(t, err)
	statuses := func() []string {
		all, _, err := svc.ListJobRuns(ctx, &p.ID, nil, 10, 0)
		require.NoError(t, err)
		var is []string
		for _, r := range all {
			is = append(is, r.Status)
		}
		return is
	}
	due := func() { require.NoError(t, svc.UpdateScheduleNextRun(ctx, p.ID, time.Now().Add(-time.Second))) }
	soon := func(what string, holds func() bool) {
		require.Eventually(t, holds, 20*time.Second, 20*time.Millisecond, what)
	}

	slow := make(chan struct{})
	source.set(slow, "orders")
	due()
	soon("the slow run asks the source", func() bool { return source.timesAsked() == 1 })
	source.set(nil, "orders", "customers")
	due()
	soon("the scheduled run is put off to its next time", func() bool {
		now, err := svc.GetSchedule(ctx, p.ID)
		return err == nil && now.NextRunAt.After(time.Now())
	})
	_, err = svc.CreateJobRun(ctx, &p.ID, "somebody")
	require.ErrorIs(t, err, ErrJobRunGoing)
	time.Sleep(2 * time.Second)
	assert.Equal(t, []string{JobStatusRunning}, statuses(), "skipped, not queued, and still held by the server that runs it")

	close(slow)
	soon("the slow run ends", func() bool { return slices.Equal(statuses(), []string{JobStatusSucceeded}) })
	due()
	soon("the next one runs", func() bool {
		return slices.Equal(statuses(), []string{JobStatusSucceeded, JobStatusSucceeded})
	})
	var tables int
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM assets WHERE name IN ('orders', 'customers')`).Scan(&tables))
	assert.Equal(t, 2, tables)
}

func TestOnlyOneOfManyRunsAskedForAtOnceIsMade(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	p, err := svc.CreateSchedule(ctx, "asked-at-once", "postgresql", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	for range 20 {
		errs, begin := make(chan error, 8), make(chan struct{})
		for range 8 {
			go func() { <-begin; _, err := svc.CreateJobRun(ctx, &p.ID, "somebody"); errs <- err }()
		}
		close(begin)
		made := 0
		for range 8 {
			if err := <-errs; err == nil {
				made++
			} else {
				assert.ErrorIs(t, err, ErrJobRunGoing)
			}
		}
		require.Equal(t, 1, made)
		_, err := svc.CancelScheduleJobRuns(ctx, p.ID)
		require.NoError(t, err)
	}
	_, err = svc.CreateJobRun(ctx, &p.ID, "somebody")
	require.NoError(t, err)

	other, err := svc.CreateSchedule(ctx, "another", "postgresql", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	_, err = svc.CreateJobRun(ctx, &other.ID, "somebody")
	require.NoError(t, err, "one pipeline never holds up another")
}

func TestARunWhoseServerStoppedHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	ctx := t.Context()
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil)
	p, err := svc.CreateSchedule(ctx, "server-stopped", "postgresql", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)

	for _, cancelled := range []bool{false, true} {
		job, err := svc.CreateJobRun(ctx, &p.ID, "scheduler")
		require.NoError(t, err)
		require.NoError(t, svc.StartJobRun(ctx, job.ID))
		run, err := e.service.StartRunAs(ctx, p.Name, p.PluginID, "scheduler", "schedule:"+p.ID, nil)
		require.NoError(t, err)
		require.NoError(t, svc.SetJobRunPluginRunID(ctx, job.ID, run.ID))
		require.NoError(t, svc.BeginJobRunWrite(ctx, job.ID))
		status := JobStatusFailed
		if cancelled {
			require.NoError(t, svc.CancelJobRun(ctx, job.ID))
			status = JobStatusCancelled
		}

		s.endAbandonedRuns(ctx)
		_, err = svc.CreateJobRun(ctx, &p.ID, "somebody")
		require.ErrorIs(t, err, ErrJobRunGoing, "its server may still be there and writing")

		_, err = e.pool.Exec(ctx, `UPDATE ingestion_job_runs SET updated_at = NOW() - INTERVAL '6 minutes' WHERE id = $1`, job.ID)
		require.NoError(t, err)
		s.endAbandonedRuns(ctx)
		job, err = svc.GetJobRun(ctx, job.ID)
		require.NoError(t, err)
		assert.Equal(t, status, job.Status)
		if !cancelled {
			require.NotNil(t, job.ErrorMessage)
			assert.Equal(t, abandonedRun, *job.ErrorMessage)
		}
		run, err = e.service.GetRun(ctx, run.ID)
		require.NoError(t, err)
		assert.Equal(t, plugin.RunStatus(status), run.Status)
	}
	_, err = svc.CreateJobRun(ctx, &p.ID, "somebody")
	require.NoError(t, err)
}

// startServer has a scheduler of its own run the pipelines, which looks for abandoned runs all the time.
func startServer(t *testing.T, e *docsTestEnv, svc *ScheduleService, lease time.Duration) *Scheduler {
	t.Helper()
	plugin.GetLoadState().MarkReady()
	s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, &SchedulerConfig{DB: e.pool, SchedulerInterval: 100 * time.Millisecond, LeaseExpiry: lease, ClaimExpiry: 50 * time.Millisecond})
	require.NoError(t, s.Start(context.WithoutCancel(t.Context())))
	return s
}

// running starts a run whose plugin does not answer, and waits until it is asked.
func running(t *testing.T, e *docsTestEnv, svc *ScheduleService, pluginID string) (*Schedule, *JobRun, *gatedSource) {
	t.Helper()
	source := &gatedSource{gate: make(chan struct{}), tables: []string{"orders"}}
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID}, source)
	p, err := svc.CreateSchedule(t.Context(), pluginID, pluginID, map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	job, err := svc.CreateJobRun(t.Context(), &p.ID, "somebody")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return source.timesAsked() == 1 }, 20*time.Second, 20*time.Millisecond)
	return p, job, source
}

func (e *docsTestEnv) sleptFor(t *testing.T, jobID, long string) {
	t.Helper()
	_, err := e.pool.Exec(t.Context(), `UPDATE ingestion_job_runs SET updated_at = NOW() - $2::interval WHERE id = $1`, jobID, long)
	require.NoError(t, err)
}

func TestAServerNeverEndsARunOfItsOwn(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := startServer(t, e, svc, 5*time.Minute)
	t.Cleanup(s.Stop)
	_, job, source := running(t, e, svc, "test-own-run")
	orphan, err := svc.CreateSchedule(t.Context(), "orphan", "postgresql", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	left := &JobRun{}
	require.NoError(t, e.pool.QueryRow(t.Context(), `INSERT INTO ingestion_job_runs (schedule_id, status, updated_at) VALUES ($1, 'running', NOW() - INTERVAL '1 hour') RETURNING id`, orphan.ID).Scan(&left.ID))
	run, err := e.service.StartRunAs(t.Context(), "by-hand", "postgresql", "somebody", "user:1", nil)
	require.NoError(t, err)
	cli, err := svc.CreateCLIJobRun(t.Context(), "by-hand", "postgresql", run.ID, "somebody")
	require.NoError(t, err)
	e.sleptFor(t, job.ID, "1 hour")
	e.sleptFor(t, cli.ID, "1 hour")

	status := func(id string) string {
		is, err := svc.GetJobRun(t.Context(), id)
		require.NoError(t, err)
		return is.Status
	}
	require.Eventually(t, func() bool { return status(left.ID) == JobStatusFailed }, 20*time.Second, 20*time.Millisecond, "one nobody is at is ended without being asked for")
	time.Sleep(300 * time.Millisecond)
	assert.Equal(t, JobStatusRunning, status(job.ID))
	assert.Equal(t, JobStatusRunning, status(cli.ID), "the CLI never says that it is still there")
	close(source.gate)
	require.Eventually(t, func() bool { return status(job.ID) == JobStatusSucceeded }, 20*time.Second, 20*time.Millisecond)
}

func TestARunEndedByAnotherServerStopsAndWritesNothing(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	s := startServer(t, e, svc, time.Second)
	t.Cleanup(s.Stop)
	_, job, _ := running(t, e, svc, "test-ended-elsewhere")
	reason := abandonedRun
	require.NoError(t, svc.CompleteJobRun(t.Context(), job.ID, false, &reason, 0, 0, 0, 0, 0))
	require.Eventually(t, func() bool { return s.activeWorkers.Load() == 0 }, 20*time.Second, 20*time.Millisecond, "its plugin would never have answered")
	var assets int
	require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT count(*) FROM assets`).Scan(&assets))
	assert.Zero(t, assets)
}

func TestRenewingTellsAnEndedRunFromADeletedOne(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	p, err := svc.CreateSchedule(t.Context(), "renewed", "postgresql", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	job, err := svc.CreateJobRun(t.Context(), &p.ID, "somebody")
	require.NoError(t, err)
	for status, want := range map[string]error{JobStatusRunning: nil, JobStatusCancelled: nil, JobStatusFailed: ErrJobRunNotActive} {
		_, err = e.pool.Exec(t.Context(), `UPDATE ingestion_job_runs SET status = $2 WHERE id = $1`, job.ID, status)
		require.NoError(t, err)
		assert.ErrorIs(t, svc.RenewJobRun(t.Context(), job.ID), want, status)
	}
	_, err = e.pool.Exec(t.Context(), `DELETE FROM ingestion_job_runs WHERE id = $1`, job.ID)
	require.NoError(t, err)
	err = svc.RenewJobRun(t.Context(), job.ID)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrJobRunNotActive, "the write of a run deleted with its pipeline is let finish")
}

// told keeps the names of the pipelines whose runs it hears have ended.
type told struct{ pipelines []string }

func (o *told) OnRunCompleted(_ context.Context, run *plugin.Run) {
	o.pipelines = append(o.pipelines, run.PipelineName)
}

func (o *told) IngestionFinished(_ context.Context, run *plugin.Run) {
	o.pipelines = append(o.pipelines, run.PipelineName)
}

func TestARunThatDiedLongAgoIsEndedWithoutAWord(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	ctx, heard := t.Context(), &told{}
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	svc.SetFinishObserver(heard)
	e.service.SetCompletionObserver(heard)
	e.service.SetFinishObserver(heard)
	s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, nil)

	dead := func(name, ago string, started, cancelled bool) (*JobRun, *plugin.Run) {
		p, err := svc.CreateSchedule(ctx, name, "postgresql", map[string]any{}, "", true, false, false, nil)
		require.NoError(t, err)
		job, err := svc.CreateJobRun(ctx, &p.ID, "scheduler")
		require.NoError(t, err)
		require.NoError(t, svc.StartJobRun(ctx, job.ID))
		var run *plugin.Run
		if started {
			run, err = e.service.StartRunAs(ctx, p.Name, p.PluginID, "scheduler", "schedule:"+p.ID, nil)
			require.NoError(t, err)
			require.NoError(t, svc.SetJobRunPluginRunID(ctx, job.ID, run.ID))
			require.NoError(t, svc.BeginJobRunWrite(ctx, job.ID))
		}
		if cancelled {
			require.NoError(t, svc.CancelJobRun(ctx, job.ID))
		}
		e.sleptFor(t, job.ID, ago)
		return job, run
	}
	for _, tc := range []struct {
		name               string
		started, cancelled bool
		want               string
	}{{"writing", true, false, JobStatusFailed}, {"cancelled", true, true, JobStatusCancelled}, {"before its plugin run", false, false, JobStatusFailed}} {
		job, run := dead(tc.name, "90 days", tc.started, tc.cancelled)
		s.endAbandonedRuns(ctx)
		job, err := svc.GetJobRun(ctx, job.ID)
		require.NoError(t, err)
		assert.Equal(t, tc.want, job.Status, tc.name)
		require.NotNil(t, job.FinishedAt, tc.name)
		if !tc.cancelled {
			assert.WithinDuration(t, time.Now().Add(-90*24*time.Hour), *job.FinishedAt, 2*time.Hour, tc.name)
		}
		if run != nil {
			run, err = e.service.GetRun(ctx, run.ID)
			require.NoError(t, err)
			assert.Equal(t, plugin.RunStatus(tc.want), run.Status, tc.name)
		}
		_, err = svc.CreateJobRun(ctx, job.ScheduleID, "somebody")
		assert.NoError(t, err, tc.name)
	}
	assert.Empty(t, heard.pipelines)

	dead("lately", "23 hours", true, false)
	s.endAbandonedRuns(ctx)
	assert.Equal(t, []string{"lately", "lately"}, heard.pipelines)
}

// slowEnd takes several renewals to come back once a run has ended.
type slowEnd struct{ ScheduleRepository }

func (r slowEnd) CompleteJobRun(ctx context.Context, id, status string, reason *string, created, updated, deleted, lineage, docs int) error {
	defer time.Sleep(time.Second)
	return r.ScheduleRepository.CompleteJobRun(ctx, id, status, reason, created, updated, deleted, lineage, docs)
}

func (r slowEnd) SucceedJobRun(ctx context.Context, id string, summary *plugin.RunSummary) error {
	defer time.Sleep(time.Second)
	return r.ScheduleRepository.SucceedJobRun(ctx, id, summary)
}

func TestARunRenewedJustAsItEndsIsEndedInFull(t *testing.T) {
	e := newDocsTestEnv(t)
	svc := NewScheduleService(slowEnd{NewSchedulePostgresRepository(e.pool)})
	s := startServer(t, e, svc, time.Second)
	t.Cleanup(s.Stop)
	_, job, source := running(t, e, svc, "test-renewed-at-the-end")
	close(source.gate)
	require.Eventually(t, func() bool { return s.activeWorkers.Load() == 0 }, 20*time.Second, 20*time.Millisecond)
	job, err := svc.GetJobRun(t.Context(), job.ID)
	require.NoError(t, err)
	assert.Equal(t, JobStatusSucceeded, job.Status)
	require.NotNil(t, job.PluginRunID)
	run, err := e.service.GetRun(t.Context(), *job.PluginRunID)
	require.NoError(t, err)
	assert.Equal(t, plugin.StatusCompleted, run.Status)
}
