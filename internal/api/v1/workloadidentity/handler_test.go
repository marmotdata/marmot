package workloadidentity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/pkg/config"
)

type memKeys struct {
	mu     sync.Mutex
	values map[string]string
}

func (m *memKeys) GetSigningKey(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[key]
	if !ok {
		return "", auth.ErrNotFound
	}
	return v, nil
}

func (m *memKeys) StoreSigningKey(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[key] = value
	return nil
}

func call(t *testing.T, h http.HandlerFunc, method, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, "/", strings.NewReader(body)))
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// The well-known documents are public and cacheable; the issuer's details
// and its key rotation sit behind permissions, rotation behind the
// administrators' one.
func TestRoutesAndPermissions(t *testing.T) {
	h := NewHandler(workloadidentity.New("https://marmot.example.com", &memKeys{}), nil, nil, &config.Config{})
	middleware := map[string]int{}
	for _, r := range h.Routes() {
		middleware[r.Method+" "+r.Path] = len(r.Middleware)
	}
	assert.Equal(t, map[string]int{
		"GET /.well-known/openid-configuration":      0,
		"GET /.well-known/jwks.json":                 0,
		"GET /api/v1/workload-identity":              2,
		"POST /api/v1/workload-identity/keys/rotate": 2,
	}, middleware)

	rec, doc := call(t, h.discovery, http.MethodGet, "")
	assert.Equal(t, "public, max-age=3600", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "https://marmot.example.com/.well-known/jwks.json", doc["jwks_uri"])
}

// A graceful rotation publishes the next key beside the signing one; an
// immediate one leaves only the new key.
func TestRotateShowsTheKeys(t *testing.T) {
	h := NewHandler(workloadidentity.New("https://marmot.example.com", &memKeys{}, workloadidentity.Options{PipelineSubject: workloadidentity.PipelineSubjectID}), nil, nil, &config.Config{})
	_, info := call(t, h.get, http.MethodGet, "")
	assert.Equal(t, "id", info["pipeline_subject"])
	require.Len(t, info["keys"], 1)

	rec, info := call(t, h.rotate, http.MethodPost, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	keys := info["keys"].([]any)
	require.Len(t, keys, 2)
	assert.Equal(t, "next", keys[1].(map[string]any)["state"])
	rec, jwks := call(t, h.jwks, http.MethodGet, "")
	assert.Equal(t, "public, max-age=300", rec.Header().Get("Cache-Control"))
	assert.Len(t, jwks["keys"], 2)

	_, info = call(t, h.rotate, http.MethodPost, `{"immediate": true}`)
	require.Len(t, info["keys"], 1)
	assert.Equal(t, "signing", info["keys"].([]any)[0].(map[string]any)["state"])

	rec, _ = call(t, h.rotate, http.MethodPost, `{"overlap_hours": -1}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}
