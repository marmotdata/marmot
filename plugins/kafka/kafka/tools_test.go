package kafka

import (
	"context"
	"encoding/json"
	"testing"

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

func TestDefaultConfigAllowsNoWrites(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	s, cfg, ctx := &Source{}, f.config(nil), context.Background()

	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolSetRetention, map[string]any{"topic": "orders", "retention_ms": int64(1000)}),
		toolReq(toolAddPartitions, map[string]any{"topic": "orders", "partitions": int64(4)}),
		toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "orders", "to": "earliest"}),
	} {
		_, err := s.PlanTool(ctx, cfg, req)
		assert.Equal(t, codes.PermissionDenied, code(err), req.Tool)
	}
	// A listed group still needs allow_offset_resets.
	_, err := s.PlanTool(ctx, f.config(map[string]any{"tools": map[string]any{"consumer_groups": []any{"billing"}}}),
		toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "orders", "to": "earliest"}))
	assert.Equal(t, codes.PermissionDenied, code(err))

	// Reads need no entry.
	_, err = s.ExecuteTool(ctx, cfg, toolReq(toolTopicConfig, map[string]any{"topic": "orders"}))
	assert.NoError(t, err)
}

func TestToolsConfigValidation(t *testing.T) {
	_, err := loadConfig(pluginsdk.RawConfig{"bootstrap_servers": "b:9092", "tools": map[string]any{"topics": []any{"["}}})
	assert.Error(t, err)
	_, err = loadConfig(pluginsdk.RawConfig{"bootstrap_servers": "b:9092", "tools": map[string]any{"consumer_groups": []any{" "}}})
	assert.Error(t, err)
	c, err := loadConfig(pluginsdk.RawConfig{"bootstrap_servers": "b:9092"})
	require.NoError(t, err)
	assert.Equal(t, defaultMaxPartitions, c.Tools.MaxPartitions)
	assert.True(t, matches([]string{"orders.*"}, "orders.v1"))
	assert.False(t, matches([]string{"orders.*"}, "orders"))
}

func TestReadTopicConfig(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolTopicConfig, map[string]any{"topic": "orders"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Partitions int `json:"partitions"`
		Configs    []struct {
			Name   string `json:"name"`
			Value  string `json:"value"`
			Source string `json:"source"`
		} `json:"configs"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, 3, out.Partitions)
	found := false
	for _, c := range out.Configs {
		if c.Name == retentionKey {
			found = true
			assert.Equal(t, "86400000", c.Value)
			assert.Equal(t, "topic", c.Source)
		}
	}
	assert.True(t, found)

	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolTopicConfig, map[string]any{"topic": "missing"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestReadGroupLag(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	f.commit("billing", "customers", 0, 1)
	s, cfg := &Source{}, f.config(nil)
	res, err := s.ExecuteTool(context.Background(), cfg, toolReq(toolGroupLag, map[string]any{"group": "billing"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		State    string `json:"state"`
		Members  int    `json:"members"`
		TotalLag int64  `json:"total_lag"`
		Topics   []struct {
			Topic      string           `json:"topic"`
			Lag        int64            `json:"lag"`
			Partitions []map[string]any `json:"partitions"`
		} `json:"topics"`
		Truncated bool `json:"truncated"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Empty", out.State)
	assert.Equal(t, int64(33), out.TotalLag)
	require.Len(t, out.Topics, 2)
	assert.Equal(t, "customers", out.Topics[0].Topic)
	assert.Equal(t, int64(3), out.Topics[0].Lag)
	assert.Len(t, out.Topics[1].Partitions, 3)
	assert.False(t, out.Truncated)

	res, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolGroupLag, map[string]any{"group": "billing", "topic": "orders"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, int64(30), out.TotalLag)

	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolGroupLag, map[string]any{"group": "nobody"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestGroupLagLeavesOutMemberClientIDs(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	f.join("live", "orders")
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolGroupLag, map[string]any{"group": "live"}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, float64(1), out["members"])
	assert.NotContains(t, string(res.Output), "kgo")
	assert.NotContains(t, string(res.Output), "127.0.0.1")
}

func TestSetTopicRetentionAndUndo(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	s := &Source{}
	cfg := f.config(map[string]any{"tools": map[string]any{"topics": []any{"orders", "cust*"}}})

	// Shorter than the override: a warning, and undo sets the override back.
	plan, res := planAndRun(t, s, cfg, toolReq(toolSetRetention, map[string]any{"topic": "orders", "retention_ms": int64(3600000)}))
	assert.JSONEq(t, `{"retention_ms":"86400000"}`, string(plan.Before))
	assert.NotEmpty(t, plan.Warnings)
	v, src := f.retention("orders")
	assert.Equal(t, "3600000", v)
	assert.Equal(t, "topic", src)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolSetRetention, res.Undo.Tool)
	assert.Equal(t, int64(86400000), res.Undo.Params["retention_ms"])
	planAndRun(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	v, _ = f.retention("orders")
	assert.Equal(t, "86400000", v)

	// From the broker default: undo removes the override again.
	_, res = planAndRun(t, s, cfg, toolReq(toolSetRetention, map[string]any{"topic": "customers", "retention_ms": int64(-1)}))
	assert.Equal(t, true, res.Undo.Params["use_broker_default"])
	_, src = f.retention("customers")
	assert.Equal(t, "topic", src)
	planAndRun(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	_, src = f.retention("customers")
	assert.Equal(t, "default", src)

	// Nothing to change, both or neither value given, out of scope.
	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolSetRetention, map[string]any{"topic": "customers", "use_broker_default": true}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSetRetention, map[string]any{"topic": "orders", "retention_ms": int64(5), "use_broker_default": true}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSetRetention, map[string]any{"topic": "orders"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSetRetention, map[string]any{"topic": "payments", "retention_ms": int64(5)}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestStalePlanIsRefused(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	s := &Source{}
	cfg := f.config(map[string]any{"tools": map[string]any{"topics": []any{"orders"}}})
	req := toolReq(toolSetRetention, map[string]any{"topic": "orders", "retention_ms": int64(3600000)})
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	// Someone else changes the retention between plan and execute.
	planAndRun(t, s, cfg, toolReq(toolSetRetention, map[string]any{"topic": "orders", "retention_ms": int64(7200000)}))
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	v, _ := f.retention("orders")
	assert.Equal(t, "7200000", v)
}

func TestAddPartitions(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	s := &Source{}
	cfg := f.config(map[string]any{"tools": map[string]any{"topics": []any{"orders"}, "max_partitions": 6}})

	plan, res := planAndRun(t, s, cfg, toolReq(toolAddPartitions, map[string]any{"topic": "orders", "partitions": int64(5)}))
	assert.JSONEq(t, `{"partitions":3}`, string(plan.Before))
	assert.Len(t, plan.Warnings, 2)
	assert.Nil(t, res.Undo)
	assert.Equal(t, 5, f.partitions("orders"))

	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolAddPartitions, map[string]any{"topic": "orders", "partitions": int64(5)}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolAddPartitions, map[string]any{"topic": "orders", "partitions": int64(7)}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolAddPartitions, map[string]any{"topic": "customers", "partitions": int64(2)}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestResetConsumerGroupOffsets(t *testing.T) {
	f := newFakeCluster(t)
	f.seed()
	s := &Source{}
	cfg := f.config(map[string]any{"tools": map[string]any{"consumer_groups": []any{"bill*", "live"}, "allow_offset_resets": true}})

	plan, res := planAndRun(t, s, cfg, toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "orders", "to": "latest"}))
	assert.Contains(t, plan.Warnings, "the group skips 30 messages it has not read")
	assert.Nil(t, res.Undo)
	assert.Equal(t, map[int32]int64{0: 10, 1: 10, 2: 10}, f.committed("billing", "orders"))

	_, _ = planAndRun(t, s, cfg, toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "orders", "to": "earliest"}))
	assert.Equal(t, map[int32]int64{0: 0, 1: 0, 2: 0}, f.committed("billing", "orders"))

	// A time after every record moves to the end.
	nowMilli = func() int64 { return 9_000_000_000_000 }
	t.Cleanup(func() { nowMilli = defaultNow })
	_, _ = planAndRun(t, s, cfg, toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "orders", "to": "timestamp", "timestamp_ms": int64(8_000_000_000_000)}))
	assert.Equal(t, map[int32]int64{0: 10, 1: 10, 2: 10}, f.committed("billing", "orders"))

	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "orders", "to": "timestamp", "timestamp_ms": int64(9_500_000_000_000)}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a time in the future")
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "orders", "to": "timestamp"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "timestamp without timestamp_ms")
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolResetOffsets, map[string]any{"group": "billing", "topic": "nope", "to": "latest"}))
	assert.Equal(t, codes.NotFound, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolResetOffsets, map[string]any{"group": "billingx-missing", "topic": "orders", "to": "latest"}))
	assert.Equal(t, codes.NotFound, code(err))

	// An active group is refused.
	f.join("live", "orders")
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolResetOffsets, map[string]any{"group": "live", "topic": "orders", "to": "earliest"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Contains(t, err.Error(), "active")
}

