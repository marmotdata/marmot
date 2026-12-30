package runs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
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
	by   string
	err  error
	slow chan struct{}
}

func (m *missingRuns) GetRun(context.Context, string) (*plugin.Run, error) {
	return &plugin.Run{Summary: &plugin.RunSummary{Missing: &plugin.MissingAssets{Count: 2000, Removed: 300, Removing: true}}}, nil
}

func (m *missingRuns) RemoveMissing(_ context.Context, _, by string) (*runs.RemoveMissingResponse, error) {
	m.by = by
	if m.slow != nil {
		<-m.slow
	}
	if m.err != nil {
		return nil, m.err
	}
	return &runs.RemoveMissingResponse{AssetsDeleted: 3, Missing: &plugin.MissingAssets{Types: []plugin.MissingType{{Type: "View", Count: 3}}, RemovedBy: by}}, nil
}

func press(service runs.Service, may map[string]bool) *httptest.ResponseRecorder {
	h := NewHandler(service, presser{may: may}, nil, nil, &config.Config{})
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
	return rec
}

func TestALongRemovalAnswersHowFarItIs(t *testing.T) {
	after := answerRemovalAfter
	answerRemovalAfter = time.Millisecond
	t.Cleanup(func() { answerRemovalAfter = after })
	slow := make(chan struct{})
	defer close(slow)
	rec := press(&missingRuns{slow: slow}, map[string]bool{"ingestion:manage": true, "assets:manage": true})
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var got struct{ Missing map[string]any }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, true, got.Missing["removing"])
	assert.EqualValues(t, 300, got.Missing["removed"])
}

// waitingRuns is held up by a removal until the run ends.
type waitingRuns struct {
	runs.Service
	ended atomic.Bool
}

func (m *waitingRuns) GetByRunID(context.Context, string) (*plugin.Run, error) {
	run := &plugin.Run{Owner: "user:ana", Status: plugin.StatusRunning}
	if m.ended.Load() {
		run.Status = plugin.StatusCancelled
	}
	return run, nil
}

func (m *waitingRuns) RecordZoneBindings(context.Context, string, []asset.ZoneBinding) error {
	return nil
}

func (m *waitingRuns) WaitForRemoval(ctx context.Context, _ string) error {
	if m.ended.Swap(true) {
		return runs.ErrInvalidStatus
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestABatchHearsToWaitForARemovalOrThatItsRunWasCancelled(t *testing.T) {
	most := waitForRemovalAtMost
	waitForRemovalAtMost = time.Millisecond
	t.Cleanup(func() { waitForRemovalAtMost = most })
	service := &waitingRuns{}
	h := NewHandler(service, nil, nil, nil, &config.Config{})
	send := func() (int, string) {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"run_id":"r"}`))
		rec := httptest.NewRecorder()
		h.batchCreateAssets(rec, r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, person("ana"))))
		return rec.Code, rec.Body.String()
	}
	code, said := send()
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Contains(t, said, `"code":"wait"`)
	code, said = send()
	assert.Equal(t, http.StatusConflict, code)
	assert.Contains(t, said, `"code":"cancelled"`)
}

func TestCancellingARunWhoseMissingAssetsAreBeingRemovedSaysSo(t *testing.T) {
	h := NewHandler(&missingRuns{}, nil, nil, nil, &config.Config{})
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.SetPathValue("id", "6f1c1d2e-8a5b-4c3d-9e7f-0a1b2c3d4e5f")
	rec := httptest.NewRecorder()
	h.cancelRun(rec, r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, account("root", auth.AdminRoleName))))
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "being removed, which can't be cancelled")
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
			rec := press(service, c.may)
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
