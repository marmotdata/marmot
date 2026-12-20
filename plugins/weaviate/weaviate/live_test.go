package weaviate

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
)

// liveURLEnv names a Weaviate seeded with test/e2e/plugins/weaviate/fixture/seed.json. The end-to-end test sets it, and liveKeyEnv, and runs this test after its catalog checks; without it the test skips.
const (
	liveURLEnv = "WEAVIATE_LIVE_URL"
	liveKeyEnv = "WEAVIATE_LIVE_API_KEY"
)

// The compiled plugin, over the plugin protocol, counts objects, reads shard status, previews collections, backs one up, and deactivates a tenant and switches an alias in a real Weaviate, then puts both back with the undo it returned.
func TestLiveWeaviate(t *testing.T) {
	base := os.Getenv(liveURLEnv)
	if base == "" {
		t.Skip(liveURLEnv + " is not set")
	}
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	config := pluginsdk.RawConfig{"url": base, "api_key": os.Getenv(liveKeyEnv), "tools": map[string]any{"collections": []any{"Author", "Ticket"}, "aliases": []any{"Writers"}}}
	call := func(tool string, params map[string]any) pluginsdk.ToolRequest {
		return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:e2e"}
	}
	write := func(req pluginsdk.ToolRequest) *pluginsdk.ToolResult {
		t.Helper()
		plan, err := bin.PlanTool(ctx, config, req)
		require.NoError(t, err)
		req.Precondition = plan.Precondition
		res, err := bin.ExecuteTool(ctx, config, req)
		require.NoError(t, err)
		return res
	}

	counted, err := bin.ExecuteTool(ctx, config, call(toolCountObjects, map[string]any{"collection": "Author", "property": "age", "operator": "GreaterThan", "value": "30"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"collection":"Author","count":1,"filter":{"property":"age","operator":"GreaterThan","value":"30"}}`, string(counted.Output))

	counted, err = bin.ExecuteTool(ctx, config, call(toolCountObjects, map[string]any{"collection": "Ticket", "tenant": "acme"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"collection":"Ticket","tenant":"acme","count":1}`, string(counted.Output))

	st, err := bin.ExecuteTool(ctx, config, call(toolCollectionStatus, map[string]any{"collection": "Ticket"}))
	require.NoError(t, err)
	var state struct {
		Shards []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"shards"`
	}
	require.NoError(t, json.Unmarshal(st.Output, &state))
	statuses := map[string]string{}
	for _, s := range state.Shards {
		statuses[s.Name] = s.Status
	}
	// A cold tenant's shard is not loaded.
	assert.Equal(t, map[string]string{"acme": "READY", "globex": "UNAVAILABLE"}, statuses)

	cols, rows, err := bin.FetchSampleData(ctx, config, &pluginsdk.Asset{Type: collectionType, Metadata: map[string]any{"collection_name": "Article"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"_id", "title", "published", "tags", "writtenBy", "meta"}, cols)
	require.Len(t, rows, 1)
	assert.Equal(t, []any{"weaviate://localhost/Author/36ddd591-2dee-4e7e-a3cc-eb86d30a4303"}, rows[0][4])

	cols, rows, err = bin.FetchSampleData(ctx, config, &pluginsdk.Asset{Type: collectionType, Metadata: map[string]any{"collection_name": "Ticket"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"_id", "_tenant", "subject"}, cols)
	assert.Equal(t, [][]any{{"000b1ff6-703a-47fc-abeb-b245ef139eae", "acme", "Broken"}}, rows)

	backup := write(call(toolCreateBackup, map[string]any{"collection": "Author"}))
	assert.JSONEq(t, `{"backup_id":"`+backupID("task_run:e2e", "Author")+`","backend":"filesystem","status":"SUCCESS"}`, string(backup.After))

	off := write(call(toolDeactivateTenant, map[string]any{"collection": "Ticket", "tenant": "acme"}))
	require.NotNil(t, off.Undo)
	undo := *off.Undo
	undo.Identity, undo.Origin = "user:ada@example.com", "task_run:e2e"
	write(undo)

	switched := write(call(toolSwitchAlias, map[string]any{"alias": "Writers", "collection": "Article"}))
	require.NotNil(t, switched.Undo)
	undo = *switched.Undo
	undo.Identity, undo.Origin = "user:ada@example.com", "task_run:e2e"
	write(undo)

	// Both changes are back where they started, so the next pipeline run sees the seeded instance.
	c := newClient(&http.Client{}, base, auth{apiKey: os.Getenv(liveKeyEnv)})
	tenants, err := c.tenants(ctx, "Ticket")
	require.NoError(t, err)
	assert.ElementsMatch(t, []tenant{{Name: "acme", ActivityStatus: "HOT"}, {Name: "globex", ActivityStatus: "COLD"}}, tenants)
	a, err := c.getAlias(ctx, "Writers")
	require.NoError(t, err)
	assert.Equal(t, "Author", a.Class)
}
