package runs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
)

type getOnlyRuns struct{ runs.Service }

func (getOnlyRuns) GetRun(context.Context, string) (*plugin.Run, error) {
	return &plugin.Run{ID: "6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f", Config: plugin.RawPluginConfig{"host": "db.internal", "user": "svc", "tags": []interface{}{"pg"}}}, nil
}

func TestGetRun_ShowsConnectionSettingsOnlyToIngestionManagers(t *testing.T) {
	cases := []struct {
		name  string
		perms []string
		want  map[string]interface{}
	}{
		{"viewer", []string{"ingestion:view"}, map[string]interface{}{"tags": []interface{}{"pg"}}},
		{"manager", []string{"ingestion:view", "ingestion:manage"}, map[string]interface{}{"host": "db.internal", "user": "svc", "tags": []interface{}{"pg"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := auth.NewServiceAccountPrincipal("sa-1", "reader", nil, tc.perms)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f", nil).
				WithContext(context.WithValue(context.Background(), common.PrincipalContextKey, p))
			req.SetPathValue("id", "6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f")
			rec := httptest.NewRecorder()

			(&Handler{runService: getOnlyRuns{}}).getRun(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var got struct {
				Config map[string]interface{} `json:"config"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			assert.Equal(t, tc.want, got.Config)
		})
	}
}

type failedRuns struct{ runs.Service }

const failedRunError = "dial tcp 192.0.2.44:3306: i/o timeout"

func failedRun() *plugin.Run {
	return &plugin.Run{ID: "6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f", Status: plugin.StatusFailed, ErrorMessage: failedRunError, Config: plugin.RawPluginConfig{"host": "192.0.2.44", "tags": []interface{}{"mysql"}}}
}

func (failedRuns) GetRun(context.Context, string) (*plugin.Run, error) { return failedRun(), nil }

func (failedRuns) ListRunsWithFilters(context.Context, []string, []string, int, int) ([]*plugin.Run, int, []string, error) {
	return []*plugin.Run{failedRun()}, 1, nil, nil
}

func TestRunEndpoints_ShowConnectionDetailInErrorsOnlyToIngestionManagers(t *testing.T) {
	cases := []struct {
		name    string
		perms   []string
		manager bool
	}{
		{"viewer", []string{"ingestion:view"}, false},
		{"manager", []string{"ingestion:view", "ingestion:manage"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := auth.NewServiceAccountPrincipal("sa-1", "reader", nil, tc.perms)
			ctx := context.WithValue(context.Background(), common.PrincipalContextKey, p)
			h := &Handler{runService: failedRuns{}}

			getReq := httptest.NewRequest(http.MethodGet, "/api/v1/runs/6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f", nil).WithContext(ctx)
			getReq.SetPathValue("id", "6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f")
			getRec := httptest.NewRecorder()
			h.getRun(getRec, getReq)
			require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())
			var got plugin.Run
			require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &got))

			listRec := httptest.NewRecorder()
			h.listRuns(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil).WithContext(ctx))
			require.Equal(t, http.StatusOK, listRec.Code, listRec.Body.String())
			var listed struct {
				Runs []plugin.Run `json:"runs"`
			}
			require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listed))
			require.Len(t, listed.Runs, 1)

			for _, msg := range []string{got.ErrorMessage, listed.Runs[0].ErrorMessage} {
				if tc.manager {
					assert.Equal(t, failedRunError, msg)
				} else {
					assert.NotContains(t, msg, "192.0.2.44")
					assert.NotContains(t, msg, "3306")
					assert.Contains(t, msg, "i/o timeout")
				}
			}
		})
	}
}
