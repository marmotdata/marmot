package runs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestRenewRun_TellsARunThatEndedFromOneThatIsNotThere(t *testing.T) {
	pool := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pool))
	h := &Handler{runService: runs.NewService(runs.NewPostgresRepository(pool), nil, nil, nil, nil, nil), scheduleSvc: schedules}
	run, err := h.runService.StartRunAs(t.Context(), "p", "postgresql", "ingest", "service_account:sa-1", plugin.RawPluginConfig{})
	require.NoError(t, err)
	job, err := schedules.CreateCLIJobRun(t.Context(), "p", "postgresql", run.ID, "ana")
	require.NoError(t, err)
	renew := func(id string) int {
		code, body := serveRoute(t, h, routeCall{"renew", http.MethodPost, "/api/v1/runs/renew", nil, `{"run_id":"` + id + `"}`, (*Handler).renewRun})
		assert.NotContains(t, body.Error, "SQLSTATE")
		return code
	}
	assert.Equal(t, http.StatusOK, renew(run.RunID))
	assert.Equal(t, http.StatusNotFound, renew("no-such-run"))
	assert.Equal(t, http.StatusInternalServerError, renew(`a\u0000b`))

	code, body := serveRoute(t, h, routeCall{"complete", http.MethodPost, "/api/v1/runs/complete", nil, `{"run_id":"` + run.RunID + `","status":"cancelled"}`, (*Handler).completeRun})
	require.Equal(t, http.StatusOK, code, body.Error)
	job, err = schedules.GetJobRun(t.Context(), job.ID)
	require.NoError(t, err)
	assert.Equal(t, runs.JobStatusCancelled, job.Status)
	assert.Equal(t, http.StatusConflict, renew(run.RunID))
}

// Who presses Ctrl-C as the CLI tells of the end may be gone before Marmot has noted it.
func TestCompleteRun_NotesAllOfTheEndThoughItsSenderHasGone(t *testing.T) {
	pool := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pool))
	h := &Handler{runService: runs.NewService(runs.NewPostgresRepository(pool), nil, nil, nil, nil, nil), scheduleSvc: schedules}
	run, err := h.runService.StartRunAs(t.Context(), "p", "postgresql", "ana", "user:ana", plugin.RawPluginConfig{})
	require.NoError(t, err)
	job, err := schedules.CreateCLIJobRun(t.Context(), "p", "postgresql", run.ID, "ana")
	require.NoError(t, err)
	gone, leave := context.WithCancel(t.Context())
	leave()
	h.completeRun(httptest.NewRecorder(), httptest.NewRequestWithContext(context.WithValue(gone, common.PrincipalContextKey, person("ana")), http.MethodPost, "/", strings.NewReader(`{"run_id":"`+run.RunID+`","status":"completed"}`)))
	job, err = schedules.GetJobRun(t.Context(), job.ID)
	require.NoError(t, err)
	assert.Equal(t, runs.JobStatusSucceeded, job.Status)
}
