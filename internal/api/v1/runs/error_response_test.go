package runs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type runEndpoint struct {
	name   string
	path   string
	handle func(*Handler, http.ResponseWriter, *http.Request)
}

var runIDEndpoints = []runEndpoint{
	{"get run", "/api/v1/runs/%s", (*Handler).getRun},
	{"list run entities", "/api/v1/runs/%s/entities", (*Handler).getRunEntities},
}

func callRunEndpoint(t *testing.T, h *Handler, ep runEndpoint, id string) (int, common.ErrorResponse) {
	t.Helper()
	p := auth.NewServiceAccountPrincipal("sa-1", "reader", nil, []string{"ingestion:view"})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/x", nil).
		WithContext(context.WithValue(context.Background(), common.PrincipalContextKey, p))
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	req, _ = common.WithRequestID(rec, req)

	ep.handle(h, rec, req)

	var body common.ErrorResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return rec.Code, body
}

// A run id that is not a UUID is the caller's mistake, so it gets a 400 and never reaches the database, whose error text would describe the schema.
func TestRunEndpoints_RejectAMalformedRunIDWithoutDatabaseDetail(t *testing.T) {
	pool := pgtest.TempDB(t)
	h := &Handler{runService: runs.NewService(runs.NewPostgresRepository(pool), nil, nil, nil, nil, nil)}

	for _, ep := range runIDEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			code, body := callRunEndpoint(t, h, ep, "not-a-uuid")

			assert.Equal(t, http.StatusBadRequest, code)
			assert.Equal(t, "Invalid run ID", body.Error)
			assert.NotEmpty(t, body.RequestID)
		})
	}
}

func TestRunEndpoints_ReportAnUnknownRunAsNotFound(t *testing.T) {
	pool := pgtest.TempDB(t)
	h := &Handler{runService: runs.NewService(runs.NewPostgresRepository(pool), nil, nil, nil, nil, nil)}

	for _, ep := range runIDEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			code, body := callRunEndpoint(t, h, ep, uuid.NewString())

			assert.Equal(t, http.StatusNotFound, code)
			assert.Equal(t, "Run not found", body.Error)
		})
	}
}

type failingRuns struct{ runs.Service }

var errStoreDetail = errors.New("getting run: scanning run: ERROR: relation \"runs\" is locked (SQLSTATE 55P03)")

func (failingRuns) GetRun(context.Context, string) (*plugin.Run, error) {
	return nil, errStoreDetail
}

func (failingRuns) ListRunEntities(context.Context, string, string, string, int, int) ([]*runs.RunEntity, int, error) {
	return nil, 0, errStoreDetail
}

// An unexpected failure is logged with the request id and the caller gets only a generic message and that id to quote.
func TestRunEndpoints_KeepStoreErrorsOutOfTheResponse(t *testing.T) {
	h := &Handler{runService: failingRuns{}}
	want := map[string]string{"get run": "Failed to get run", "list run entities": "Failed to list run entities"}

	for _, ep := range runIDEndpoints {
		t.Run(ep.name, func(t *testing.T) {
			code, body := callRunEndpoint(t, h, ep, uuid.NewString())

			assert.Equal(t, http.StatusInternalServerError, code)
			assert.Equal(t, want[ep.name], body.Error)
			assert.NotContains(t, body.Error, "SQLSTATE")
			assert.NotContains(t, body.Error, "scanning run")
			assert.NotEmpty(t, body.RequestID)
		})
	}
}

// storeFailingRuns fails every call the run routes make with an error that carries database detail.
type storeFailingRuns struct{ runs.Service }

func (storeFailingRuns) StartRunAs(context.Context, string, string, string, string, plugin.RawPluginConfig) (*plugin.Run, error) {
	return nil, errStoreDetail
}

func (storeFailingRuns) GetByRunID(context.Context, string) (*plugin.Run, error) {
	return nil, errStoreDetail
}

func (storeFailingRuns) CompleteRun(context.Context, string, plugin.RunStatus, *plugin.RunSummary, string) error {
	return errStoreDetail
}

