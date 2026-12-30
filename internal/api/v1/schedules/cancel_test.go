package schedules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// Nobody else ends a run from outside once its job run is cancelled, so both end together. It is for whoever started it or an administrator to say so.
func TestCancelJobRun_EndsTheRunBehindIt(t *testing.T) {
	pool := pgtest.TempDB(t)
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pool))
	runSvc := runs.NewService(runs.NewPostgresRepository(pool), nil, nil, nil, nil, nil)
	h := NewHandler(svc, runSvc, nil, nil, nil, &config.Config{}, false)
	account := func(id string, roles ...string) auth.Principal {
		return auth.NewServiceAccountPrincipal(id, id, roles, []string{"ingestion:manage"})
	}
	said := ""
	cancel := func(as auth.Principal, id string) int {
		r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(context.WithValue(t.Context(), common.PrincipalContextKey, as))
		r.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		h.cancelJobRun(rec, r)
		said = rec.Body.String()
		return rec.Code
	}
	for name, as := range map[string]auth.Principal{"whoever started it": account("ci"), "an administrator": account("root", auth.AdminRoleName)} {
		for _, before := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				run, err := runSvc.StartRunAs(t.Context(), "warehouse", "postgresql", "Ana Smith", "service_account:ci/prod", plugin.RawPluginConfig{})
				require.NoError(t, err)
				job, err := svc.CreateCLIJobRun(t.Context(), "warehouse", "postgresql", run.ID, "ci")
				require.NoError(t, err)
				if before {
					// An earlier release left the run going.
					require.NoError(t, svc.CancelJobRun(t.Context(), job.ID))
				}
				assert.Equal(t, http.StatusForbidden, cancel(account("other"), job.ID))
				assert.NotContains(t, said, "Ana Smith")
				seesRuns := auth.NewServiceAccountPrincipal("other", "other", nil, []string{"ingestion:manage", "ingestion:view"})
				assert.Equal(t, http.StatusForbidden, cancel(seesRuns, job.ID))
				assert.Contains(t, said, "Ana Smith started this run")
				assert.Equal(t, http.StatusNoContent, cancel(as, job.ID))
				run, err = runSvc.GetRun(t.Context(), run.ID)
				require.NoError(t, err)
				assert.Equal(t, plugin.StatusCancelled, run.Status)
				job, err = svc.GetJobRun(t.Context(), job.ID)
				require.NoError(t, err)
				assert.Equal(t, runs.JobStatusCancelled, job.Status)
				assert.Equal(t, http.StatusNotFound, cancel(as, job.ID))
			})
		}
	}
}
