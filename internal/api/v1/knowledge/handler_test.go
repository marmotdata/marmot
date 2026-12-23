package knowledge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/limits"
)

// fakeService answers status changes; every other method is left to the embedded nil interface, so a test that reaches one fails loudly.
type fakeService struct {
	knowledge.Service
	err   error
	calls []knowledge.TransitionInput
	by    []knowledge.Actor
}

func (f *fakeService) Transition(_ context.Context, assetID string, in knowledge.TransitionInput, by knowledge.Actor) (*knowledge.Entry, error) {
	f.calls = append(f.calls, in)
	f.by = append(f.by, by)
	if f.err != nil {
		return nil, f.err
	}
	return &knowledge.Entry{AssetID: assetID, Kind: "decision", Status: in.To}, nil
}

func serve(h *Handler, method, path, body string, p auth.Principal) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, rt := range h.Routes() {
		fn := rt.Handler
		// Skip WithAuth, the first middleware; the permission gate after it runs as served.
		for i := len(rt.Middleware) - 1; i >= 1; i-- {
			fn = rt.Middleware[i](fn)
		}
		mux.HandleFunc(rt.Method+" "+rt.Path, fn)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := r.Context()
	if p != nil {
		ctx = context.WithValue(ctx, common.PrincipalContextKey, p)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r.WithContext(ctx))
	return w
}

func TestEveryRouteIsAuthenticatedAndGated(t *testing.T) {
	for _, route := range NewHandler(nil, nil, nil, nil, nil).Routes() {
		assert.GreaterOrEqual(t, len(route.Middleware), 2, "%s %s", route.Method, route.Path)
	}
}

func TestChangingStatusNeedsManageAndANamedCaller(t *testing.T) {
	const path = "/api/v1/knowledge/entries/d1/status"
	const body = `{"to":"accepted","from":"proposed"}`
	for name, tc := range map[string]struct {
		perms []string
		want  int
	}{
		"view is not enough": {[]string{"assets:view"}, http.StatusForbidden},
		"no permissions":     {nil, http.StatusForbidden},
		"manage":             {[]string{"assets:manage"}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			bob := auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, tc.perms)
			svc := &fakeService{}
			w := serve(&Handler{service: svc}, http.MethodPost, path, body, bob)
			assert.Equal(t, tc.want, w.Code, w.Body.String())
			if tc.want != http.StatusOK {
				assert.Empty(t, svc.calls, "nothing changes when refused")
				return
			}
			require.Len(t, svc.calls, 1)
			assert.Equal(t, knowledge.TransitionInput{To: "accepted", From: "proposed"}, svc.calls[0])
			assert.Equal(t, knowledge.Actor{Name: "release-bot", Subject: bob.AuditSubject()}, svc.by[0], "the change is recorded against the caller")
		})
	}
}

// A change nobody can be named for is refused before the service is reached.
func TestChangingStatusNeedsACaller(t *testing.T) {
	svc := &fakeService{}
	w := serve(&Handler{service: svc}, http.MethodPost, "/api/v1/knowledge/entries/d1/status", `{"to":"accepted"}`, nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, svc.calls)
}

func TestChangingStatusSaysWhatWentWrong(t *testing.T) {
	bob := auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, []string{"assets:manage"})
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"changed since":  {knowledge.ErrStale, http.StatusConflict},
		"missing field":  {knowledge.ErrInvalid, http.StatusBadRequest},
		"no such entry":  {knowledge.ErrNotFound, http.StatusNotFound},
		"database error": {assert.AnError, http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			w := serve(&Handler{service: &fakeService{err: tc.err}}, http.MethodPost, "/api/v1/knowledge/entries/d1/status", `{"to":"accepted"}`, bob)
			assert.Equal(t, tc.want, w.Code)
			assert.NotContains(t, w.Body.String(), assert.AnError.Error(), "internal errors stay in the log")
		})
	}
}

type fakeNotes struct {
	err  error
	made []notes.CreateInput
}

func (f *fakeNotes) Create(_ context.Context, _ auth.Principal, in notes.CreateInput) (*knowledge.Entry, error) {
	f.made = append(f.made, in)
	if f.err != nil {
		return nil, f.err
	}
	return &knowledge.Entry{AssetID: "e1", Kind: in.Kind, Status: "proposed"}, nil
}

const newEntry = `{"kind":"decision","title":"Read refunds from refunds_v2","content":"Sam and Bob decided it.","links":[{"target_id":"a1"}]}`

func TestCreatingAnEntryNeedsManage(t *testing.T) {
	for name, tc := range map[string]struct {
		perms []string
		want  int
	}{
		"view is not enough": {[]string{"assets:view"}, http.StatusForbidden},
		"no permissions":     {nil, http.StatusForbidden},
		"manage":             {[]string{"assets:manage"}, http.StatusCreated},
	} {
		t.Run(name, func(t *testing.T) {
			n := &fakeNotes{}
			w := serve(&Handler{notes: n}, http.MethodPost, "/api/v1/knowledge/entries", newEntry, auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, tc.perms))
			assert.Equal(t, tc.want, w.Code, w.Body.String())
			if tc.want != http.StatusCreated {
				assert.Empty(t, n.made)
				return
			}
			assert.Equal(t, []notes.CreateInput{{Kind: "decision", Title: "Read refunds from refunds_v2", Content: "Sam and Bob decided it.", Links: []knowledge.LinkInput{{TargetID: "a1"}}, Via: "api"}}, n.made)
			assert.Contains(t, w.Body.String(), `"asset_id":"e1"`)
		})
	}
	n := &fakeNotes{}
	assert.Equal(t, http.StatusUnauthorized, serve(&Handler{notes: n}, http.MethodPost, "/api/v1/knowledge/entries", newEntry, nil).Code)
	assert.Empty(t, n.made)
}

func TestCreatingAnEntrySaysWhatWentWrong(t *testing.T) {
	bob := auth.NewServiceAccountPrincipal("sa1", "release-bot", nil, []string{"assets:manage"})
	for name, tc := range map[string]struct {
		err  error
		want int
		says string
	}{
		"invalid":        {knowledge.ErrInvalid, http.StatusBadRequest, ""},
		"the title used": {&asset.ExistsError{Asset: &asset.Asset{ID: "e0"}}, http.StatusConflict, `"existing_id":"e0"`},
		"over the limit": {&limits.ErrLimitExceeded{Resource: limits.ResourceAssets, Current: 20, Limit: 20}, http.StatusForbidden, "limit_exceeded"},
		"database error": {assert.AnError, http.StatusInternalServerError, "Failed to create the knowledge entry"},
	} {
		t.Run(name, func(t *testing.T) {
			w := serve(&Handler{notes: &fakeNotes{err: tc.err}}, http.MethodPost, "/api/v1/knowledge/entries", newEntry, bob)
			assert.Equal(t, tc.want, w.Code)
			assert.Contains(t, w.Body.String(), tc.says)
			assert.NotContains(t, w.Body.String(), assert.AnError.Error(), "internal errors stay in the log")
		})
	}
}
