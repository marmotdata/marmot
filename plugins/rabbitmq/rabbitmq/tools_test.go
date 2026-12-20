package rabbitmq

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:6b0f7c1e-0000-4000-8000-000000000001"

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
}

func toolConfig(f *fake, allowPurge bool) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{
		"queues":      []any{map[string]any{"vhost": "/", "queue": "orders.created"}, map[string]any{"queue": "events"}},
		"allow_purge": allowPurge,
	}})
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Origin: testOrigin, Identity: "user:ada@example.com"}
}

func statusOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func withQueue(f *fake, name, queueType string, ready int) {
	f.set("GET /api/queues/%2F/"+name, http.StatusOK, map[string]any{
		"name": name, "vhost": "/", "type": queueType, "state": "running", "durable": true, "arguments": map[string]any{"x-queue-type": queueType},
		"messages": ready + 2, "messages_ready": ready, "messages_unacknowledged": 2, "consumers": 1, "consumer_capacity": 0.5, "memory": 1024,
		"leader": "rabbit@a", "members": []any{"rabbit@a"}, "policy": "orders-ttl", "effective_policy_definition": map[string]any{"message-ttl": 60000},
		"message_stats": map[string]any{"publish": 10, "publish_details": map[string]any{"rate": 1.5}, "ack_details": map[string]any{"rate": 1.0}},
	})
}

func TestQueueStatusRead(t *testing.T) {
	f := newFake(t)
	withQueue(f, "orders.created", "quorum", 7)
	result, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), request(toolQueueStatus, map[string]any{"vhost": "/", "queue": "orders.created"}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.EqualValues(t, 7, out["messages_ready"])
	assert.EqualValues(t, 1, out["consumers"])
	assert.Equal(t, "rabbit@a", out["leader"])
	assert.Equal(t, map[string]any{"publish": 1.5, "ack": 1.0}, out["rates_per_second"])
	assert.Empty(t, f.writes())
}

func TestBindAndUnbindAreInverse(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	src := &Source{}
	config := toolConfig(f, false)
	withQueue(f, "orders.created", "quorum", 0)
	f.set("GET /api/exchanges/%2F/orders", http.StatusOK, map[string]any{"name": "orders", "vhost": "/", "type": "topic"})
	bindings := "GET /api/bindings/%2F/e/orders/q/orders.created"
	f.set(bindings, http.StatusOK, []any{map[string]any{"source": "orders", "destination": "orders.created", "routing_key": "order.#", "arguments": map[string]any{}, "properties_key": "order.%23"}})

	unbind := request(toolUnbindQueue, map[string]any{"vhost": "/", "exchange": "orders", "queue": "orders.created", "routing_key": "order.#"})
	plan, err := src.PlanTool(ctx, config, unbind)
	require.NoError(t, err)
	assert.Equal(t, kindBinding, plan.TargetKind)
	assert.Empty(t, f.writes(), "planning changes nothing")

	unbind.Precondition = plan.Precondition
	done, err := src.ExecuteTool(ctx, config, unbind)
	require.NoError(t, err)
	assert.Equal(t, []string{"DELETE /api/bindings/%2F/e/orders/q/orders.created/order.%2523"}, f.writes(), "the properties key is escaped once more as a path segment")
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolBindQueue, done.Undo.Tool)
	assert.Equal(t, unbind.Params, done.Undo.Params)

	// Bind it back with the undo.
	f.set(bindings, http.StatusOK, []any{})
	bind := request(done.Undo.Tool, done.Undo.Params)
	plan, err = src.PlanTool(ctx, config, bind)
	require.NoError(t, err)
	bind.Precondition = plan.Precondition
	done, err = src.ExecuteTool(ctx, config, bind)
	require.NoError(t, err)
	assert.Equal(t, "POST /api/bindings/%2F/e/orders/q/orders.created", f.writes()[1])
	assert.Equal(t, toolUnbindQueue, done.Undo.Tool)
}

