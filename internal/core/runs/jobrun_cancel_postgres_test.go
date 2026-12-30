package runs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMalformedIDsAreNotFound(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)

	_, err := svc.GetJobRun(ctx, "not-a-uuid")
	assert.ErrorIs(t, err, ErrJobRunNotFound)
	assert.ErrorIs(t, svc.CancelJobRun(ctx, "not-a-uuid"), ErrJobRunNotFound)
	_, err = svc.GetJobRunPluginRunID(ctx, "not-a-uuid")
	assert.ErrorIs(t, err, ErrJobRunNotFound)

	_, err = svc.GetSchedule(ctx, "not-a-uuid")
	assert.ErrorIs(t, err, ErrScheduleNotFound)
	assert.ErrorIs(t, svc.DeleteSchedule(ctx, "not-a-uuid"), ErrScheduleNotFound)
}

// blockingSource stands in for a plugin whose discovery takes a while: it returns one asset after a delay unless its context is cancelled first.
type blockingSource struct {
	started   chan struct{}
	cancelled chan struct{}
	delay     time.Duration
}

func (s *blockingSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return config, nil
}

func (s *blockingSource) Discover(ctx context.Context, _ plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	close(s.started)
	select {
	case <-ctx.Done():
		close(s.cancelled)
		return nil, ctx.Err()
	case <-time.After(s.delay):
		return &plugin.DiscoveryResult{}, nil
	}
}

// recordingRuns stands in for the runs service and records what the worker asks of it; methods it does not implement panic through the nil embedded interface.
type recordingRuns struct {
	Service
	mu        sync.Mutex
	processed bool
	completed []plugin.RunStatus
}

func (r *recordingRuns) StartRunAs(_ context.Context, pipelineName, sourceName, createdBy, owner string, _ plugin.RawPluginConfig) (*plugin.Run, error) {
	return &plugin.Run{ID: uuid.NewString(), RunID: uuid.NewString(), PipelineName: pipelineName, SourceName: sourceName, CreatedBy: createdBy, Owner: owner}, nil
}

func (r *recordingRuns) RecordZoneBindings(context.Context, string, []asset.ZoneBinding) error {
	return nil
}

func (r *recordingRuns) ProcessEntities(context.Context, string, []CreateAssetInput, []LineageInput, []DocumentationInput, []StatisticInput, []GlossaryTermInput, string, string, ...NotReadInput) (*ProcessAssetsResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.processed = true
	return &ProcessAssetsResponse{}, nil
}

func (r *recordingRuns) CompleteRun(_ context.Context, _ string, status plugin.RunStatus, _ *plugin.RunSummary, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.completed = append(r.completed, status)
	return nil
}

func TestRunningJobStopsWhenCancelledOrItsPipelineIsDeleted(t *testing.T) {
	tests := []struct {
		name string
		stop func(ctx context.Context, svc *ScheduleService, schedule *Schedule, run *JobRun) error
	}{
		{name: "pipeline deleted", stop: func(ctx context.Context, svc *ScheduleService, schedule *Schedule, _ *JobRun) error {
			return svc.DeleteSchedule(ctx, schedule.ID)
		}},
		{name: "run cancelled", stop: func(ctx context.Context, svc *ScheduleService, _ *Schedule, run *JobRun) error {
			return svc.CancelJobRun(ctx, run.ID)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, ctx := newPostgresRepo(t)
			svc := NewScheduleService(repo)

			pluginID := "test-blocking-" + uuid.NewString()[:8]
			src := &blockingSource{started: make(chan struct{}), cancelled: make(chan struct{}), delay: 3 * time.Second}
			plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID}, src)

			schedule, err := svc.CreateSchedule(ctx, "slow-"+uuid.NewString()[:8], pluginID, map[string]interface{}{}, "", true, false, false, nil)
			require.NoError(t, err)
			run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
			require.NoError(t, err)

			runsSvc := &recordingRuns{}
			w := newWorker(svc, runsSvc, nil, plugin.GetRegistry(), false)
			w.id = "test-worker"
			w.watchInterval = 20 * time.Millisecond

			done := make(chan error, 1)
			go func() { done <- w.executeJob(context.Background(), run) }()

			select {
			case <-src.started:
			case <-time.After(10 * time.Second):
				t.Fatal("discovery never started")
			}
			require.NoError(t, tt.stop(ctx, svc, schedule, run))

			select {
			case <-src.cancelled:
			case <-time.After(2 * time.Second):
				t.Error("discovery was not cancelled")
			}
			select {
			case err := <-done:
				assert.NoError(t, err, "a stopped run is not a worker failure")
			case <-time.After(10 * time.Second):
				t.Fatal("worker did not return")
			}

			runsSvc.mu.Lock()
			defer runsSvc.mu.Unlock()
			assert.False(t, runsSvc.processed, "a stopped run writes nothing to the catalog")
			assert.Equal(t, []plugin.RunStatus{plugin.StatusCancelled}, runsSvc.completed)
		})
	}
}

