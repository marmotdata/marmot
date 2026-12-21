package stripe

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ops@example.com", Origin: "task_run:1"}
}

func toolConfig(f *fakeStripe, tools map[string]any) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": tools})
}

func TestToolManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestSetProductActiveArchivesAndUndoes(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	ctx := context.Background()
	config := toolConfig(f, map[string]any{"products": []any{"prod_basic"}})

	req := request(toolSetProductActive, map[string]any{"product_id": "prod_basic", "active": false})
	plan, err := s.PlanTool(ctx, config, req)
	require.NoError(t, err)
	assert.Equal(t, "product/prod_basic", plan.Target)
	assert.JSONEq(t, `{"active":true}`, string(plan.Before))
	assert.JSONEq(t, `{"active":false}`, string(plan.After))
	assert.NotEmpty(t, plan.Warnings)
	assert.Zero(t, f.calls("POST"), "planning changes nothing")

	// A stale precondition is refused without a write.
	req.Precondition = "v1:stale"
	_, err = s.ExecuteTool(ctx, config, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Zero(t, f.calls("POST"))

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"active":false}`, string(res.After))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolSetProductActive, res.Undo.Tool)
	assert.Equal(t, map[string]any{"product_id": "prod_basic", "active": true}, res.Undo.Params)
	require.Len(t, f.forms, 1)
	assert.True(t, strings.HasPrefix(f.forms[0], "active=false|marmot-"), f.forms[0])

	// Running the same plan again is refused: the product moved on.
	_, err = s.ExecuteTool(ctx, config, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// The undo plans and runs as an ordinary request.
	undo := request(res.Undo.Tool, res.Undo.Params)
	p2, err := s.PlanTool(ctx, config, undo)
	require.NoError(t, err)
	undo.Precondition = p2.Precondition
	_, err = s.ExecuteTool(ctx, config, undo)
	require.NoError(t, err)
	assert.Equal(t, true, f.products["prod_basic"]["active"])
}

func TestSetProductActiveRefusals(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	ctx := context.Background()

	_, err := s.PlanTool(ctx, toolConfig(f, nil), request(toolSetProductActive, map[string]any{"product_id": "prod_basic", "active": false}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "an empty allow-list allows nothing")
	assert.Zero(t, f.calls("GET /v1/products/"))

	config := toolConfig(f, map[string]any{"products": []any{"prod_basic", "prod_gone"}})
	_, err = s.PlanTool(ctx, config, request(toolSetProductActive, map[string]any{"product_id": "prod_basic", "active": true}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "already active")

	_, err = s.PlanTool(ctx, config, request(toolSetProductActive, map[string]any{"product_id": "prod_gone", "active": false}))
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Zero(t, f.calls("POST"))
}

func TestBalanceSummary(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	ctx := context.Background()

	_, err := s.ExecuteTool(ctx, toolConfig(f, nil), request(toolBalanceSummary, nil))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Zero(t, f.calls("GET /v1/balance"))

	res, err := s.ExecuteTool(ctx, toolConfig(f, map[string]any{"read_balance": true}), request(toolBalanceSummary, nil))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, []any{map[string]any{"currency": "gbp", "amount": float64(1200)}, map[string]any{"currency": "usd", "amount": float64(5000)}}, out["available"])
	assert.Equal(t, []any{map[string]any{"currency": "gbp", "amount": float64(300)}}, out["pending"])
	assert.NotContains(t, string(res.Output), "source_types")
}
