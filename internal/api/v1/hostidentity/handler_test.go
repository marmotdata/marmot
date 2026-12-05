package hostidentity

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/hostidentity"
)

const tokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// inCluster is a detector for a server running in a Kubernetes pod.
func inCluster() hostidentity.Detector {
	return hostidentity.Detector{
		Getenv: func(key string) string {
			if key == "KUBERNETES_SERVICE_HOST" {
				return "10.0.0.1"
			}
			return ""
		},
		Open: func(path string) (io.ReadCloser, error) {
			if path != tokenFile {
				return nil, fs.ErrNotExist
			}
			return io.NopCloser(strings.NewReader("not-a-real-token")), nil
		},
	}
}

// serve runs the route's permission check and handler as a service account with the given permissions, skipping WithAuth, which the principal stands in for.
func serve(t *testing.T, perms []string) *httptest.ResponseRecorder {
	t.Helper()
	routes := NewHandler(inCluster(), nil, nil, nil).Routes()
	require.Len(t, routes, 1)
	route := routes[0]
	require.Len(t, route.Middleware, 2, "auth and a permission check")
	next := route.Handler
	next = route.Middleware[1](next)

	ctx := context.WithValue(context.Background(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa1", "setup-bot", nil, perms))
	rec := httptest.NewRecorder()
	next(rec, httptest.NewRequest(http.MethodGet, route.Path, nil).WithContext(ctx))
	return rec
}

func TestListShowsIdentitiesToThoseWhoSetUpSources(t *testing.T) {
	rec := serve(t, []string{"ingestion:view", "ingestion:manage"})
	require.Equal(t, http.StatusOK, rec.Code)

	var body ListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, []hostidentity.Identity{{Name: hostidentity.Kubernetes}}, body.Identities)
	assert.NotContains(t, rec.Body.String(), "not-a-real-token", "the token itself is never returned")
}

func TestListRefusesViewers(t *testing.T) {
	rec := serve(t, []string{"ingestion:view"})
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotContains(t, rec.Body.String(), hostidentity.Kubernetes)
}
