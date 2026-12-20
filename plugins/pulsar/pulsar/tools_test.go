package pulsar

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: "task_run:1"}
}

func toolEnv(t *testing.T, tools map[string]any) (*fakePulsar, *Source, pluginsdk.RawConfig) {
	t.Helper()
	f := newFake(t)
	f.seed()
	srv := f.serve()
	return f, f.source(), f.config(srv, map[string]any{"tools": tools})
}

func code(err error) codes.Code { return status.Code(err) }

// planAndRun plans a write and executes it with the plan's precondition.
func planAndRun(t *testing.T, s *Source, cfg pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	p, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	return p, res
}

func TestScope(t *testing.T) {
	_, s, cfg := toolEnv(t, nil)
	_, err := s.ExecuteTool(context.Background(), cfg, toolReq(toolTopicStats, map[string]any{"topic": "persistent://shop/orders/created"}))
	assert.Equal(t, codes.PermissionDenied, code(err))

	_, s, cfg = toolEnv(t, map[string]any{"scope": []any{"shop/orders/created"}})
	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolTopicStats, map[string]any{"topic": "shop/orders/created"}))
	assert.NoError(t, err)
	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolTopicStats, map[string]any{"topic": "shop/orders/events"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	// A topic entry does not open its namespace's policies.
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSetTTL, map[string]any{"namespace": "shop/orders", "ttl_seconds": 60}))
	assert.Equal(t, codes.PermissionDenied, code(err))

	scope := ToolsConfig{Scope: []string{"shop/*"}}
	assert.True(t, scope.allowsNamespace(namespaceName{"shop", "orders"}))
	assert.False(t, scope.allowsNamespace(namespaceName{"public", "default"}))
}