func (storeFailingRuns) RecordZoneBindings(context.Context, string, []asset.ZoneBinding) error {
	return nil
}

func (storeFailingRuns) ProcessEntities(context.Context, string, []runs.CreateAssetInput, []runs.LineageInput, []runs.DocumentationInput, []runs.StatisticInput, []runs.GlossaryTermInput, string, string, ...runs.NotReadInput) (*runs.ProcessAssetsResponse, error) {
	return nil, errStoreDetail
}

func (storeFailingRuns) DestroyPipeline(context.Context, string) (*runs.DestroyRunResponse, error) {
	return nil, errStoreDetail
}

func (storeFailingRuns) CleanupStaleRuns(context.Context, string, time.Duration) (int, error) {
	return 0, errStoreDetail
}

func (storeFailingRuns) ListRunsWithFilters(context.Context, []string, []string, int, int) ([]*plugin.Run, int, []string, error) {
	return nil, 0, nil, errStoreDetail
}

func (s storeFailingRuns) GetRun(ctx context.Context, id string) (*plugin.Run, error) {
	return failingRuns{}.GetRun(ctx, id)
}

func (s storeFailingRuns) ListRunEntities(ctx context.Context, id, entityType, status string, limit, offset int) ([]*runs.RunEntity, int, error) {
	return failingRuns{}.ListRunEntities(ctx, id, entityType, status, limit, offset)
}

type routeCall struct {
	name   string
	method string
	path   string
	values map[string]string
	body   string
	handle func(*Handler, http.ResponseWriter, *http.Request)
}

func runRoutes() []routeCall {
	id := uuid.NewString()
	return []routeCall{
		{"start", http.MethodPost, "/api/v1/runs/start", nil, `{"pipeline_name":"p","source_name":"s"}`, (*Handler).startRun},
		{"complete", http.MethodPost, "/api/v1/runs/complete", nil, `{"run_id":"r","status":"completed"}`, (*Handler).completeRun},
		{"batch", http.MethodPost, "/api/v1/runs/assets/batch", nil, `{"run_id":"r","pipeline_name":"p","source_name":"s","assets":[]}`, (*Handler).batchCreateAssets},
		{"destroy", http.MethodDelete, "/api/v1/pipelines/p", map[string]string{"pipelineName": "p"}, "", (*Handler).destroyPipeline},
		{"cleanup", http.MethodPost, "/api/v1/runs/cleanup", nil, "", (*Handler).cleanupStaleRuns},
		{"list", http.MethodGet, "/api/v1/runs?pipelines=p", nil, "", (*Handler).listRuns},
		{"get", http.MethodGet, "/api/v1/runs/" + id, map[string]string{"id": id}, "", (*Handler).getRun},
		{"entities", http.MethodGet, "/api/v1/runs/" + id + "/entities", map[string]string{"id": id}, "", (*Handler).getRunEntities},
	}
}

