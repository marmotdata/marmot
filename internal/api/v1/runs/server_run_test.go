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

func (e batchEnv) cancel(t *testing.T, as auth.Principal, id string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	e.handler.cancelRun(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, as)))
	return rec.Code
}

// A run from outside, with a job run or without, ends when whoever started it or an administrator cancels it.
func TestCancelRun_FromOutside(t *testing.T) {
	root := account("root", auth.AdminRoleName)
	for _, withJob := range []bool{true, false} {
		for name, as := range map[string]auth.Principal{"whoever started it": person("ana"), "an administrator": root} {
			t.Run(name, func(t *testing.T) {
				e := newBatchEnv(t)
				svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(e.pool))
				if withJob {
					e.handler.scheduleSvc = svc
				}
				started := e.start(t, person("ana"), `{"zone":"prod"}`)
				e.handler.scheduleSvc = svc
				run, err := e.runs.GetByRunID(t.Context(), started)
				require.NoError(t, err)
				for _, other := range []auth.Principal{person("bob"), person("an"), account("ana"), auth.NewOperatorPrincipal()} {
					assert.Equal(t, http.StatusForbidden, e.cancel(t, other, run.ID))
				}
				assert.Equal(t, http.StatusNoContent, e.cancel(t, as, run.ID))
				run, err = e.runs.GetRun(t.Context(), run.ID)
				require.NoError(t, err)
				assert.Equal(t, plugin.StatusCancelled, run.Status)
				assert.NotNil(t, run.CompletedAt)
				if withJob {
					job, err := svc.GetJobRunByPluginRunID(t.Context(), run.ID)
					require.NoError(t, err)
					assert.Equal(t, runs.JobStatusCancelled, job.Status)
				}
				assert.Equal(t, http.StatusConflict, e.cancel(t, as, run.ID))
				for _, body := range []func() (int, string){
					func() (int, string) { return e.call(t, person("ana"), e.handler.batchCreateAssets, pushOf(started)) },
					func() (int, string) { return e.call(t, person("ana"), e.handler.renewRun, `{"run_id":"`+started+`"}`) },
				} {
					code, said := body()
					assert.Equal(t, http.StatusConflict, code)
					assert.Contains(t, said, `"code":"cancelled"`)
				}
			})
		}
	}
}

// A run nobody can complete any more, as its account or its pipeline is gone, is one an administrator can end.
func TestCancelRun_OfNobody(t *testing.T) {
	e := newBatchEnv(t)
	e.handler.scheduleSvc = runs.NewScheduleService(runs.NewSchedulePostgresRepository(e.pool))
	for _, owner := range []string{"", "user:gone", "schedule:gone"} {
		run, err := e.runs.StartRunAs(t.Context(), "old", "postgresql", "gone", owner, plugin.RawPluginConfig{})
		require.NoError(t, err)
		assert.Equal(t, http.StatusNoContent, e.cancel(t, account("root", auth.AdminRoleName), run.ID), owner)
		run, err = e.runs.GetRun(t.Context(), run.ID)
		require.NoError(t, err)
		assert.Equal(t, plugin.StatusCancelled, run.Status)
	}
	assert.Equal(t, http.StatusNotFound, e.cancel(t, account("root", auth.AdminRoleName), "00000000-0000-0000-0000-000000000000"))
}

