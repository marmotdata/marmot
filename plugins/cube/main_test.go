package main_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool manifest, and Validate must refuse a config without credentials.
func TestBinary(t *testing.T) {
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "cube", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsDataPreview)
	assert.False(t, meta.SupportsQuery)
	assert.Len(t, meta.Tools, 3)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"base_url": "https://cube.example.com"})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"base_url": "https://cube.example.com", "api_secret": "s"})
	assert.NoError(t, err)
}

// TestToolsOverTheWire plans the build tool and executes the query tool through the built binary against a small Cube stand-in serving the extended meta in cube/testdata.
func TestToolsOverTheWire(t *testing.T) {
	meta, err := os.ReadFile("cube/testdata/meta.json")
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cubejs-api/v1/meta":
			_, _ = w.Write(meta)
		case "/cubejs-api/v1/load":
			_, _ = w.Write([]byte(`{"data":[{"orders.status":"completed","orders.count":"2"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	bin := plugintest.Build(t, ".")
	ctx := context.Background()
	config := pluginsdk.RawConfig{"base_url": srv.URL, "api_secret": "s", "allow_pre_aggregation_builds": true}
	stamp := func(tool string, params map[string]any) pluginsdk.ToolRequest {
		return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:5e1f0000-0000-4000-8000-000000000001"}
	}

	res, err := bin.ExecuteTool(ctx, config, stamp("run_semantic_query", map[string]any{"measures": "orders.count", "dimensions": "orders.status", "limit": 10}))
	require.NoError(t, err)
	var out struct {
		Rows [][]any `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, [][]any{{"completed", "2"}}, out.Rows)

	plan, err := bin.PlanTool(ctx, config, stamp("build_pre_aggregation", map[string]any{"pre_aggregation": "orders.daily_by_status"}))
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Precondition)

	_, err = bin.ExecuteTool(ctx, config, stamp("run_semantic_query", map[string]any{"measures": "orders.count", "limit": 501}))
	assert.Error(t, err, "Serve holds the limit to the manifest")
}
