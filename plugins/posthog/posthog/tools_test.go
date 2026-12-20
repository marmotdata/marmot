package posthog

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
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ops@kelp.example", Origin: "task_run:0b6f"}
}

func toolConfig(f *fake) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"event_projects": []any{"12345"}, "feature_flags": []any{"12345/new-checkout", "12345/pricing-test"}}})
}

func code(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	assert.Equal(t, pluginsdk.RiskRead, byName[toolInsightResult].Risk)
	for _, name := range []string{toolEventDescription, toolVerifyEvent, toolUnverifyEvent, toolEnableFlag, toolDisableFlag} {
		assert.Equal(t, pluginsdk.RiskBounded, byName[name].Risk, name)
		assert.Equal(t, pluginsdk.ReversibilityReversible, byName[name].Reversibility, name)
	}
	assert.Equal(t, toolUnverifyEvent, byName[toolVerifyEvent].Inverse)
	assert.Equal(t, toolDisableFlag, byName[toolEnableFlag].Inverse)
	assert.Equal(t, toolEventDescription, byName[toolEventDescription].Inverse)
}

func TestGetInsightResult(t *testing.T) {
	f := newFake(t)
	rows := []any{}
	for i := range 150 {
		rows = append(rows, map[string]any{"label": "row", "count": i})
	}
	f.routes["GET "+apiPath(webApp, "insights/AbC12xYz/")] = map[string]any{
		"id": 101, "short_id": "AbC12xYz", "name": "Weekly pageviews", "created_by": ada, "last_refresh": "2026-12-20T06:00:00Z",
		"query":  map[string]any{"kind": "InsightVizNode", "source": map[string]any{"kind": "TrendsQuery"}},
		"result": rows,
	}
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), request(toolInsightResult, map[string]any{"project_id": int64(webApp), "short_id": "AbC12xYz", "max_rows": int64(20)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Weekly pageviews", out["name"])
	assert.Equal(t, "TrendsQuery", out["query_kind"])
	assert.Len(t, out["result"], 20)
	assert.Equal(t, true, out["truncated"])
	assert.Equal(t, float64(150), out["total_rows"])
	assert.NotContains(t, string(res.Output), "ada@kelp.example")
	assert.Equal(t, 1, f.requested("GET "+apiPath(webApp, "insights/AbC12xYz/")))

	// No cached result: the tool says so rather than calculating one.
	f.routes["GET "+apiPath(webApp, "insights/SqL00001/")] = map[string]any{"id": 103, "short_id": "SqL00001", "name": "Revenue by plan", "result": nil}
	res, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), request(toolInsightResult, map[string]any{"project_id": int64(webApp), "short_id": "SqL00001"}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), "no cached result")

	// A pipeline limited to some projects reads only those.
	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(map[string]any{"projects": []any{"Sandbox"}}), request(toolInsightResult, map[string]any{"project_id": int64(webApp), "short_id": "AbC12xYz"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestCapResult(t *testing.T) {
	big := json.RawMessage(`[` + strings.Repeat(`"xxxxxxxxxx",`, 99) + `"x"]`)
	capped, total, truncated := capResult(big, 1000, 100)
	assert.True(t, truncated)
	assert.Equal(t, 100, total)
	assert.LessOrEqual(t, len(capped), 100)
	obj := json.RawMessage(`{"a":1}`)
	capped, total, truncated = capResult(obj, 10, 100)
	assert.Equal(t, obj, capped)
	assert.Equal(t, -1, total)
	assert.False(t, truncated)
	_, _, truncated = capResult(obj, 10, 3)
	assert.True(t, truncated)
}

func eventFake(t *testing.T) (*fake, map[string]any) {
	f := newFake(t)
	ev := map[string]any{"id": evSignedUp, "name": "Signed Up", "description": nil, "verified": false, "tags": []any{}}
	f.routes["GET "+apiPath(webApp, "event_definitions/"+evSignedUp+"/")] = ev
	f.patch = func(path string, body map[string]any) any {
		for k, v := range body {
			ev[k] = v
		}
		return ev
	}
	return f, ev
}

func TestSetEventDescriptionAndUndo(t *testing.T) {
	f, ev := eventFake(t)
	s := &Source{}
	ctx := context.Background()
	req := request(toolEventDescription, map[string]any{"project_id": int64(webApp), "definition_id": evSignedUp, "description": "Someone created an account"})
	plan, err := s.PlanTool(ctx, toolConfig(f), req)
	require.NoError(t, err)
	assert.Contains(t, plan.Diff, "+ description: Someone created an account")
	assert.Empty(t, f.bodies, "a plan changes nothing")

	// The precondition binds the write to what the plan saw.
	_, err = s.ExecuteTool(ctx, toolConfig(f), req)
	assert.Error(t, err, "no precondition, no write")
	req.Precondition = plan.Precondition
	ev["description"] = "Changed meanwhile"
	_, err = s.ExecuteTool(ctx, toolConfig(f), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	ev["description"] = nil

	res, err := s.ExecuteTool(ctx, toolConfig(f), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"description":"Someone created an account"}`, f.bodies["PATCH "+apiPath(webApp, "event_definitions/"+evSignedUp+"/")])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolEventDescription, res.Undo.Tool)
	assert.Equal(t, "", res.Undo.Params["description"])

	// Planning the same description again is refused.
	_, err = s.PlanTool(ctx, toolConfig(f), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestVerifyEventPair(t *testing.T) {
	f, _ := eventFake(t)
	s := &Source{}
	ctx := context.Background()
	params := map[string]any{"project_id": int64(webApp), "definition_id": evSignedUp}
	plan, err := s.PlanTool(ctx, toolConfig(f), request(toolVerifyEvent, params))
	require.NoError(t, err)
	req := request(toolVerifyEvent, params)
	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolConfig(f), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"verified":true}`, f.bodies["PATCH "+apiPath(webApp, "event_definitions/"+evSignedUp+"/")])
	assert.Equal(t, toolUnverifyEvent, res.Undo.Tool)

	_, err = s.PlanTool(ctx, toolConfig(f), request(toolVerifyEvent, params))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already verified")
	_, err = s.PlanTool(ctx, toolConfig(f), request(toolUnverifyEvent, params))
	assert.NoError(t, err)
}

func TestEventToolsNeedAnAllowedProject(t *testing.T) {
	f, _ := eventFake(t)
	params := map[string]any{"project_id": int64(webApp), "definition_id": evSignedUp}
	_, err := (&Source{}).PlanTool(context.Background(), f.config(nil), request(toolVerifyEvent, params))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Zero(t, f.requested("GET "+apiPath(webApp, "event_definitions/"+evSignedUp+"/")), "refused before reading")
}

func TestFeatureFlagPair(t *testing.T) {
	f := newFake(t)
	var patched map[string]any
	f.patch = func(path string, body map[string]any) any {
		patched = body
		return map[string]any{"id": 401, "key": "new-checkout", "active": body["active"]}
	}
	s := &Source{}
	ctx := context.Background()
	params := map[string]any{"project_id": int64(webApp), "flag_key": "new-checkout"}

	_, err := s.PlanTool(ctx, toolConfig(f), request(toolEnableFlag, params))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already on")

	plan, err := s.PlanTool(ctx, toolConfig(f), request(toolDisableFlag, params))
	require.NoError(t, err)
	assert.Equal(t, "feature_flag/12345/new-checkout", plan.Target)
	assert.NotContains(t, plan.Summary, "vip@customer.example")
	req := request(toolDisableFlag, params)
	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolConfig(f), req)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"active": false}, patched)
	assert.Equal(t, 1, f.requested("PATCH "+apiPath(webApp, "feature_flags/401/")))
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolEnableFlag, Params: map[string]any{"project_id": int64(webApp), "flag_key": "new-checkout"}}, res.Undo)

	// A flag not on the allow-list is refused, even one the key can change.
	_, err = s.PlanTool(ctx, f.config(map[string]any{"tools": map[string]any{"feature_flags": []any{"12345/pricing-test"}}}), request(toolDisableFlag, params))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.PlanTool(ctx, toolConfig(f), request(toolEnableFlag, map[string]any{"project_id": int64(webApp), "flag_key": "missing"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}
