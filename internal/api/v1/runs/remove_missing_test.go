package runs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
)

type presser struct {
	user.Service
	may map[string]bool
}

func (presser) ValidateAPIKey(context.Context, string) (*user.User, error) {
	return &user.User{ID: "1", Username: "ana", Name: "Ana", Active: true}, nil
}

func (p presser) HasPermission(_ context.Context, _, resource, action string) (bool, error) {
	return p.may[resource+":"+action], nil
}

type missingRuns struct {
	runs.Service
	by  string
	err error
}

func (m *missingRuns) RemoveMissing(_ context.Context, _, by string) (*runs.RemoveMissingResponse, error) {
	m.by = by
	if m.err != nil {
		return nil, m.err
	}
	return &runs.RemoveMissingResponse{AssetsDeleted: 3, Missing: &plugin.MissingAssets{Types: []plugin.MissingType{{Type: "View", Count: 3}}, RemovedBy: by}}, nil
}

func TestRemovingWhatIsMissingNeedsBothPermissions(t *testing.T) {
	both := map[string]bool{"ingestion:manage": true, "assets:manage": true}
	for name, c := range map[string]struct {
		may  map[string]bool
		err  error
		code int
	}{
		"both":                 {both, nil, http.StatusOK},
		"pipelines alone":      {map[string]bool{"ingestion:manage": true}, nil, http.StatusForbidden},
		"assets alone":         {map[string]bool{"assets:manage": true, "ingestion:view": true}, nil, http.StatusForbidden},
		"a later run looked":   {both, runs.ErrNotLatest, http.StatusConflict},
		"nothing was kept":     {both, runs.ErrInvalidInput, http.StatusBadRequest},
		"a run that isn't one": {both, runs.ErrNotFound, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			service := &missingRuns{err: c.err}
			h := NewHandler(service, presser{may: c.may}, nil, nil, &config.Config{})
			mux := http.NewServeMux()
			for _, r := range h.Routes() {
				handler := r.Handler
				for i := len(r.Middleware) - 1; i >= 0; i-- {
					handler = r.Middleware[i](handler)
				}
				mux.HandleFunc(r.Method+" "+r.Path, handler)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f/remove-missing", nil)
			req.Header.Set("X-API-Key", "k")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			require.Equal(t, c.code, rec.Code, rec.Body.String())
			if c.code == http.StatusForbidden {
				assert.Empty(t, service.by, "nothing was asked for")
				return
			}
			assert.NotEmpty(t, service.by)
			if c.code == http.StatusOK {
				var got runs.RemoveMissingResponse
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
				assert.Equal(t, 3, got.AssetsDeleted)
				assert.Equal(t, service.by, got.Missing.RemovedBy)
			}
		})
	}
}