// The server ends a run of its own once it is cancelled, and tells what it was doing.
func TestCancelRun_OfTheServer(t *testing.T) {
	for name, as := range map[string]auth.Principal{"an administrator": account("root", auth.AdminRoleName), "somebody who manages pipelines": person("bob")} {
		t.Run(name, func(t *testing.T) {
			e := newBatchEnv(t)
			svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(e.pool))
			e.handler.scheduleSvc = svc
			source := &waitingSource{asked: make(chan struct{}), gate: make(chan struct{})}
			id := "test-cancelled-" + strings.Fields(name)[0]
			plugin.GetRegistry().Replace(pluginsdk.Meta{ID: id}, source)
			plugin.GetLoadState().MarkReady()
			p, err := svc.CreateSchedule(t.Context(), id, id, map[string]any{}, "", true, false, false, nil)
			require.NoError(t, err)
			_, err = svc.CreateJobRun(t.Context(), &p.ID, "ana")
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
			require.NoError(t, e.pool.QueryRow(t.Context(), `SELECT r.id, j.id FROM runs r JOIN ingestion_job_runs j ON j.plugin_run_id = r.id`).Scan(&runID, &jobID))
			assert.Equal(t, http.StatusNoContent, e.cancel(t, as, runID))
			require.Eventually(t, func() bool {
				run, err := e.runs.GetRun(t.Context(), runID)
				return err == nil && run.Status == plugin.StatusCancelled
			}, 30*time.Second, 50*time.Millisecond)
			job, err := svc.GetJobRun(t.Context(), jobID)
			require.NoError(t, err)
			assert.Equal(t, runs.JobStatusCancelled, job.Status)
			assert.False(t, e.exists(t, ordersMRN))
		})
	}
}

// A timeout longer than a year, or one that is no number, ends nothing.
func TestCleanup_RefusesATimeoutItCannotKeep(t *testing.T) {
	e := newBatchEnv(t)
	mine := e.start(t, person("ana"), `{}`)
	_, err := e.pool.Exec(t.Context(), `UPDATE runs SET started_at = NOW() - INTERVAL '2 hours'`)
	require.NoError(t, err)
	for _, timeout := range []string{"525601", "153722868", "9223372036854775807", "99999999999999999999", "0", "-5", "soon"} {
		req := httptest.NewRequest(http.MethodPost, "/?timeout_minutes="+timeout, nil)
		rec := httptest.NewRecorder()
		e.handler.cleanupStaleRuns(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, person("ana"))))
		assert.Equal(t, http.StatusBadRequest, rec.Code, timeout)
	}
	run, err := e.runs.GetByRunID(t.Context(), mine)
	require.NoError(t, err)
	assert.Equal(t, plugin.StatusRunning, run.Status)
}

// Whoever sends for a run that has ended hears whether silence ended it.
func TestARunThatHasEndedSaysWhetherSilenceEndedIt(t *testing.T) {
	e := newBatchEnv(t)
	jobs := runs.NewScheduleService(runs.NewSchedulePostgresRepository(e.pool))
	e.handler.scheduleSvc = jobs
	silent, cleaned := e.start(t, person("ana"), `{}`), e.start(t, person("ana"), `{"zone":"prod"}`)
	require.NoError(t, e.runs.CompleteRun(t.Context(), cleaned, plugin.StatusFailed, nil, "Run timed out"))
	code, body := e.call(t, person("ana"), e.handler.renewRun, `{"run_id":"`+silent+`"}`)
	require.Equal(t, http.StatusOK, code, body)
	_, err := e.pool.Exec(t.Context(), `UPDATE ingestion_job_runs SET updated_at = NOW() - INTERVAL '20 minutes'`)
	require.NoError(t, err)
	s := runs.NewScheduler(jobs, e.runs, nil, plugin.GetRegistry(), nil, &runs.SchedulerConfig{DB: e.pool, SchedulerInterval: 100 * time.Millisecond, LeaseExpiry: time.Second})
	require.NoError(t, s.Start(context.WithoutCancel(t.Context())))
	t.Cleanup(s.Stop)
	require.Eventually(t, func() bool {
		run, err := e.runs.GetByRunID(t.Context(), silent)
		return err == nil && run.Status == plugin.StatusFailed
	}, 90*time.Second, 50*time.Millisecond)
	for run, want := range map[string]string{silent: "silent", cleaned: "ended"} {
		code, body := e.call(t, person("ana"), e.handler.renewRun, `{"run_id":"`+run+`"}`)
		assert.Equal(t, http.StatusConflict, code)
		assert.Contains(t, body, `"code":"`+want+`"`)
	}
}