func serveRoute(t *testing.T, h *Handler, rc routeCall) (int, common.ErrorResponse) {
	t.Helper()
	p := auth.NewServiceAccountPrincipal("sa-1", "ingest", nil, []string{"ingestion:view", "ingestion:manage"})
	req := httptest.NewRequest(rc.method, rc.path, strings.NewReader(rc.body)).
		WithContext(context.WithValue(context.Background(), common.PrincipalContextKey, p))
	for k, v := range rc.values {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	req, _ = common.WithRequestID(rec, req)
	rc.handle(h, rec, req)
	var body common.ErrorResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return rec.Code, body
}

// No run route hands a store error's text to its caller: the detail goes to the server log under the request id the response carries.
func TestRunRoutes_KeepStoreErrorsOutOfEveryResponse(t *testing.T) {
	h := &Handler{runService: storeFailingRuns{}}
	for _, rc := range runRoutes() {
		t.Run(rc.name, func(t *testing.T) {
			code, body := serveRoute(t, h, rc)

			assert.Equal(t, http.StatusInternalServerError, code)
			assert.NotContains(t, body.Error, "SQLSTATE")
			assert.NotContains(t, body.Error, "scanning run")
			assert.NotEmpty(t, body.RequestID)
		})
	}
}

// Input Postgres cannot store, such as a NUL byte, reaches the database on these routes, and the error it raises must not come back to the caller.
func TestRunRoutes_HideTheDatabaseErrorForInputItCannotStore(t *testing.T) {
	pool := pgtest.TempDB(t)
	h := &Handler{runService: runs.NewService(runs.NewPostgresRepository(pool), nil, nil, nil, nil, nil)}
	calls := []routeCall{
		{"list", http.MethodGet, "/api/v1/runs?pipelines=a%00b", nil, "", (*Handler).listRuns},
		{"start", http.MethodPost, "/api/v1/runs/start", nil, `{"pipeline_name":"a\u0000b","source_name":"s"}`, (*Handler).startRun},
		{"complete", http.MethodPost, "/api/v1/runs/complete", nil, `{"run_id":"a\u0000b","status":"completed"}`, (*Handler).completeRun},
		{"batch", http.MethodPost, "/api/v1/runs/assets/batch", nil, `{"run_id":"a\u0000b","pipeline_name":"p","source_name":"s","assets":[]}`, (*Handler).batchCreateAssets},
		{"destroy", http.MethodDelete, "/api/v1/pipelines/a%00b", map[string]string{"pipelineName": "a\x00b"}, "", (*Handler).destroyPipeline},
	}
	for _, rc := range calls {
		t.Run(rc.name, func(t *testing.T) {
			code, body := serveRoute(t, h, rc)

			assert.GreaterOrEqual(t, code, 400)
			assert.NotContains(t, body.Error, "SQLSTATE")
			assert.NotContains(t, body.Error, "ERROR:")
		})
	}
}

func TestCompleteRun_AnswersAnUnknownOrMissingRunAsTheCallersMistake(t *testing.T) {
	pool := pgtest.TempDB(t)
	h := &Handler{runService: runs.NewService(runs.NewPostgresRepository(pool), nil, nil, nil, nil, nil)}

	code, body := serveRoute(t, h, routeCall{"unknown", http.MethodPost, "/api/v1/runs/complete", nil, `{"run_id":"no-such-run","status":"completed"}`, (*Handler).completeRun})
	assert.Equal(t, http.StatusNotFound, code, body.Error)
	assert.Equal(t, "Run not found", body.Error)

	code, body = serveRoute(t, h, routeCall{"missing", http.MethodPost, "/api/v1/runs/complete", nil, `{"status":"completed"}`, (*Handler).completeRun})
	assert.Equal(t, http.StatusBadRequest, code, body.Error)
}

// Destroying a pipeline that never ran has nothing to remove: it answers an empty result, so a teardown before the first run still succeeds, and records no destroy run for a name nothing knows.
func TestDestroyPipeline_AnswersAnUnknownPipelineEmptyWithoutARun(t *testing.T) {
	pool := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(pool, quietRecorder{}))
	h := &Handler{runService: runs.NewService(runs.NewPostgresRepository(pool), assets, nil, nil, nil, quietRecorder{})}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/pipelines/never-ran", nil)
	req.SetPathValue("pipelineName", "never-ran")
	rec := httptest.NewRecorder()
	h.destroyPipeline(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got runs.DestroyRunResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, runs.DestroyRunResponse{DeletedEntityMRNs: []string{}}, got)
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM runs WHERE pipeline_name = 'never-ran'`).Scan(&n))
	assert.Zero(t, n, "a destroy run was recorded for a pipeline that never ran")
}

// quietRecorder drops the query metrics the repositories record.
type quietRecorder struct{}

func (quietRecorder) RecordSearchQuery(context.Context, string, string)               {}
func (quietRecorder) RecordAssetView(context.Context, string, string, string, string) {}
func (quietRecorder) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (quietRecorder) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (quietRecorder) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }
