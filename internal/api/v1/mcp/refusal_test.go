package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// The route's own checks, after signing in: who may not read the catalog is told so, and never what the permission is called.
func TestWhoMayNotReadTheCatalogIsToldWhatIsMissing(t *testing.T) {
	for _, route := range (&Handler{}).Routes() {
		if route.Method == http.MethodOptions {
			continue
		}
		for _, held := range [][]string{{"assets:query"}, {"assets:query", "assets:view"}, {"assets:view", "glossary:view"}} {
			reached := false
			h := func(http.ResponseWriter, *http.Request) { reached = true }
			for i := len(route.Middleware) - 1; i > 0; i-- {
				h = route.Middleware[i](h)
			}
			r := httptest.NewRequest(route.Method, route.Path, nil)
			r = r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa", "reports", nil, held)))
			w := httptest.NewRecorder()
			h(w, r)
			if reached || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "MCP needs a role that can read the catalog, such as user, which an administrator can give you.") {
				t.Errorf("%s with %v: %d %s, reached %v", route.Method, held, w.Code, w.Body, reached)
			}
		}
	}
}
