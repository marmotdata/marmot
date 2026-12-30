package suggestions

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/suggest"
)

type fake struct {
	ignored, restored string
	err               error
	told              []bool
}

func (f *fake) Restore(_ context.Context, id string, told bool) error {
	f.told = append(f.told, told)
	if f.err == nil && id != "one" {
		return suggest.ErrNotFound
	}
	f.restored = id
	return f.err
}

func (f *fake) List(context.Context) ([]suggest.Suggestion, error) {
	return []suggest.Suggestion{{ID: "one", PluginID: "postgresql", Seen: suggest.Seen{Name: "shop-db"}}, {ID: "two", PluginID: "redis"}}, f.err
}

func (f *fake) Ignore(_ context.Context, id, _ string, told bool) error {
	f.told = append(f.told, told)
	if f.err == nil && id != "one" {
		return suggest.ErrNotFound
	}
	f.ignored = id
	return f.err
}

// call sends a request through a mux as the server does, as a service account with the given permissions, which stands in for WithAuth.
func call(t *testing.T, f *fake, perms []string, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	for _, route := range NewHandler(f, nil, nil, nil).Routes() {
		require.Len(t, route.Middleware, 3, "auth and two permission checks")
		next := route.Handler
		for i := len(route.Middleware) - 1; i > 0; i-- {
			next = route.Middleware[i](next)
		}
		mux.HandleFunc(route.Method+" "+route.Path, next)
	}
	ctx := context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa1", "setup-bot", nil, perms))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil).WithContext(ctx))
	return rec
}

func TestOnlyWhoMayConnectAndSeeAssetsIsTold(t *testing.T) {
	for _, tc := range []struct {
		perms []string
		want  int
	}{
		{nil, http.StatusForbidden},
		{[]string{"ingestion:view", "assets:view"}, http.StatusForbidden},
		{[]string{"ingestion:manage"}, http.StatusForbidden},
		{[]string{"ingestion:manage", "assets:view"}, http.StatusOK},
	} {
		f := &fake{}
		rec := call(t, f, tc.perms, http.MethodGet, "/api/v1/ingestion/suggestions")
		assert.Equal(t, tc.want, rec.Code, tc.perms)
		assert.Equal(t, tc.want == http.StatusOK, strings.Contains(rec.Body.String(), "shop-db"), tc.perms)

		rec = call(t, f, tc.perms, http.MethodDelete, "/api/v1/ingestion/suggestions/one")
		assert.Equal(t, tc.want == http.StatusOK, rec.Code == http.StatusNoContent, tc.perms)
		assert.Equal(t, tc.want == http.StatusOK, f.ignored == "one", tc.perms)

		rec = call(t, f, tc.perms, http.MethodPost, "/api/v1/ingestion/suggestions/one/restore")
		assert.Equal(t, tc.want == http.StatusOK, rec.Code == http.StatusNoContent, tc.perms)
		assert.Equal(t, tc.want == http.StatusOK, f.restored == "one", tc.perms)
	}
}

func TestListIsCutAndCounted(t *testing.T) {
	allowed := []string{"ingestion:manage", "assets:view"}
	rec := call(t, &fake{}, allowed, http.MethodGet, "/api/v1/ingestion/suggestions?limit=1")
	assert.JSONEq(t, `{"suggestions":[{"id":"one","plugin_id":"postgresql","name":"","address":"","config":null,"seen":{"kind":"","name":"shop-db","host":""}}],"total":2}`, rec.Body.String())
	assert.Equal(t, http.StatusNotFound, call(t, &fake{}, allowed, http.MethodDelete, "/api/v1/ingestion/suggestions/three").Code)
	assert.Equal(t, http.StatusNotFound, call(t, &fake{}, allowed, http.MethodPost, "/api/v1/ingestion/suggestions/three/restore").Code)
}

func TestErrorsSayNothingOfTheDatabase(t *testing.T) {
	f := &fake{err: errors.New("dial tcp 192.0.2.1:5432")}
	for _, method := range []string{http.MethodGet, http.MethodDelete, http.MethodPost} {
		path := "/api/v1/ingestion/suggestions"
		if method == http.MethodDelete {
			path += "/one"
		}
		if method == http.MethodPost {
			path += "/one/restore"
		}
		rec := call(t, f, []string{"ingestion:manage", "assets:view"}, method, path)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.NotContains(t, rec.Body.String(), "192.0.2.1")
	}
}

type signIns struct{ auth.Service }

func (signIns) ValidateToken(_ context.Context, token string) (*auth.Claims, error) {
	switch token {
	case "person":
		return &auth.Claims{}, nil
	case "app":
		return &auth.Claims{ClientID: "a client"}, nil
	}
	return nil, errors.New("no such token")
}

type seeing bool

func (s seeing) Sees(context.Context, auth.Principal, []string) (map[string]bool, error) {
	return nil, nil
}

func (s seeing) SeesEverything(context.Context, auth.Principal) (bool, error) { return bool(s), nil }

// Only whom Home tells of a source that would help may settle it.
func TestOnlyWhoIsToldOnHomeSettlesWhatWouldHelp(t *testing.T) {
	for name, tc := range map[string]struct {
		token string
		kind  string
		sees  bool
		want  bool
	}{
		"a person who sees everything": {"person", auth.CredentialSession, true, true},
		"a person who does not":        {"person", auth.CredentialSession, false, false},
		"an app they signed in to":     {"app", auth.CredentialSession, true, false},
		"a key":                        {"", auth.CredentialUserAPIKey, true, false},
		"nobody known":                 {"", "", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{}
			h := NewHandler(f, nil, signIns{}, nil).WithSight(seeing(tc.sees))
			ctx := context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa1", "a", nil, nil))
			if tc.kind != "" {
				ctx = context.WithValue(ctx, common.ContextKey("credential"), auth.Credential{Type: tc.kind})
			}
			for _, call := range []http.HandlerFunc{h.ignore, h.restore} {
				r := httptest.NewRequest(http.MethodDelete, "/", nil).WithContext(ctx)
				r.SetPathValue("id", "one")
				if tc.token != "" {
					r.Header.Set("Authorization", "Bearer "+tc.token)
				}
				call(httptest.NewRecorder(), r)
			}
			assert.Equal(t, []bool{tc.want, tc.want}, f.told)
		})
	}
}
