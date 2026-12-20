package figma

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

const origin = "task_run:run-7"

func toolConfig(files ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "teams": []any{"1001"}, "tools": map[string]any{"files": files}}
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestGetComponent(t *testing.T) {
	f := newFake(t)
	result, err := f.source().ExecuteTool(context.Background(), toolConfig("LIB1"), toolReq(toolGetComponent, map[string]any{"file_key": "LIB1", "component_key": "setbutton"}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	assert.Equal(t, kindComponent, result.TargetKind)
	var out componentOut
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Equal(t, "Component Set", out.Kind)
	assert.Equal(t, "Button", out.Name)
	assert.Equal(t, "Buttons trigger actions.\nUse primary once per screen.", out.Description)
	assert.Equal(t, []linkSummary{
		{ID: "dr-1", Name: "Button.tsx", URL: "https://github.com/acme/web-ui/blob/main/src/Button.tsx"},
		{ID: "dr-2", Name: "Storybook", URL: "https://storybook.acme.example/?path=/button"},
	}, out.DevResources)
	assert.NotContains(t, string(result.Output), trapHandle)
	assert.Zero(t, f.writes())
}

func TestToolsRefuseFilesOutsideTheAllowList(t *testing.T) {
	f := newFake(t)
	for _, config := range []pluginsdk.RawConfig{toolConfig(), toolConfig("OTHER")} {
		_, err := f.source().ExecuteTool(context.Background(), config, toolReq(toolGetComponent, map[string]any{"file_key": "LIB1", "component_key": "setbutton"}))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
		_, err = f.source().PlanTool(context.Background(), config, toolReq(toolAddDevResource, map[string]any{"file_key": "LIB1", "component_key": "cmpavatar", "name": "x", "url": "https://github.com/acme/x"}))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
		_, err = f.source().PlanTool(context.Background(), config, toolReq(toolDeleteDevResource, map[string]any{"file_key": "LIB1", "dev_resource_id": "dr-1"}))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	}
	assert.Empty(t, f.paths(), "a file outside the allow-list is refused before Figma is called")
}

func TestAddAndDeleteDevResource(t *testing.T) {
	f := newFake(t)
	s, config := f.source(), toolConfig("LIB1")
	req := toolReq(toolAddDevResource, map[string]any{"file_key": "LIB1", "component_key": "cmpavatar", "name": "Avatar.tsx", "url": "https://github.com/acme/web-ui/blob/main/src/Avatar.tsx"})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	assert.Zero(t, f.writes(), "only Execute writes")
	assert.Contains(t, plan.Precondition, "node:1:20/links:")

	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteDevResource, result.Undo.Tool)
	id := result.Undo.Params["dev_resource_id"].(string)
	last := f.requests[len(f.requests)-1]
	assert.Equal(t, "/v1/dev_resources", last.Path)
	assert.Equal(t, map[string]any{"dev_resources": []any{map[string]any{"name": "Avatar.tsx", "url": "https://github.com/acme/web-ui/blob/main/src/Avatar.tsx", "file_key": "LIB1", "node_id": "1:20"}}}, last.Body)

	// The same link again is refused.
	_, err = s.PlanTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	// Undo: delete the link, whose own undo adds it back.
	del := toolReq(toolDeleteDevResource, result.Undo.Params)
	plan, err = s.PlanTool(context.Background(), config, del)
	require.NoError(t, err)
	del.Precondition = plan.Precondition
	result, err = s.ExecuteTool(context.Background(), config, del)
	require.NoError(t, err)
	assert.Equal(t, "DELETE /v1/files/LIB1/dev_resources/"+id, f.paths()[len(f.paths())-1])
	require.NotNil(t, result.Undo)
	assert.Equal(t, map[string]any{"file_key": "LIB1", "component_key": "cmpavatar", "name": "Avatar.tsx", "url": "https://github.com/acme/web-ui/blob/main/src/Avatar.tsx"}, result.Undo.Params)
}

func TestWriteRefusesStalePlan(t *testing.T) {
	f := newFake(t)
	s, config := f.source(), toolConfig("LIB1")
	req := toolReq(toolAddDevResource, map[string]any{"file_key": "LIB1", "component_key": "setbutton", "name": "Docs", "url": "https://docs.acme.example/button"})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	// Someone links the component in between.
	f.devRes["LIB1"] = append(f.devRes["LIB1"], map[string]any{"id": "dr-9", "name": "Other", "url": "https://x.example", "file_key": "LIB1", "node_id": "1:10"})
	req.Precondition = plan.Precondition
	before := f.writes()
	_, err = s.ExecuteTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Equal(t, before, f.writes())
}

func TestDeleteRefusesLinksOffComponents(t *testing.T) {
	f := newFake(t)
	_, err := f.source().PlanTool(context.Background(), toolConfig("LIB1"), toolReq(toolDeleteDevResource, map[string]any{"file_key": "LIB1", "dev_resource_id": "dr-4"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = f.source().PlanTool(context.Background(), toolConfig("LIB1"), toolReq(toolDeleteDevResource, map[string]any{"file_key": "LIB1", "dev_resource_id": "dr-404"}))
	assert.Equal(t, codes.NotFound, codeOf(err))
}

func TestAddRefusesBadURLs(t *testing.T) {
	f := newFake(t)
	for _, u := range []string{"javascript:alert(1)", "https://user:pw@github.com/x/y", "github.com/acme/x", "https://a.example/\nb"} {
		_, err := f.source().PlanTool(context.Background(), toolConfig("LIB1"), toolReq(toolAddDevResource, map[string]any{"file_key": "LIB1", "component_key": "cmpavatar", "name": "x", "url": u}))
		assert.Error(t, err, u)
	}
	assert.Zero(t, f.writes())
}