func TestReadTools(t *testing.T) {
	_, s, cfg := toolEnv(t, map[string]any{"scope": []any{"shop/orders"}})
	res, err := s.ExecuteTool(context.Background(), cfg, toolReq(toolTopicStats, map[string]any{"topic": "persistent://shop/orders/created"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, 12.5, out["msg_rate_in"])
	billing := out["subscriptions"].(map[string]any)["billing"].(map[string]any)
	assert.Equal(t, float64(25000), billing["msg_backlog"])
	assert.Equal(t, float64(1), billing["consumers"])
	// Consumer names and addresses never leave the plugin.
	assert.NotContains(t, string(res.Output), "192.0.2.1")

	res, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolSubscriptionStats, map[string]any{"topic": "shop/orders/created", "subscription": "audit"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, float64(3), out["msg_backlog"])

	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolSubscriptionStats, map[string]any{"topic": "shop/orders/created", "subscription": "nope"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestCursorTools(t *testing.T) {
	// Without the opt-in a cursor tool is refused even in scope.
	_, s, cfg := toolEnv(t, map[string]any{"scope": []any{"shop/orders"}})
	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolSkipMessages, map[string]any{"topic": "shop/orders/created", "subscription": "billing", "count": 10}))
	assert.Equal(t, codes.PermissionDenied, code(err))

	f, s, cfg := toolEnv(t, map[string]any{"scope": []any{"shop/orders"}, "allow_cursor_changes": true})
	p, res := planAndRun(t, s, cfg, toolReq(toolSkipMessages, map[string]any{"topic": "shop/orders/created", "subscription": "billing", "count": 100}))
	assert.JSONEq(t, `{"msg_backlog":25000}`, string(p.Before))
	assert.JSONEq(t, `{"msg_backlog":24900}`, string(p.After))
	assert.Nil(t, res.Undo)
	assert.Equal(t, int64(24900), f.stats["persistent://shop/orders/created"].Subscriptions["billing"].MsgBacklog)
	assert.Contains(t, f.calls, "POST /admin/v2/persistent/shop/orders/created/subscription/billing/skip/100")

	p, err = s.PlanTool(context.Background(), cfg, toolReq(toolSkipMessages, map[string]any{"topic": "shop/orders/created", "subscription": "audit", "count": 50}))
	require.NoError(t, err)
	assert.Contains(t, p.Warnings[0], "skips all of it")

	past := time.Now().Add(-time.Hour).UnixMilli()
	_, _ = planAndRun(t, s, cfg, toolReq(toolResetCursor, map[string]any{"topic": "shop/orders/created", "subscription": "billing", "timestamp_ms": past}))
	assert.Contains(t, f.calls, "POST /admin/v2/persistent/shop/orders/created/subscription/billing/resetcursor/"+itoa(past))

	future := time.Now().Add(time.Hour).UnixMilli()
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolResetCursor, map[string]any{"topic": "shop/orders/created", "subscription": "billing", "timestamp_ms": future}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSkipMessages, map[string]any{"topic": "shop/orders/created", "subscription": "nope", "count": 1}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSkipMessages, map[string]any{"topic": "non-persistent://shop/orders/clicks", "subscription": "x", "count": 1}))
	assert.Equal(t, codes.FailedPrecondition, code(err))

	// A stale precondition is refused.
	req := toolReq(toolSkipMessages, map[string]any{"topic": "shop/orders/created", "subscription": "billing", "count": 1})
	req.Precondition = "v1:00"
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestComponentTools(t *testing.T) {
	f, s, cfg := toolEnv(t, map[string]any{"scope": []any{"shop/orders"}})
	params := map[string]any{"kind": "function", "namespace": "shop/orders", "name": "enrich"}

	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolStartComponent, params))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already running")

	p, res := planAndRun(t, s, cfg, toolReq(toolStopComponent, params))
	assert.Equal(t, kindFunction, p.TargetKind)
	assert.Contains(t, f.calls, "POST /admin/v3/functions/shop/orders/enrich/stop")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolStartComponent, res.Undo.Tool)
	assert.Equal(t, params, res.Undo.Params)

	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolRestartComponent, params))
	assert.Equal(t, codes.FailedPrecondition, code(err), "restart of a stopped function")

	_, res = planAndRun(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, toolStopComponent, res.Undo.Tool)

	_, res = planAndRun(t, s, cfg, toolReq(toolRestartComponent, map[string]any{"kind": "sink", "namespace": "shop/orders", "name": "orders-to-pg"}))
	assert.Nil(t, res.Undo)
	assert.Contains(t, f.calls, "POST /admin/v3/sinks/shop/orders/orders-to-pg/restart")

	// A stopped source starts; a failing instance counts as not stopped, so it can be stopped.
	planAndRun(t, s, cfg, toolReq(toolStartComponent, map[string]any{"kind": "source", "namespace": "shop/orders", "name": "legacy"}))
	f.status["functions/shop/orders/enrich"].Instances[0].Status = instanceStatus{Error: "IncompatibleSchemaException"}
	f.status["functions/shop/orders/enrich"].NumRunning = 0
	planAndRun(t, s, cfg, toolReq(toolStopComponent, params))

	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolStopComponent, map[string]any{"kind": "function", "namespace": "shop/orders", "name": "missing"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestRetentionTool(t *testing.T) {
	f, s, cfg := toolEnv(t, map[string]any{"scope": []any{"shop/*", "public/default"}})

	p, res := planAndRun(t, s, cfg, toolReq(toolSetRetention, map[string]any{"namespace": "shop/orders", "retention_minutes": 60, "retention_size_mb": 100}))
	assert.Equal(t, "- retention: 1440 minutes and 512 MB\n+ retention: 60 minutes and 100 MB\n", p.Diff)
	assert.NotEmpty(t, p.Warnings)
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"namespace": "shop/orders", "retention_minutes": 1440, "retention_size_mb": int64(512)}, res.Undo.Params)
	assert.Equal(t, map[string]any{"retentionTimeInMinutes": float64(60), "retentionSizeInMB": float64(100)}, f.namespaces["shop/orders"]["retention_policies"])

	// Undo puts the previous value back.
	planAndRun(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, map[string]any{"retentionTimeInMinutes": float64(1440), "retentionSizeInMB": float64(512)}, f.namespaces["shop/orders"]["retention_policies"])

	// A namespace on the broker default gets an undo that returns it there.
	_, res = planAndRun(t, s, cfg, toolReq(toolSetRetention, map[string]any{"namespace": "public/default", "retention_minutes": -1, "retention_size_mb": -1}))
	assert.Equal(t, map[string]any{"namespace": "public/default", "use_broker_default": true}, res.Undo.Params)
	planAndRun(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.NotContains(t, f.namespaces["public/default"], "retention_policies")

	for name, params := range map[string]map[string]any{
		"one value":       {"namespace": "shop/orders", "retention_minutes": 60},
		"both kinds":      {"namespace": "shop/orders", "retention_minutes": 60, "retention_size_mb": 1, "use_broker_default": true},
		"zero and not":    {"namespace": "shop/orders", "retention_minutes": 0, "retention_size_mb": 10},
		"already that":    {"namespace": "shop/orders", "retention_minutes": 1440, "retention_size_mb": 512},
		"already default": {"namespace": "public/default", "use_broker_default": true},
	} {
		_, err := s.PlanTool(context.Background(), cfg, toolReq(toolSetRetention, params))
		assert.Equal(t, codes.FailedPrecondition, code(err), name)
	}
}

func TestTTLTool(t *testing.T) {
	f, s, cfg := toolEnv(t, map[string]any{"scope": []any{"shop/orders"}})
	p, res := planAndRun(t, s, cfg, toolReq(toolSetTTL, map[string]any{"namespace": "shop/orders", "ttl_seconds": 600}))
	assert.NotEmpty(t, p.Warnings)
	assert.Equal(t, map[string]any{"namespace": "shop/orders", "ttl_seconds": 3600}, res.Undo.Params)
	assert.Equal(t, float64(600), f.namespaces["shop/orders"]["message_ttl_in_seconds"])

	_, res = planAndRun(t, s, cfg, toolReq(toolSetTTL, map[string]any{"namespace": "shop/orders", "use_broker_default": true}))
	assert.NotContains(t, f.namespaces["shop/orders"], "message_ttl_in_seconds")
	assert.Equal(t, map[string]any{"namespace": "shop/orders", "ttl_seconds": 600}, res.Undo.Params)

	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolSetTTL, map[string]any{"namespace": "shop/orders"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }
