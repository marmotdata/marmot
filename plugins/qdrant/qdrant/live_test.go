package qdrant

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// liveURLEnv names a Qdrant seeded with test/e2e/plugins/qdrant/fixture/seed.json. The end-to-end test sets it and runs this test after its catalog checks; without it the test skips.
const liveURLEnv = "QDRANT_LIVE_URL"

// The compiled plugin, over the plugin protocol, reads and counts points, previews a collection and switches an alias in a real Qdrant and back with the undo it returned.
func TestLiveQdrant(t *testing.T) {
	base := os.Getenv(liveURLEnv)
	if base == "" {
		t.Skip(liveURLEnv + " is not set")
	}
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	config := pluginsdk.RawConfig{"url": base, "tools": map[string]any{"collections": []any{"products_v1", "products_v2"}, "aliases": []any{"products"}}}
	call := func(tool string, params map[string]any) pluginsdk.ToolRequest {
		return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:e2e"}
	}

	counted, err := bin.ExecuteTool(ctx, config, call(toolCountPoints, map[string]any{"collection": "products_v1", "field": "category", "value": "kitchen"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"collection":"products_v1","count":2,"exact":true,"field":"category","value":"kitchen"}`, string(counted.Output))

	info, err := bin.ExecuteTool(ctx, config, call(toolCollectionInfo, map[string]any{"collection": "products_v1"}))
	require.NoError(t, err)
	var state struct {
		PointsCount int64    `json:"points_count"`
		Aliases     []string `json:"aliases"`
	}
	require.NoError(t, json.Unmarshal(info.Output, &state))
	assert.Equal(t, int64(3), state.PointsCount)
	assert.Equal(t, []string{"products"}, state.Aliases)
	assert.True(t, info.Untrusted)

	columns, rows, err := bin.FetchSampleData(ctx, config, &pluginsdk.Asset{Type: collectionType, Metadata: map[string]any{"collection_name": "products_v1"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"id", "category", "details", "name", "price", "tenant"}, columns)
	assert.Len(t, rows, 3)

	// An alias outside tools.aliases is refused before anything is read.
	_, err = bin.PlanTool(ctx, config, call(toolSwitchAlias, map[string]any{"alias": "reviews_current", "collection": "products_v2"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)

	req := call(toolSwitchAlias, map[string]any{"alias": "products", "collection": "products_v2"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"collection":"products_v1"}`, string(plan.Before))
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	assert.Equal(t, "products_v2", liveAliasTarget(t, base, "products"))
	require.NotNil(t, done.Undo)
	assert.Equal(t, map[string]any{"alias": "products", "collection": "products_v1"}, done.Undo.Params)

	// The old plan no longer matches: the alias has moved.
	_, err = bin.ExecuteTool(ctx, config, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)

	undo := call(done.Undo.Tool, done.Undo.Params)
	undoPlan, err := bin.PlanTool(ctx, config, undo)
	require.NoError(t, err)
	undo.Precondition = undoPlan.Precondition
	_, err = bin.ExecuteTool(ctx, config, undo)
	require.NoError(t, err)
	assert.Equal(t, "products_v1", liveAliasTarget(t, base, "products"))
}

func liveAliasTarget(t *testing.T, base, name string) string {
	t.Helper()
	resp, err := http.Get(base + "/aliases") //nolint:gosec // G704: the test reads the Qdrant its caller named
	require.NoError(t, err)
	defer resp.Body.Close()
	var out struct {
		Result struct {
			Aliases []alias `json:"aliases"`
		} `json:"result"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	for _, a := range out.Result.Aliases {
		if a.AliasName == name {
			return a.CollectionName
		}
	}
	return ""
}