func TestDeleteScheduleCancelsItsActiveRuns(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	recorder := &cancelRecorder{}
	svc.SetBroadcaster(recorder)

	schedule, err := svc.CreateSchedule(ctx, "doomed-"+uuid.NewString()[:8], "postgresql", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	finished, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)
	require.NoError(t, svc.CompleteJobRun(ctx, finished.ID, true, nil, 0, 0, 0, 0, 0))
	running, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)
	require.NoError(t, svc.StartJobRun(ctx, running.ID))
	// A second one that has not ended is left only from before a pipeline ran once at a time.
	pending := &JobRun{}
	require.NoError(t, repo.db.QueryRow(ctx, `INSERT INTO ingestion_job_runs (schedule_id, status) VALUES ($1, 'pending') RETURNING id`, schedule.ID).Scan(&pending.ID))

	require.NoError(t, svc.DeleteSchedule(ctx, schedule.ID))

	assert.ElementsMatch(t, []string{pending.ID, running.ID}, recorder.cancelled)
	_, err = svc.GetSchedule(ctx, schedule.ID)
	assert.ErrorIs(t, err, ErrScheduleNotFound)
}

// cancelRecorder records the runs a service broadcasts as cancelled.
type cancelRecorder struct {
	NoopBroadcaster
	cancelled []string
}

func (c *cancelRecorder) BroadcastJobRunCancelled(run *JobRun) {
	c.cancelled = append(c.cancelled, run.ID)
}

func TestCancelIsNeverOverwritten(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	schedule, err := svc.CreateSchedule(ctx, "racy-"+uuid.NewString()[:8], "postgresql", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)

	status := func(id string) string {
		t.Helper()
		run, err := svc.GetJobRun(ctx, id)
		require.NoError(t, err)
		return run.Status
	}

	// Cancelled after a worker claimed it but before the worker started it.
	claimed, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)
	_, err = svc.ClaimJobRun(ctx, claimed.ID, "test-worker")
	require.NoError(t, err)
	require.NoError(t, svc.CancelJobRun(ctx, claimed.ID))
	assert.ErrorIs(t, svc.StartJobRun(ctx, claimed.ID), ErrJobRunNotActive)
	assert.Equal(t, JobStatusCancelled, status(claimed.ID))

	// Cancelled while running, then the worker tries to finish it.
	running, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)
	require.NoError(t, svc.StartJobRun(ctx, running.ID))
	require.NoError(t, svc.CancelJobRun(ctx, running.ID))
	assert.ErrorIs(t, svc.CompleteJobRun(ctx, running.ID, true, nil, 1, 0, 0, 0, 0), ErrJobRunNotActive)
	assert.Equal(t, JobStatusCancelled, status(running.ID))
}

func TestWorkerDoesNothingWithARunCancelledBeforeItStarts(t *testing.T) {
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)

	pluginID := "test-blocking-" + uuid.NewString()[:8]
	src := &blockingSource{started: make(chan struct{}), cancelled: make(chan struct{}), delay: time.Second}
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID}, src)
	schedule, err := svc.CreateSchedule(ctx, "racy-"+uuid.NewString()[:8], pluginID, map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)

	// The claim lands, then the run is cancelled before the worker starts it; with no worker id the worker skips claiming, so it goes straight to starting the claimed run.
	_, err = svc.ClaimJobRun(ctx, run.ID, "test-worker")
	require.NoError(t, err)
	require.NoError(t, svc.CancelJobRun(ctx, run.ID))

	runsSvc := &recordingRuns{}
	w := newWorker(svc, runsSvc, nil, plugin.GetRegistry(), false)
	w.watchInterval = 20 * time.Millisecond
	require.NoError(t, w.executeJob(context.Background(), run))

	select {
	case <-src.started:
		t.Error("discovery ran for a cancelled run")
	default:
	}
	runsSvc.mu.Lock()
	defer runsSvc.mu.Unlock()
	assert.False(t, runsSvc.processed, "a cancelled run writes nothing to the catalog")
	assert.Empty(t, runsSvc.completed, "a run that never started has no plugin run to finish")
	got, err := svc.GetJobRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, JobStatusCancelled, got.Status)
}

