package rabbitmq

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

// The compiled plugin, over the gRPC protocol Marmot speaks, serves its manifests, discovers the fake broker and plans and runs a read and a write tool. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	withQueue(f, "orders.created", "quorum", 3)
	f.set("GET /api/exchanges/%2F/orders", http.StatusOK, map[string]any{"name": "orders", "vhost": "/", "type": "topic"})
	f.set("GET /api/bindings/%2F/e/orders/q/orders.created", http.StatusOK, []any{})

	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "rabbitmq", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, len(ToolSpecs()))
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Len(t, meta.Triggers, 1)
	for _, s := range meta.AssetSchemas {
		assert.NotEmpty(t, s.Fields, s.DisplayName)
	}

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"url": f.srv.URL})
	assert.Error(t, err, "credentials are required")

	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 12)
	assert.Len(t, result.Lineage, 19)

	config := toolConfig(f, false)
	read, err := bin.ExecuteTool(ctx, config, request(toolQueueStatus, map[string]any{"vhost": "/", "queue": "orders.created"}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(read.Output, &out))
	assert.EqualValues(t, 3, out["messages_ready"])

	req := request(toolBindQueue, map[string]any{"vhost": "/", "exchange": "orders", "queue": "orders.created", "routing_key": "order.created"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolUnbindQueue, done.Undo.Tool)
	assert.Equal(t, 1, f.calls("POST /api/bindings/%2F/e/orders/q/orders.created"))
}

// TestLiveBroker runs the compiled plugin's read tool and a bind and unbind round trip against a real broker when RABBITMQ_TEST_URL points at one, such as the end-to-end fixture in test/e2e/plugins/rabbitmq, with RABBITMQ_TEST_USER and RABBITMQ_TEST_PASSWORD. It expects the fixture's orders exchange and orders.created queue in the default virtual host.
func TestLiveBroker(t *testing.T) {
	url := os.Getenv("RABBITMQ_TEST_URL")
	if url == "" {
		t.Skip("RABBITMQ_TEST_URL is not set")
	}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()
	config := pluginsdk.RawConfig{
		"url": url, "username": os.Getenv("RABBITMQ_TEST_USER"), "password": os.Getenv("RABBITMQ_TEST_PASSWORD"),
		"tools": map[string]any{"queues": []any{map[string]any{"vhost": "/", "queue": "orders.created"}}},
	}

	read, err := bin.ExecuteTool(ctx, config, request(toolQueueStatus, map[string]any{"vhost": "/", "queue": "orders.created"}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(read.Output, &out))
	assert.Equal(t, "quorum", out["type"])
	assert.Equal(t, "running", out["state"])

	params := map[string]any{"vhost": "/", "exchange": "orders", "queue": "orders.created", "routing_key": "marmot.live.test"}
	req := request(toolBindQueue, params)
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)

	// A second bind of the same key is refused: the binding now exists.
	_, err = bin.PlanTool(ctx, config, request(toolBindQueue, params))
	assert.Error(t, err)

	undo := request(done.Undo.Tool, done.Undo.Params)
	plan, err = bin.PlanTool(ctx, config, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, config, undo)
	require.NoError(t, err)

	_, err = bin.PlanTool(ctx, config, request(toolUnbindQueue, params))
	assert.Error(t, err, "the binding is gone after the undo")
}
