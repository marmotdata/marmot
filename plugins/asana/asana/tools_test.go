package asana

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

const origin = "task_run:run-7"

func toolConfig(projects ...string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"projects": projects}}
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

// planAndRun plans a write and executes it against the precondition its plan returned.
func planAndRun(t *testing.T, s *Source, config pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	return plan, result
}

func writes(f *fake) int {
	n := 0
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			n++
		}
	}
	return n
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestCreateAndDeleteTask(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	req := toolReq(toolCreateTask, map[string]any{"project_id": "3001", "section_id": "4001", "name": "Backfill orders", "notes": "Gap on 12 Dec"})
	plan, err := s.PlanTool(context.Background(), toolConfig("3001"), req)
	require.NoError(t, err)
	assert.Equal(t, "project:2026-12-19T10:00:00.000Z/section:4001", plan.Precondition)
	assert.Zero(t, writes(f), "only Execute writes")

	_, result := planAndRun(t, s, toolConfig("3001"), req)
	posts := f.reqs(http.MethodPost, "/tasks")
	require.Len(t, posts, 1)
	data := posts[0].Body["data"].(map[string]any)
	assert.Equal(t, "Backfill orders", data["name"])
	assert.Equal(t, "Gap on 12 Dec\n\n[Created by Marmot, task_run:run-7]", data["notes"])
	assert.Equal(t, []any{map[string]any{"project": "3001", "section": "4001"}}, data["memberships"])
	assert.Contains(t, posts[0].Agent, origin, "the change is stamped with its task run")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteTask, result.Undo.Tool)
	created := result.Undo.Params["task_id"].(string)

	// The undo deletes the task and offers to create it again where it was.
	_, undone := planAndRun(t, s, toolConfig("3001"), toolReq(result.Undo.Tool, result.Undo.Params))
	assert.Len(t, f.reqs(http.MethodDelete, "/tasks/"+created), 1)
	require.NotNil(t, undone.Undo)
	assert.Equal(t, toolCreateTask, undone.Undo.Tool)
	assert.Equal(t, map[string]any{"project_id": "3001", "section_id": "4001", "name": "Backfill orders", "notes": "Gap on 12 Dec"}, undone.Undo.Params)
	require.NoError(t, pluginsdk.ValidateParams(ToolSpecs()[0], undone.Undo.Params))
}

