package schedules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMalformedIDsAnswerNotFound(t *testing.T) {
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pgtest.TempDB(t)))
	h := NewHandler(svc, nil, nil, nil, nil, &config.Config{}, false)

	tests := []struct {
		name    string
		method  string
		path    string
		handler http.HandlerFunc
	}{
		{"get job run", http.MethodGet, "/api/v1/ingestion/runs/{id}", h.getJobRun},
		{"cancel job run", http.MethodPost, "/api/v1/ingestion/runs/{id}/cancel", h.cancelJobRun},
		{"job run entities", http.MethodGet, "/api/v1/ingestion/runs/{id}/entities", h.getJobRunEntities},
		{"get schedule", http.MethodGet, "/api/v1/ingestion/schedules/{id}", h.getSchedule},
		{"delete schedule", http.MethodDelete, "/api/v1/ingestion/schedules/{id}", h.deleteSchedule},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc(tt.method+" "+tt.path, tt.handler)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(tt.method, strings.Replace(tt.path, "{id}", "not-a-uuid", 1), nil))
			assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
		})
	}
}

func TestMalformedRunFiltersAnswerBadRequest(t *testing.T) {
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pgtest.TempDB(t)))
	h := NewHandler(svc, nil, nil, nil, nil, &config.Config{}, false)

	for _, query := range []string{"schedule_id=not-a-uuid", "status=sleeping"} {
		rec := httptest.NewRecorder()
		h.listJobRuns(rec, httptest.NewRequest(http.MethodGet, "/api/v1/ingestion/runs?"+query, nil))
		assert.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", query, rec.Body.String())
	}
}

func TestTeardownDeleteRefusesWhileARunIsStillWriting(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.TempDB(t)
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pool))
	h := NewHandler(svc, nil, nil, nil, nil, &config.Config{}, false)
	h.teardownWait = 100 * time.Millisecond

	schedule, err := svc.CreateSchedule(ctx, "busy-pipeline", "postgresql", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)
	run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
	require.NoError(t, err)
	require.NoError(t, svc.StartJobRun(ctx, run.ID))
	var pluginRunID string
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO runs (pipeline_name, source_name, run_id, status) VALUES ('busy-pipeline', 'postgresql', 'r1', 'running') RETURNING id::text`).Scan(&pluginRunID))
	require.NoError(t, svc.SetJobRunPluginRunID(ctx, run.ID, pluginRunID))
	require.NoError(t, svc.BeginJobRunWrite(ctx, run.ID))

	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api/v1/ingestion/schedules/{id}", h.deleteSchedule)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/ingestion/schedules/"+schedule.ID+"?teardown=true", nil))

	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	_, err = svc.GetSchedule(ctx, schedule.ID)
	assert.NoError(t, err, "the pipeline is kept so the delete can be retried")
	got, err := svc.GetJobRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, runs.JobStatusCancelled, got.Status)
}

// Deleting a pipeline that never ran with its assets ticked has nothing to tear down, so the pipeline is still deleted.
func TestTeardownDeleteOfAPipelineThatNeverRan(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.TempDB(t)
	svc := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pool))
	assets := asset.NewService(asset.NewPostgresRepository(pool, quietRecorder{}))
	h := NewHandler(svc, runs.NewService(runs.NewPostgresRepository(pool), assets, nil, nil, nil, quietRecorder{}), nil, nil, nil, &config.Config{}, false)

	schedule, err := svc.CreateSchedule(ctx, "never-ran", "postgresql", map[string]interface{}{}, "", true, false, false, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api/v1/ingestion/schedules/{id}", h.deleteSchedule)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/ingestion/schedules/"+schedule.ID+"?teardown=true", nil))

	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	_, err = svc.GetSchedule(ctx, schedule.ID)
	assert.ErrorIs(t, err, runs.ErrScheduleNotFound, "the pipeline is deleted")
}

// quietRecorder drops the query metrics the repositories record.
type quietRecorder struct{}

func (quietRecorder) RecordSearchQuery(context.Context, string, string)               {}
func (quietRecorder) RecordAssetView(context.Context, string, string, string, string) {}
func (quietRecorder) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (quietRecorder) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (quietRecorder) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }
