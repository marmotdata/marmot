package productboard

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toolConfig(products, components []string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"products": products, "components": components}}
}

func req(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "ada@example.com", Origin: "task_run:42", Precondition: precondition}
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestCreateAndDeleteFeature(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"parent_id": idFraud, "name": "Card testing alerts", "status": "planned"}

	_, err := s.PlanTool(ctx, toolConfig(nil, nil), req(toolCreateFeature, params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "an empty scope allows no writes")
	_, err = s.PlanTool(ctx, toolConfig(nil, []string{idFraud}), req(toolCreateFeature, map[string]any{"parent_id": idFraud, "name": "x", "status": "Shipped"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a status the workspace lacks is refused")
	_, err = s.PlanTool(ctx, toolConfig([]string{idPayments}, nil), req(toolCreateFeature, map[string]any{"parent_id": idOneClick, "name": "x"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "features are created under a product or component only")

	// A product in scope covers the components nested under it.
	cfg := toolConfig([]string{idPayments}, nil)
	plan, err := s.PlanTool(ctx, cfg, req(toolCreateFeature, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "component/"+idFraud, plan.Target)
	assert.JSONEq(t, `{"name":"Card testing alerts","status":"Planned"}`, string(plan.After))
	for _, p := range f.paths() {
		assert.False(t, strings.HasPrefix(p, "POST /entities ") || p == "POST /entities", "planning writes nothing")
	}

	_, err = s.ExecuteTool(ctx, cfg, req(toolCreateFeature, params, "parent:00000000000000000000000000000000"))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a stale plan is refused")

	res, err := s.ExecuteTool(ctx, cfg, req(toolCreateFeature, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"data": map[string]any{
		"type":          "feature",
		"fields":        map[string]any{"name": "Card testing alerts", "status": map[string]any{"name": "Planned"}},
		"relationships": []any{map[string]any{"type": "parent", "target": map[string]any{"id": idFraud}}},
	}}, f.lastBody("POST", "/entities"))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteFeature, res.Undo.Tool)
	created := res.Undo.Params["feature_id"].(string)

	forged := map[string]any{"feature_id": idVelocity, "receipt": res.Undo.Params["receipt"]}
	_, err = s.PlanTool(ctx, cfg, req(toolDeleteFeature, forged, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt for one feature cannot delete another")
	other := pluginsdk.RawConfig{"token": "other", "tools": map[string]any{"products": []string{idPayments}}}
	_, err = (&Source{baseURL: s.baseURL}).PlanTool(ctx, other, req(toolDeleteFeature, res.Undo.Params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt is bound to the token")
	_, err = s.PlanTool(ctx, toolConfig(nil, []string{idCheckout}), req(toolDeleteFeature, res.Undo.Params, ""))
	require.NoError(t, err, "Checkout holds Fraud rules, so it covers the feature")
	_, err = s.PlanTool(ctx, toolConfig(nil, []string{idQ1}), req(toolDeleteFeature, res.Undo.Params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))

	dplan, err := s.PlanTool(ctx, cfg, req(toolDeleteFeature, res.Undo.Params, ""))
	require.NoError(t, err)
	dres, err := s.ExecuteTool(ctx, cfg, req(toolDeleteFeature, res.Undo.Params, dplan.Precondition))
	require.NoError(t, err)
	assert.NotContains(t, f.entities, created)
	require.NotNil(t, dres.Undo)
	assert.Equal(t, toolCreateFeature, dres.Undo.Tool)
	assert.Equal(t, map[string]any{"parent_id": idFraud, "name": "Card testing alerts", "status": "Planned"}, dres.Undo.Params)
}

func TestUpdateFeatureStatus(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	cfg := toolConfig(nil, []string{idCheckout})
	params := map[string]any{"feature_id": idApplePay, "status": "in progress"}

	plan, err := s.PlanTool(ctx, cfg, req(toolUpdateStatus, params, ""))
	require.NoError(t, err)
	assert.JSONEq(t, `{"status":"New idea"}`, string(plan.Before))
	assert.JSONEq(t, `{"status":"In progress"}`, string(plan.After))
	statusQuery := ""
	for _, r := range f.requests {
		if r.Path == "/entities/fields/status/values" {
			statusQuery = r.Query.Get("assignedEntityType[]")
		}
	}
	assert.Equal(t, "subfeature", statusQuery, "a subfeature's statuses are its own type's")

	res, err := s.ExecuteTool(ctx, cfg, req(toolUpdateStatus, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"data": map[string]any{"fields": map[string]any{"status": map[string]any{"name": "In progress"}}}}, f.lastBody("PATCH", "/entities/"+idApplePay))
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"feature_id": idApplePay, "status": "New idea"}, res.Undo.Params)

	_, err = s.ExecuteTool(ctx, cfg, req(toolUpdateStatus, map[string]any{"feature_id": idApplePay, "status": "Done"}, plan.Precondition))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "the feature changed since the plan")
	_, err = s.PlanTool(ctx, cfg, req(toolUpdateStatus, params, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "already that status")
	_, err = s.PlanTool(ctx, cfg, req(toolUpdateStatus, map[string]any{"feature_id": idApplePay, "status": "Shipped"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "only statuses that exist")
	_, err = s.PlanTool(ctx, cfg, req(toolUpdateStatus, map[string]any{"feature_id": idRefunds, "status": "Planned"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "Refund API sits straight under the product, outside Checkout")
	_, err = s.PlanTool(ctx, toolConfig(nil, []string{idCheckout}), req(toolUpdateStatus, map[string]any{"feature_id": idOldWallet, "status": "Planned"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "archived features are left alone")
	_, err = s.PlanTool(ctx, cfg, req(toolUpdateStatus, map[string]any{"feature_id": "12345678-1234-4234-8234-123456789012", "status": "Planned"}, ""))
	assert.Equal(t, "NotFound", codeOf(err))
	_, err = s.PlanTool(ctx, toolConfig([]string{idPayments}, nil), req(toolUpdateStatus, map[string]any{"feature_id": idCheckout, "status": "Planned"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a component is not a feature")
}
