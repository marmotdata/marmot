package runs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// finishes keeps the runs that ended.
type finishes struct {
	mu   sync.Mutex
	runs []*plugin.Run
}

func (f *finishes) IngestionFinished(_ context.Context, run *plugin.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, run)
}

func (f *finishes) ended() []*plugin.Run {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*plugin.Run(nil), f.runs...)
}

type panickingSource struct{}

func (panickingSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (panickingSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	panic("the row of Ada")
}

// However a scheduled run ends, exactly one end is heard of.
func TestEveryScheduledRunThatEndsIsHeardOfOnce(t *testing.T) {
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	heard := &finishes{}
	svc.SetFinishObserver(heard)
	runsSvc := NewService(NewPostgresRepository(repo.db), nil, nil, nil, nil, nil)
	runsSvc.SetFinishObserver(heard)

	panics := "test-panics-" + uuid.NewString()[:8]
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: panics}, panickingSource{})
	s := NewScheduler(svc, runsSvc, nil, plugin.GetRegistry(), nil, nil)
	s.ctx, s.cancel = context.WithCancel(context.WithoutCancel(ctx))
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.jobDispatcher() }()
	t.Cleanup(func() { s.cancel(); <-stopped })

	for i, tc := range []struct{ what, pluginID, reason string }{
		{"a worker that panics after the run started", panics, "inside Marmot"},
		{"a plugin that is not there", "test-missing-" + uuid.NewString()[:8], "test-missing-"},
	} {
		schedule, err := svc.CreateSchedule(ctx, "ends-"+uuid.NewString()[:8], tc.pluginID, map[string]interface{}{}, "", true, false, false, nil)
		require.NoError(t, err)
		job, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
		require.NoError(t, err)
		s.jobQueue <- job
		require.Eventually(t, func() bool { return len(heard.ended()) > i }, 20*time.Second, 20*time.Millisecond, tc.what)
		require.Eventually(t, func() bool { return s.activeWorkers.Load() == 0 }, 20*time.Second, 20*time.Millisecond, tc.what)
		ended := heard.ended()
		require.Len(t, ended, i+1, tc.what)
		assert.Equal(t, schedule.Name, ended[i].PipelineName, tc.what)
		assert.Equal(t, plugin.StatusFailed, ended[i].Status, tc.what)
		assert.Contains(t, ended[i].ErrorMessage, tc.reason, tc.what)
		assert.NotContains(t, ended[i].ErrorMessage, "Ada", "a panic can quote data, and people read this")
		job, err = svc.GetJobRun(ctx, job.ID)
		require.NoError(t, err)
		require.NotNil(t, job.ErrorMessage)
		assert.NotContains(t, *job.ErrorMessage, "Ada")
	}

	schedule, err := svc.CreateSchedule(ctx, "cancelled-"+uuid.NewString()[:8], panics, map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	job, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)
	require.NoError(t, svc.CancelJobRun(ctx, job.ID))
	late := "too late"
	require.ErrorIs(t, svc.CompleteJobRun(ctx, job.ID, false, &late, 0, 0, 0, 0, 0), ErrJobRunNotActive)
	assert.Len(t, heard.ended(), 2, "a cancelled run did not fail")
}