func TestCreateTaskRefusals(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	_, err := s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolCreateTask, map[string]any{"project_id": "3002", "name": "x"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolCreateTask, map[string]any{"project_id": "3001", "section_id": "4003", "name": "x"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a section of another project")
	_, err = s.PlanTool(context.Background(), toolConfig("3003"), toolReq(toolCreateTask, map[string]any{"project_id": "3003", "name": "x"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "an archived project")
	// No projects configured: tools are read-only.
	_, err = s.PlanTool(context.Background(), pluginsdk.RawConfig{"token": testToken}, toolReq(toolCreateTask, map[string]any{"project_id": "3001", "name": "x"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Zero(t, writes(f))
}

func TestDeleteRefusesTasksItDidNotCreate(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	_, err := s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolDeleteTask, map[string]any{"task_id": "9001"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// A task an earlier run created without notes is still the plugin's own.
	f.tasks["9001"]["notes"] = "[Created by Marmot, task_run:run-1]"
	_, result := planAndRun(t, s, toolConfig("3001"), toolReq(toolDeleteTask, map[string]any{"task_id": "9001"}))
	assert.NotContains(t, result.Undo.Params, "notes")

	text, ours := ownNotes("Hi\n\n[Created by Marmot, task_run:a]\nmore")
	assert.False(t, ours, text)
}

func TestCompleteAndReopen(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	plan, result := planAndRun(t, s, toolConfig("3001"), toolReq(toolCompleteTask, map[string]any{"task_id": "9001"}))
	assert.Equal(t, "modified:2026-12-18T10:00:00.000Z", plan.Precondition)
	puts := f.reqs(http.MethodPut, "/tasks/9001")
	require.Len(t, puts, 1)
	assert.Equal(t, map[string]any{"data": map[string]any{"completed": true}}, puts[0].Body)
	assert.JSONEq(t, `{"completed":true}`, string(result.After))
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolUncompleteTask, result.Undo.Tool)

	// Complete now, so completing again is refused, and the undo reopens it.
	_, err := s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolCompleteTask, map[string]any{"task_id": "9001"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, undone := planAndRun(t, s, toolConfig("3001"), toolReq(result.Undo.Tool, result.Undo.Params))
	assert.Equal(t, false, f.tasks["9001"]["completed"])
	assert.Equal(t, toolCompleteTask, undone.Undo.Tool)
}

func TestWriteRefusedWhenTaskChangedSincePlan(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	req := toolReq(toolAddComment, map[string]any{"task_id": "9001", "text": "Blocked on access"})
	plan, err := s.PlanTool(context.Background(), toolConfig("3001"), req)
	require.NoError(t, err)
	assert.NotEmpty(t, plan.Warnings)

	f.mu.Lock()
	f.tasks["9001"]["modified_at"] = "2026-12-20T09:59:00.000Z"
	f.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig("3001"), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, "plan it again")
	assert.Zero(t, writes(f))
}

func TestAddComment(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	_, result := planAndRun(t, s, toolConfig("3001"), toolReq(toolAddComment, map[string]any{"task_id": "9001", "text": "Blocked on access"}))
	posts := f.reqs(http.MethodPost, "/tasks/9001/stories")
	require.Len(t, posts, 1)
	assert.Equal(t, map[string]any{"data": map[string]any{"text": "Blocked on access\n\n[Posted by Marmot, task_run:run-7]"}}, posts[0].Body)
	assert.Nil(t, result.Undo, "a comment is irreversible")

	_, err := s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolAddComment, map[string]any{"task_id": "9003", "text": "x"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "a task in a project tools may not change")
}

func TestMoveTaskAndBack(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	plan, result := planAndRun(t, s, toolConfig("3001"), toolReq(toolMoveTask, map[string]any{"task_id": "9001", "section_id": "4002"}))
	assert.Equal(t, "modified:2026-12-18T10:00:00.000Z/section:4001", plan.Precondition)
	moves := f.reqs(http.MethodPost, "/sections/4002/addTask")
	require.Len(t, moves, 1)
	assert.Equal(t, map[string]any{"data": map[string]any{"task": "9001"}}, moves[0].Body)
	assert.Equal(t, &pluginsdk.ToolRequest{Tool: toolMoveTask, Params: map[string]any{"task_id": "9001", "section_id": "4001"}}, result.Undo)

	_, err := s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolMoveTask, map[string]any{"task_id": "9001", "section_id": "4002"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "already there")
	_, err = s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolMoveTask, map[string]any{"task_id": "9003", "section_id": "4001"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a task outside the section's project")
	_, err = s.PlanTool(context.Background(), toolConfig("3001"), toolReq(toolMoveTask, map[string]any{"task_id": "9003", "section_id": "4003"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestReads(t *testing.T) {
	f := newFake(t)
	s := &Source{baseURL: f.srv.URL}
	// Reads need no allowed project.
	result, err := s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testToken}, toolReq(toolGetTask, map[string]any{"task_id": "9001"}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var got taskSummary
	require.NoError(t, json.Unmarshal(result.Output, &got))
	assert.Equal(t, "Move the orders table", got.Name)
	assert.Equal(t, "Ada Lovelace", got.Assignee)
	assert.Equal(t, "Copy orders, then switch readers.", got.Notes)
	assert.Equal(t, []map[string]string{{"project_id": "3001", "project": "Warehouse migration", "section_id": "4001", "section": "To do"}}, got.Placement)

	result, err = s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testToken}, toolReq(toolListSection, map[string]any{"section_id": "4001", "limit": 10}))
	require.NoError(t, err)
	var list struct {
		Tasks []taskSummary `json:"tasks"`
		More  bool          `json:"more"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &list))
	require.Len(t, list.Tasks, 1)
	assert.Empty(t, list.Tasks[0].Notes, "a list carries no notes")
	assert.False(t, list.More)
	reqs := f.reqs(http.MethodGet, "/sections/4001/tasks")
	assert.Contains(t, reqs[0].Query, "completed_since=now")
	assert.Contains(t, reqs[0].Query, "limit=10")

	f.pages = 1
	f.tasks["9004"] = map[string]any{"gid": "9004", "name": "Second", "completed": false, "memberships": []any{map[string]any{"project": ref("3001", "project", "W"), "section": ref("4001", "section", "To do")}}}
	result, err = s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testToken}, toolReq(toolListSection, map[string]any{"section_id": "4001"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(result.Output, &list))
	assert.True(t, list.More)
}
