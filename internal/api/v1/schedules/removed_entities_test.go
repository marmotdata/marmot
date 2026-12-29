package schedules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

type noMetrics struct{ metrics.Recorder }

func (noMetrics) RecordDBQuery(context.Context, string, time.Duration, bool) {}

// A source may have closed what a run removed, so its name is only for those who run pipelines.
func TestJobRunEntities_NameWhatIsGoneOnlyToThoseWhoRunPipelines(t *testing.T) {
	ctx := t.Context()
	pool := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(pool))
	service := runs.NewService(runs.NewPostgresRepository(pool), asset.NewService(asset.NewPostgresRepository(pool, noMetrics{})), nil, nil, nil, noMetrics{})
	h := &Handler{service: schedules, runService: service}

	run, err := service.StartRunAs(ctx, "warehouse", "postgresql", "tester", "user:ana", plugin.RawPluginConfig{})
	require.NoError(t, err)
	job, err := schedules.CreateCLIJobRun(ctx, "warehouse", "postgresql", run.ID, "tester")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO run_entities (id, run_id, entity_type, entity_mrn, entity_name, status, created_at) VALUES (gen_random_uuid(), $1, 'asset', 'mrn://asset/table/postgresql/salaries', 'salaries', 'deleted', NOW())`, run.ID)
	require.NoError(t, err)

	get := func(permissions ...string) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/ingestion/runs/"+job.ID+"/entities", nil)
		req.SetPathValue("id", job.ID)
		req = req.WithContext(context.WithValue(ctx, common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa-1", "reader", nil, permissions)))
		rec := httptest.NewRecorder()
		h.getJobRunEntities(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"total":1`)
		return rec.Body.String()
	}
	assert.Contains(t, get("ingestion:view", "ingestion:manage"), "salaries")
	assert.NotContains(t, get("ingestion:view"), "salaries")
}
