package datahub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// fake is a DataHub GraphQL endpoint serving testdata/<operation>.json, or testdata/<operation>.<scrollId>.json for a later page. The bodies use only fields DataHub's published schema defines, and every query the plugin sends was checked against that schema.
type fake struct {
	t         *testing.T
	server    *httptest.Server
	mu        sync.Mutex
	requests  []graphQLRequest
	overrides map[string]string
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, overrides: map[string]string{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/api/graphql" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		http.Error(w, `{"message":"Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var req graphQLRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()

	key := req.OperationName
	if input, ok := req.Variables["input"].(map[string]any); ok {
		if id, ok := input["scrollId"].(string); ok && id != "" {
			key += "." + id
		}
	}
	if body, ok := f.overrides[key]; ok {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
		return
	}
	body, err := os.ReadFile(filepath.Join("testdata", key+".json"))
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"scrollAcrossEntities":{"nextScrollId":null,"total":0,"searchResults":[]}}}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (f *fake) calls(operation string) []graphQLRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []graphQLRequest
	for _, r := range f.requests {
		if r.OperationName == operation {
			out = append(out, r)
		}
	}
	return out
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{
		"url":       f.server.URL,
		"token":     "test-token",
		"env_zones": map[string]any{"PROD": "prod"},
	}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	s := &Source{}
	result, err := s.Discover(t.Context(), f.config(extra))
	require.NoError(t, err)
	return result
}

func assetByMRN(result *pluginsdk.DiscoveryResult, m string) *pluginsdk.Asset {
	for i := range result.Assets {
		if result.Assets[i].MRN != nil && *result.Assets[i].MRN == m {
			return &result.Assets[i]
		}
	}
	return nil
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return raw
}
