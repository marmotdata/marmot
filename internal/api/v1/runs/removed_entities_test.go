package runs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// A source may have closed what a run removed, so its name is only for those who run pipelines.
func TestRunEntities_NameWhatIsGoneOnlyToThoseWhoRunPipelines(t *testing.T) {
	e := newBatchEnv(t)
	code, _ := e.post(t, "warehouse", twoTables)
	require.Equal(t, http.StatusOK, code)
	all, _, _, err := e.runs.ListRunsWithFilters(t.Context(), nil, nil, 1, 0)
	require.NoError(t, err)
	code, _ = e.post(t, "warehouse", `{"read_in_full":true,"assets":[{"name":"customers","type":"Table","providers":["PostgreSQL"]}]}`)
	require.Equal(t, http.StatusOK, code)
	require.False(t, e.exists(t, ordersMRN))

	get := func(permissions ...string) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+all[0].ID+"/entities", nil)
		req.SetPathValue("id", all[0].ID)
		req = req.WithContext(context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa-1", "reader", nil, permissions)))
		rec := httptest.NewRecorder()
		e.handler.getRunEntities(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"total":2`)
		assert.Contains(t, rec.Body.String(), customersMRN)
		return rec.Body.String()
	}
	assert.Contains(t, get("ingestion:view", "ingestion:manage"), ordersMRN)
	assert.NotContains(t, get("ingestion:view"), "orders")
}