// writingRuns records plugin runs in the runs table the way the real service does, and holds ProcessEntities until released so a test can act while a run is writing.
type writingRuns struct {
	recordingRuns
	db      *pgxpool.Pool
	writing chan struct{}
	release chan struct{}
}

func (*recordingRuns) WaitForRemoval(context.Context, string) error { return nil }

func (r *writingRuns) StartRunAs(ctx context.Context, pipelineName, sourceName, createdBy, owner string, _ plugin.RawPluginConfig) (*plugin.Run, error) {
	run := &plugin.Run{RunID: uuid.NewString(), PipelineName: pipelineName, SourceName: sourceName, CreatedBy: createdBy, Owner: owner}
	err := r.db.QueryRow(ctx, `INSERT INTO runs (pipeline_name, source_name, run_id, status) VALUES ($1, $2, $3, 'running') RETURNING id::text`,
		pipelineName, sourceName, run.RunID).Scan(&run.ID)
	return run, err
}

func (r *writingRuns) ProcessEntities(ctx context.Context, runID string, assets []CreateAssetInput, lineage []LineageInput, docs []DocumentationInput, stats []StatisticInput, terms []GlossaryTermInput, pipelineName, sourceName string, notRead ...NotReadInput) (*ProcessAssetsResponse, error) {
	close(r.writing)
	<-r.release
	return r.recordingRuns.ProcessEntities(ctx, runID, assets, lineage, docs, stats, terms, pipelineName, sourceName, notRead...)
}

func (r *writingRuns) CompleteRun(ctx context.Context, runID string, status plugin.RunStatus, summary *plugin.RunSummary, msg string) error {
	if _, err := r.db.Exec(ctx, `UPDATE runs SET status = $1, completed_at = NOW() WHERE run_id = $2`, string(status), runID); err != nil {
		return err
	}
	return r.recordingRuns.CompleteRun(ctx, runID, status, summary, msg)
}

func TestStoppingASchedulesRunsWaitsForAWriteInProgress(t *testing.T) {
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)

	pluginID := "test-quick-" + uuid.NewString()[:8]
	src := &blockingSource{started: make(chan struct{}), cancelled: make(chan struct{}), delay: 0}
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID}, src)
	schedule, err := svc.CreateSchedule(ctx, "writing-"+uuid.NewString()[:8], pluginID, map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)

	runsSvc := &writingRuns{db: repo.db, writing: make(chan struct{}), release: make(chan struct{})}
	w := newWorker(svc, runsSvc, nil, plugin.GetRegistry(), false)
	w.id = "test-worker"
	done := make(chan error, 1)
	go func() { done <- w.executeJob(context.Background(), run) }()

	select {
	case <-runsSvc.writing:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never began writing")
	}

	// A short wait gives up while the run is still writing.
	assert.ErrorIs(t, svc.StopScheduleRuns(ctx, schedule.ID, 200*time.Millisecond), ErrJobRunsStillWriting)

	stopped := make(chan error, 1)
	go func() { stopped <- svc.StopScheduleRuns(ctx, schedule.ID, 10*time.Second) }()
	select {
	case err := <-stopped:
		t.Fatalf("stopping returned while the run was still writing: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	close(runsSvc.release)
	select {
	case err := <-stopped:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("stopping never returned after the write finished")
	}
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not return")
	}

	runsSvc.mu.Lock()
	defer runsSvc.mu.Unlock()
	assert.Equal(t, []plugin.RunStatus{plugin.StatusCancelled}, runsSvc.completed, "a run cancelled while writing is reported cancelled, never completed")
	got, err := svc.GetJobRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, JobStatusCancelled, got.Status)
}
