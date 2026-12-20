package qdrant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:6f1c"

func toolConfig(f *fakeQdrant) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{
		"collections": []any{"products_v1", "products_v2", "reviews"},
		"aliases":     []any{"products"},
	}})
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: testOrigin}
}

// planAndRun plans a write and executes it with the plan's precondition.
func planAndRun(t *testing.T, s *Source, config pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	return plan, result
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestCollectionInfo(t *testing.T) {
	f := newFake(t)
	f.collections["products_v1"]["optimizer_status"] = map[string]any{"error": "disk full"}
	result, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), request(toolCollectionInfo, map[string]any{"collection": "products_v1"}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Equal(t, "green", out["status"])
	assert.Equal(t, map[string]any{"ok": false, "error": "disk full"}, out["optimizer_status"])
	assert.Equal(t, float64(3), out["points_count"])
	assert.Equal(t, []any{"products"}, out["aliases"])
	assert.Equal(t, map[string]any{"data_type": "keyword", "points": float64(3)}, out["payload_schema"].(map[string]any)["category"])
}

func TestCountPoints(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	cases := []struct {
		name   string
		params map[string]any
		body   string
	}{
		{"all", map[string]any{"collection": "reviews"}, `{"exact": true}`},
		{"estimate", map[string]any{"collection": "reviews", "exact": false}, `{"exact": false}`},
		{"keyword", map[string]any{"collection": "reviews", "field": "lang", "value": "en"}, `{"exact": true, "filter": {"must": [{"key": "lang", "match": {"value": "en"}}]}}`},
		{"integer", map[string]any{"collection": "reviews", "field": "rating", "value": "5", "value_type": "integer"}, `{"exact": true, "filter": {"must": [{"key": "rating", "match": {"value": 5}}]}}`},
		{"bool", map[string]any{"collection": "reviews", "field": "verified", "value": "true", "value_type": "bool"}, `{"exact": true, "filter": {"must": [{"key": "verified", "match": {"value": true}}]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := s.ExecuteTool(context.Background(), f.config(nil), request(toolCountPoints, tc.params))
			require.NoError(t, err)
			assert.Contains(t, string(result.Output), `"count":2`)
			body, _ := json.Marshal(f.bodies["POST /collections/reviews/points/count"])
			assert.JSONEq(t, tc.body, string(body))
		})
	}
	for name, params := range map[string]map[string]any{
		"field without value": {"collection": "reviews", "field": "rating"},
		"value without field": {"collection": "reviews", "value": "5"},
		"not an integer":      {"collection": "reviews", "field": "rating", "value": "five", "value_type": "integer"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.ExecuteTool(context.Background(), f.config(nil), request(toolCountPoints, params))
			assert.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}
}

func TestSwitchAlias(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	config := toolConfig(f)
	f.collections["products_v2"]["points_count"] = 1

	plan, result := planAndRun(t, s, config, request(toolSwitchAlias, map[string]any{"alias": "products", "collection": "products_v2"}))
	assert.Equal(t, kindAlias, plan.TargetKind)
	assert.Equal(t, "alias/products", plan.Target)
	assert.JSONEq(t, `{"collection":"products_v1"}`, string(plan.Before))
	assert.JSONEq(t, `{"collection":"products_v2"}`, string(plan.After))
	assert.Contains(t, plan.Warnings[0], "fewer than")
	assert.Equal(t, "products_v2", f.aliases["products"])
	body, _ := json.Marshal(f.bodies["POST /collections/aliases"])
	assert.JSONEq(t, `{"actions": [{"delete_alias": {"alias_name": "products"}}, {"create_alias": {"alias_name": "products", "collection_name": "products_v2"}}]}`, string(body))
	require.NotNil(t, result.Undo)
	assert.Equal(t, pluginsdk.ToolRequest{Tool: toolSwitchAlias, Params: map[string]any{"alias": "products", "collection": "products_v1"}}, *result.Undo)

	// The undo plans and runs like any other request.
	planAndRun(t, s, config, request(result.Undo.Tool, result.Undo.Params))
	assert.Equal(t, "products_v1", f.aliases["products"])
}

func TestSwitchAliasRefusals(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(f *fakeQdrant)
		config func(f *fakeQdrant) pluginsdk.RawConfig
		params map[string]any
		code   codes.Code
	}{
		{"alias out of scope", nil, nil, map[string]any{"alias": "other", "collection": "products_v2"}, codes.PermissionDenied},
		{"target out of scope", nil, func(f *fakeQdrant) pluginsdk.RawConfig {
			return f.config(map[string]any{"tools": map[string]any{"collections": []any{"products_v1"}, "aliases": []any{"products"}}})
		}, map[string]any{"alias": "products", "collection": "products_v2"}, codes.PermissionDenied},
		{"current out of scope", nil, func(f *fakeQdrant) pluginsdk.RawConfig {
			return f.config(map[string]any{"tools": map[string]any{"collections": []any{"products_v2"}, "aliases": []any{"products"}}})
		}, map[string]any{"alias": "products", "collection": "products_v2"}, codes.PermissionDenied},
		{"no writes configured", nil, func(f *fakeQdrant) pluginsdk.RawConfig { return f.config(nil) }, map[string]any{"alias": "products", "collection": "products_v2"}, codes.PermissionDenied},
		{"missing alias", func(f *fakeQdrant) { delete(f.aliases, "products") }, nil, map[string]any{"alias": "products", "collection": "products_v2"}, codes.FailedPrecondition},
		{"already there", nil, nil, map[string]any{"alias": "products", "collection": "products_v1"}, codes.FailedPrecondition},
		{"different vectors", nil, nil, map[string]any{"alias": "products", "collection": "reviews"}, codes.FailedPrecondition},
		{"red target", func(f *fakeQdrant) { f.collections["products_v2"]["status"] = "red" }, nil, map[string]any{"alias": "products", "collection": "products_v2"}, codes.FailedPrecondition},
		{"missing target", func(f *fakeQdrant) { delete(f.collections, "products_v2") }, nil, map[string]any{"alias": "products", "collection": "products_v2"}, codes.NotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			if tc.setup != nil {
				tc.setup(f)
			}
			config := toolConfig(f)
			if tc.config != nil {
				config = tc.config(f)
			}
			_, err := (&Source{}).PlanTool(context.Background(), config, request(toolSwitchAlias, tc.params))
			assert.Equal(t, tc.code, status.Code(err), "%v", err)
			assert.Zero(t, f.served("POST /collections/aliases"))
		})
	}
}

func TestStalePlanIsRefused(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	config := toolConfig(f)
	req := request(toolSwitchAlias, map[string]any{"alias": "products", "collection": "products_v2"})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)

	// Someone changes products_v2's vectors after the plan.
	f.collections["products_v2"]["config"].(map[string]any)["params"].(map[string]any)["sparse_vectors"] = map[string]any{"keywords": map[string]any{}, "titles": map[string]any{}}
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	assert.Equal(t, "products_v1", f.aliases["products"])

	// A precondition from anywhere else is refused too.
	snap := request(toolCreateSnapshot, map[string]any{"collection": "reviews"})
	snap.Precondition = "v1:00"
	_, err = s.ExecuteTool(context.Background(), config, snap)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	assert.Zero(t, f.served("POST /collections/reviews/snapshots"))
}

func TestPayloadIndexRoundTrip(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	config := toolConfig(f)

	plan, result := planAndRun(t, s, config, request(toolCreatePayloadIndex, map[string]any{"collection": "reviews", "field": "lang", "field_type": "keyword"}))
	assert.Equal(t, "+ index lang: keyword\n", plan.Diff)
	body, _ := json.Marshal(f.bodies["PUT /collections/reviews/index"])
	assert.JSONEq(t, `{"field_name": "lang", "field_schema": "keyword"}`, string(body))
	assert.Equal(t, pluginsdk.ToolRequest{Tool: toolDeletePayloadIndex, Params: map[string]any{"collection": "reviews", "field": "lang"}}, *result.Undo)

	_, err := s.PlanTool(context.Background(), config, request(toolCreatePayloadIndex, map[string]any{"collection": "reviews", "field": "lang", "field_type": "text"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "an existing index is refused: %v", err)

	_, result = planAndRun(t, s, config, request(result.Undo.Tool, result.Undo.Params))
	assert.NotContains(t, f.collections["reviews"]["payload_schema"], "lang")
	assert.Equal(t, pluginsdk.ToolRequest{Tool: toolCreatePayloadIndex, Params: map[string]any{"collection": "reviews", "field": "lang", "field_type": "keyword"}}, *result.Undo)

	_, err = s.PlanTool(context.Background(), config, request(toolDeletePayloadIndex, map[string]any{"collection": "reviews", "field": "lang"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a missing index is refused: %v", err)
}

func TestDeleteIndexWithSettingsWarns(t *testing.T) {
	f := newFake(t)
	plan, err := (&Source{}).PlanTool(context.Background(), toolConfig(f), request(toolDeletePayloadIndex, map[string]any{"collection": "products_v1", "field": "tenant"}))
	require.NoError(t, err)
	assert.Len(t, plan.Warnings, 2)
	assert.Contains(t, plan.Warnings[1], `"is_tenant":true`)
}

func TestCreateSnapshot(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	config := toolConfig(f)
	_, result := planAndRun(t, s, config, request(toolCreateSnapshot, map[string]any{"collection": "reviews"}))
	assert.Nil(t, result.Undo)
	assert.Contains(t, result.Summary, "reviews-3.snapshot")
	assert.Equal(t, 1, f.served("POST /collections/reviews/snapshots"))

	for len(f.snapshots["reviews"]) < maxSnapshots {
		f.snapshots["reviews"] = append(f.snapshots["reviews"], "old.snapshot")
	}
	_, err := s.PlanTool(context.Background(), config, request(toolCreateSnapshot, map[string]any{"collection": "reviews"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)

	_, err = s.PlanTool(context.Background(), f.config(nil), request(toolCreateSnapshot, map[string]any{"collection": "reviews"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
}

func TestWireError(t *testing.T) {
	assert.Nil(t, wireError(nil))
	assert.Equal(t, codes.NotFound, status.Code(wireError(&apiError{Status: http.StatusNotFound})))
	assert.Equal(t, codes.PermissionDenied, status.Code(wireError(&apiError{Status: http.StatusForbidden})))
	assert.Equal(t, codes.FailedPrecondition, status.Code(wireError(&apiError{Status: http.StatusBadRequest})))
	assert.Equal(t, codes.Unknown, status.Code(wireError(errors.New("boom"))))
}
