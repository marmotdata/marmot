package runs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// waitingSource finds one table once it is let go.
type waitingSource struct {
	asked, gate chan struct{}
}

func (s *waitingSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (s *waitingSource) Discover(ctx context.Context, _ plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	close(s.asked)
	select {
	case <-s.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	name, m := "orders", ordersMRN
	return &plugin.DiscoveryResult{Assets: []asset.Asset{{Name: &name, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}}}}, nil
}

// A run the server started ends with what the server found, whoever else says that it is over.
func TestServersOwnRunIsEndedByTheServerAlone(t *testing.T) {
	for name, byTheClock := range map[string]bool{"on a schedule": true, "started by hand": false} {
		t.Run(name, func(t *testing.T) {
			e := newBatchEnv(t)
			svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(e.pool))
			e.handler.scheduleSvc = svc
			source := &waitingSource{asked: make(chan struct{}), gate: make(chan struct{})}
			id := "test-server-run-" + strings.Fields(name)[0]
			plugin.GetRegistry().Replace(pluginsdk.Meta{ID: id}, source)
			plugin.GetLoadState().MarkReady()
			cron := ""
			if byTheClock {
				cron = "0 0 1 1 *"
			}
			p, err := svc.CreateSchedule(t.Context(), id, id, map[string]any{}, cron, true, false, false, nil)
			require.NoError(t, err)
			if byTheClock {
				_, err = e.pool.Exec(t.Context(), `UPDATE ingestion_schedules SET next_run_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, p.ID)
			} else {
				_, err = svc.CreateJobRun(t.Context(), &p.ID, "ana")
			}
			require.NoError(t, err)
			s := runs.NewScheduler(svc, e.runs, nil, plugin.GetRegistry(), nil, &runs.SchedulerConfig{DB: e.pool, SchedulerInterval: 100 * time.Millisecond})
			require.NoError(t, s.Start(context.WithoutCancel(t.Context())))
			t.Cleanup(s.Stop)
			select {
			case <-source.asked:
			case <-time.After(20 * time.Second):
				t.Fatal("the run never began")
			}

			var runID, jobID string
			require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT r.run_id, j.id FROM runs r JOIN ingestion_job_runs j ON j.plugin_run_id = r.id`).Scan(&runID, &jobID))
			_, err = e.pool.Exec(t.Context(), `UPDATE runs SET started_at = NOW() - INTERVAL '3 hours'`)
			require.NoError(t, err)
			for _, as := range []auth.Principal{person("ana"), account("ci"), account("root", auth.AdminRoleName), auth.NewOperatorPrincipal()} {
				for _, status := range []string{"completed", "failed", "cancelled"} {
					code, body := e.call(t, as, e.handler.completeRun, `{"run_id":"`+runID+`","status":"`+status+`","error":"no","summary":{"assets_deleted":9}}`)
					assert.Equal(t, http.StatusForbidden, code, body)
				}
				code, body := e.call(t, as, e.handler.cleanupStaleRuns, "")
				assert.Equal(t, http.StatusOK, code, body)
				assert.JSONEq(t, `{"cleaned_up":0}`, body)
			}

			close(source.gate)
			require.Eventually(t, func() bool {
				run, err := e.runs.GetByRunID(t.Context(), runID)
				return err == nil && run.Status != plugin.StatusRunning
			}, 20*time.Second, 20*time.Millisecond)
			run, err := e.runs.GetByRunID(t.Context(), runID)
			require.NoError(t, err)
			assert.Equal(t, plugin.StatusCompleted, run.Status)
			assert.Empty(t, run.ErrorMessage)
			require.NotNil(t, run.Summary)
			assert.Equal(t, 1, run.Summary.AssetsCreated)
			assert.Zero(t, run.Summary.AssetsDeleted)
			job, err := svc.GetJobRun(t.Context(), jobID)
			require.NoError(t, err)
			assert.Equal(t, runs.JobStatusSucceeded, job.Status)
		})
	}
}

// Cleaning up ends the runs of whoever asks, in any zone, and nobody else's.
func TestCleanup_EndsOnlyTheCallersRuns(t *testing.T) {
	e := newBatchEnv(t)
	mine, zoned := e.start(t, person("ana"), `{}`), e.start(t, person("ana"), `{"zone":"prod"}`)
	others := []string{e.start(t, person("ana_b"), `{}`), e.start(t, account("ana"), `{}`), e.start(t, auth.NewOperatorPrincipal(), `{}`)}
	_, err := e.pool.Exec(t.Context(), `UPDATE runs SET started_at = NOW() - INTERVAL '10 minutes'`)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/?timeout_minutes=5", nil)
	rec := httptest.NewRecorder()
	e.handler.cleanupStaleRuns(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, person("ana"))))
	assert.JSONEq(t, `{"cleaned_up":2}`, rec.Body.String())
	status := func(id string) plugin.RunStatus {
		run, err := e.runs.GetByRunID(t.Context(), id)
		require.NoError(t, err)
		return run.Status
	}
	assert.Equal(t, plugin.StatusFailed, status(mine))
	assert.Equal(t, plugin.StatusFailed, status(zoned))
	for _, id := range others {
		assert.Equal(t, plugin.StatusRunning, status(id))
	}
}
