package schedules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestRunNowSaysThatThePipelineIsRunning(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pgtest.TempDB(t)))
	h := &Handler{service: svc}
	p, err := svc.CreateSchedule(t.Context(), "run-now", "postgresql", map[string]any{}, "", true, false, false, nil)
	require.NoError(t, err)
	runNow := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ingestion/schedules/"+p.ID+"/trigger", nil)
		req = req.WithContext(context.WithValue(t.Context(), common.UserContextKey, &user.User{Username: "somebody"}))
		req.SetPathValue("id", p.ID)
		rec := httptest.NewRecorder()
		h.triggerSchedule(rec, req)
		return rec
	}
	require.Equal(t, http.StatusCreated, runNow().Code)
	again := runNow()
	assert.Equal(t, http.StatusConflict, again.Code)
	assert.Contains(t, again.Body.String(), "This pipeline is already running")
	_, total, err := svc.ListJobRuns(t.Context(), &p.ID, nil, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
}