var defaultNow = nowMilli

func TestSubjectCompatibility(t *testing.T) {
	reg, url := newFakeRegistry(t)
	s := &Source{}
	cfg := pluginsdk.RawConfig{
		"bootstrap_servers": "unused:9092",
		"schema_registry":   map[string]any{"enabled": true, "url": url},
		"tools":             map[string]any{"subjects": []any{"orders-*"}},
	}
	res, err := s.ExecuteTool(context.Background(), cfg, toolReq(toolSubjectCompat, map[string]any{"subject": "orders-value"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"subject":"orders-value","compatibility":"BACKWARD","source":"global","global_level":"BACKWARD","versions":2,"latest_version":2}`, string(res.Output))

	_, res = planAndRun(t, s, cfg, toolReq(toolSetSubjectCompat, map[string]any{"subject": "orders-value", "level": "FULL"}))
	l, ok := reg.level("orders-value")
	assert.True(t, ok)
	assert.Equal(t, "FULL", l)
	require.NotNil(t, res.Undo)
	assert.Equal(t, true, res.Undo.Params["use_global_default"])

	_, again := planAndRun(t, s, cfg, toolReq(toolSetSubjectCompat, map[string]any{"subject": "orders-value", "level": "NONE"}))
	assert.Equal(t, "FULL", again.Undo.Params["level"])
	assert.NotEmpty(t, again.Warnings)
	planAndRun(t, s, cfg, toolReq(again.Undo.Tool, again.Undo.Params))
	planAndRun(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	_, ok = reg.level("orders-value")
	assert.False(t, ok)

	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSetSubjectCompat, map[string]any{"subject": "orders-value", "use_global_default": true}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSetSubjectCompat, map[string]any{"subject": "orders-key", "level": "FULL"}))
	assert.Equal(t, codes.NotFound, code(err))
	_, err = s.PlanTool(context.Background(), cfg, toolReq(toolSetSubjectCompat, map[string]any{"subject": "payments-value", "level": "FULL"}))
	assert.Equal(t, codes.PermissionDenied, code(err))

	delete(cfg, "schema_registry")
	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolSubjectCompat, map[string]any{"subject": "orders-value"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}
