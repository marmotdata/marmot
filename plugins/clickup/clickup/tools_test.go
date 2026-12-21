package clickup

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toolConfig(lists ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"lists": lists}}
}

func req(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "ada@example.com", Origin: "task_run:42", Precondition: precondition}
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestCreateAndDeleteTask(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"list_id": "4001", "name": "Investigate load", "status": "in progress"}

	_, err := s.PlanTool(ctx, toolConfig(), req(toolCreateTask, params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "no lists allowed means no writes")

	plan, err := s.PlanTool(ctx, toolConfig("4001"), req(toolCreateTask, params, ""))
	require.NoError(t, err)
	assert.Equal(t, "list/4001", plan.Target)
	for _, p := range f.paths() {
		assert.False(t, strings.HasPrefix(p, "POST"), "planning writes nothing")
	}

	res, err := s.ExecuteTool(ctx, toolConfig("4001"), req(toolCreateTask, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"name": "Investigate load", "status": "in progress"}, f.lastBody("POST", "/list/4001/task"))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteTask, res.Undo.Tool)
	taskID := res.Undo.Params["task_id"].(string)

	forged := map[string]any{"task_id": "abc123", "receipt": res.Undo.Params["receipt"]}
	_, err = s.PlanTool(ctx, toolConfig("4001"), req(toolDeleteTask, forged, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt for one task cannot delete another")

	_, err = s.PlanTool(ctx, pluginsdk.RawConfig{"token": "pk_other", "tools": map[string]any{"lists": []string{"4001"}}}, req(toolDeleteTask, res.Undo.Params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a receipt is bound to the token")

	dplan, err := s.PlanTool(ctx, toolConfig("4001"), req(toolDeleteTask, res.Undo.Params, ""))
	require.NoError(t, err)
	dres, err := s.ExecuteTool(ctx, toolConfig("4001"), req(toolDeleteTask, res.Undo.Params, dplan.Precondition))
	require.NoError(t, err)
	assert.NotContains(t, f.tasks, taskID)
	require.NotNil(t, dres.Undo)
	assert.Equal(t, map[string]any{"list_id": "4001", "name": "Investigate load", "status": "in progress"}, dres.Undo.Params)
}

func TestCreateTaskRefusesUnknownStatus(t *testing.T) {
	f := newFake(t)
	_, err := f.source().PlanTool(context.Background(), toolConfig("4001"), req(toolCreateTask, map[string]any{"list_id": "4001", "name": "x", "status": "shipped"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err))
}

func TestChangeTaskStatus(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"task_id": "abc123", "status": "In Progress"}

	_, err := s.PlanTool(ctx, toolConfig("4003"), req(toolChangeStatus, params, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))

	plan, err := s.PlanTool(ctx, toolConfig("4001"), req(toolChangeStatus, params, ""))
	require.NoError(t, err)
	assert.JSONEq(t, `{"status":"to do"}`, string(plan.Before))
	assert.JSONEq(t, `{"status":"in progress"}`, string(plan.After))

	_, err = s.ExecuteTool(ctx, toolConfig("4001"), req(toolChangeStatus, params, "status:00000000000000000000000000000000"))
	assert.Equal(t, "FailedPrecondition", codeOf(err))

	res, err := s.ExecuteTool(ctx, toolConfig("4001"), req(toolChangeStatus, params, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"status": "in progress"}, f.lastBody("PUT", "/task/abc123"))
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"task_id": "abc123", "status": "to do"}, res.Undo.Params)

	_, err = s.PlanTool(ctx, toolConfig("4001"), req(toolChangeStatus, map[string]any{"task_id": "abc123", "status": "shipped"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err))
	_, err = s.PlanTool(ctx, toolConfig("4001"), req(toolChangeStatus, map[string]any{"task_id": "zzz999", "status": "complete"}, ""))
	assert.Equal(t, "NotFound", codeOf(err))
}

func TestAddComment(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	params := map[string]any{"task_id": "abc123", "body": "Root cause found."}
	plan, err := s.PlanTool(ctx, toolConfig("4001"), req(toolAddComment, params, ""))
	require.NoError(t, err)
	res, err := s.ExecuteTool(ctx, toolConfig("4001"), req(toolAddComment, params, plan.Precondition))
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	require.Len(t, f.comments, 1)
	assert.Equal(t, "Root cause found.\n\n[Posted by Marmot, task_run:42]", f.comments[0]["comment_text"])
	assert.Equal(t, false, f.comments[0]["notify_all"])
}