func TestBindingRefusals(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	src := &Source{}
	config := toolConfig(f, false)
	withQueue(f, "orders.created", "quorum", 0)
	f.set("GET /api/exchanges/%2F/orders", http.StatusOK, map[string]any{"name": "orders", "vhost": "/", "type": "headers"})
	bindings := "GET /api/bindings/%2F/e/orders/q/orders.created"
	params := map[string]any{"vhost": "/", "exchange": "orders", "queue": "orders.created", "routing_key": ""}

	// A binding with arguments cannot be recreated by the typed tools, so it is never removed.
	f.set(bindings, http.StatusOK, []any{map[string]any{"routing_key": "", "arguments": map[string]any{"x-match": "all"}, "properties_key": "~abc"}})
	_, err := src.PlanTool(ctx, config, request(toolUnbindQueue, params))
	assert.Equal(t, codes.FailedPrecondition, statusOf(err))
	assert.ErrorContains(t, err, "arguments")

	f.set(bindings, http.StatusOK, []any{})
	_, err = src.PlanTool(ctx, config, request(toolUnbindQueue, params))
	assert.Equal(t, codes.FailedPrecondition, statusOf(err))

	plan, err := src.PlanTool(ctx, config, request(toolBindQueue, params))
	require.NoError(t, err)
	assert.Contains(t, plan.Warnings[0], "headers exchange")

	f.set(bindings, http.StatusOK, []any{map[string]any{"routing_key": "", "arguments": map[string]any{}, "properties_key": "~"}})
	_, err = src.PlanTool(ctx, config, request(toolBindQueue, params))
	assert.Equal(t, codes.FailedPrecondition, statusOf(err), "already bound")

	// Out of scope: the queue is not listed.
	out := map[string]any{"vhost": "/", "exchange": "orders", "queue": "audit"}
	_, err = src.PlanTool(ctx, config, request(toolBindQueue, out))
	assert.Equal(t, codes.PermissionDenied, statusOf(err))
	_, err = src.PlanTool(ctx, f.config(nil), request(toolBindQueue, params))
	assert.Equal(t, codes.PermissionDenied, statusOf(err), "no tools config allows no writes")
	assert.Empty(t, f.writes())
}

func TestStaleBindingIsRefused(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	src := &Source{}
	config := toolConfig(f, false)
	withQueue(f, "orders.created", "quorum", 0)
	f.set("GET /api/exchanges/%2F/orders", http.StatusOK, map[string]any{"name": "orders", "vhost": "/", "type": "topic"})
	f.set("GET /api/bindings/%2F/e/orders/q/orders.created", http.StatusOK, []any{})
	req := request(toolBindQueue, map[string]any{"vhost": "/", "exchange": "orders", "queue": "orders.created", "routing_key": "a"})
	plan, err := src.PlanTool(ctx, config, req)
	require.NoError(t, err)

	// The exchange was declared again with another type since the plan.
	f.set("GET /api/exchanges/%2F/orders", http.StatusOK, map[string]any{"name": "orders", "vhost": "/", "type": "fanout"})
	req.Precondition = plan.Precondition
	_, err = src.ExecuteTool(ctx, config, req)
	assert.Equal(t, codes.FailedPrecondition, statusOf(err))
	assert.Empty(t, f.writes())
}

func TestPurge(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	src := &Source{}
	withQueue(f, "orders.created", "quorum", 42)
	withQueue(f, "events", "stream", 0)
	req := request(toolPurgeQueue, map[string]any{"vhost": "/", "queue": "orders.created"})

	_, err := src.PlanTool(ctx, toolConfig(f, false), req)
	assert.Equal(t, codes.PermissionDenied, statusOf(err), "purge needs allow_purge as well as the queue")

	config := toolConfig(f, true)
	plan, err := src.PlanTool(ctx, config, req)
	require.NoError(t, err)
	assert.Contains(t, plan.Warnings[0], "42 ready messages")

	// The depth moving does not make the plan stale: only the queue's identity is bound.
	withQueue(f, "orders.created", "quorum", 50)
	req.Precondition = plan.Precondition
	done, err := src.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	assert.Nil(t, done.Undo)
	assert.Equal(t, []string{"DELETE /api/queues/%2F/orders.created/contents"}, f.writes())

	_, err = src.PlanTool(ctx, config, request(toolPurgeQueue, map[string]any{"vhost": "/", "queue": "events"}))
	assert.Equal(t, codes.FailedPrecondition, statusOf(err), "a stream cannot be purged")

	_, err = pluginsdk.CheckToolRequest(ToolSpecs(), request(toolPurgeQueue, map[string]any{"vhost": "/", "queue": "orders.created", "extra": 1}), false)
	assert.Error(t, err, "the manifest takes no undeclared parameter")
}

func TestMissingQueueIsNotFound(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(f, true), request(toolPurgeQueue, map[string]any{"vhost": "/", "queue": "orders.created"}))
	assert.Equal(t, codes.NotFound, statusOf(err))
}
