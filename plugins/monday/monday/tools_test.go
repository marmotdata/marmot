package monday

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var toolsConfig = pluginsdk.RawConfig{"token": testToken, "tools": map[string]any{"boards": []any{"2001"}}}

func req(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:run-1", Precondition: precondition}
}

func planAndRun(t *testing.T, s *Source, config pluginsdk.RawConfig, r pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	ctx := context.Background()
	plan, err := s.PlanTool(ctx, config, r)
	require.NoError(t, err)
	r.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, config, r)
	require.NoError(t, err)
	return plan, res
}

func TestManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestCreateItemAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	plan, res := planAndRun(t, s, toolsConfig, req(toolCreateItem, map[string]any{"board_id": "2001", "group_id": "resolved", "name": "Backfill orders"}, ""))
	assert.Equal(t, "board/2001", plan.Target)
	assert.Equal(t, `Create item "Backfill orders" in group "Resolved" of board "Pipeline incidents"`, plan.Summary)
	m := f.last("MarmotCreateItem")
	assert.Equal(t, map[string]any{"board": "2001", "group": "resolved", "name": "Backfill orders"}, m.Vars)
	assert.Contains(t, m.Agent, "origin task_run:run-1")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolArchiveItem, res.Undo.Tool)
	newID := res.Undo.Params["item_id"].(string)

	// The undo archives the item, which the token's own user created.
	_, res = planAndRun(t, s, toolsConfig, req(toolArchiveItem, res.Undo.Params, ""))
	assert.Equal(t, "archived", f.items[newID]["state"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolCreateItem, res.Undo.Tool)
	assert.Equal(t, map[string]any{"board_id": "2001", "group_id": "topics", "name": "Backfill orders"}, res.Undo.Params)
}

func TestToolScope(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	_, err := s.PlanTool(ctx, toolsConfig, req(toolCreateItem, map[string]any{"board_id": "2003", "name": "x"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	_, err = s.PlanTool(ctx, pluginsdk.RawConfig{"token": testToken}, req(toolAddUpdate, map[string]any{"item_id": "5001", "body": "x"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "an empty tools.boards allows no changes")
	_, err = s.PlanTool(ctx, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5003", "column_id": "status", "label": "Done"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	assert.Nil(t, f.last("MarmotToolStatus"), "nothing more is read about an item outside the scope")
	_, err = s.PlanTool(ctx, toolsConfig, req(toolCreateItem, map[string]any{"board_id": "2001", "group_id": "old", "name": "x"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "an archived group is refused")
	_, err = s.PlanTool(ctx, toolsConfig, req(toolArchiveItem, map[string]any{"item_id": "5001"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "an item someone else created is never archived")
	_, err = s.PlanTool(ctx, toolsConfig, req(toolArchiveItem, map[string]any{"item_id": "5999"}, ""))
	assert.Equal(t, "NotFound", codeOf(err))
	assert.Nil(t, f.last("MarmotArchiveItem"))
	assert.Nil(t, f.last("MarmotCreateItem"))
}

func TestChangeStatusAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	plan, res := planAndRun(t, s, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "status", "label": "Done"}, ""))
	assert.Equal(t, `{"label":"Working on it"}`, string(plan.Before))
	assert.Equal(t, `{"label":"Done"}`, string(plan.After))
	assert.Equal(t, map[string]any{"board": "2001", "item": "5001", "column": "status", "value": "Done"}, f.last("MarmotChangeStatus").Vars)
	assert.Equal(t, "Done", f.items["5001"]["status"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, pluginsdk.ToolRequest{Tool: toolChangeStatus, Params: map[string]any{"item_id": "5001", "column_id": "status", "label": "Working on it"}}, *res.Undo)

	_, _ = planAndRun(t, s, toolsConfig, req(res.Undo.Tool, res.Undo.Params, ""))
	assert.Equal(t, "Working on it", f.items["5001"]["status"])

	// Clearing a status sends null, and its undo sets the label back.
	_, res = planAndRun(t, s, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "status"}, ""))
	assert.Nil(t, f.last("MarmotChangeStatus").Vars["value"])
	assert.Equal(t, "Working on it", res.Undo.Params["label"])
}

func TestChangeStatusRefusals(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	_, err := s.PlanTool(ctx, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "status", "label": "Blocked"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "the tool never adds labels")
	_, err = s.PlanTool(ctx, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "status", "label": "Old"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a deactivated label is refused")
	_, err = s.PlanTool(ctx, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "person", "label": "Done"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "only status columns")
	_, err = s.PlanTool(ctx, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "status", "label": "Working on it"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "already set")

	plan, err := s.PlanTool(ctx, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "status", "label": "Done"}, ""))
	require.NoError(t, err)
	f.items["5001"]["status"] = "Stuck"
	_, err = s.ExecuteTool(ctx, toolsConfig, req(toolChangeStatus, map[string]any{"item_id": "5001", "column_id": "status", "label": "Done"}, plan.Precondition))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a status that moved since the plan is stale")
	assert.Nil(t, f.last("MarmotChangeStatus"))
}

func TestAddUpdate(t *testing.T) {
	f := newFake(t)
	s := f.source()
	_, res := planAndRun(t, s, toolsConfig, req(toolAddUpdate, map[string]any{"item_id": "5001", "body": "Root cause: <b>late</b> file\nRerun done."}, ""))
	assert.Nil(t, res.Undo, "an update cannot be taken back")
	assert.Equal(t, "Root cause: &lt;b&gt;late&lt;/b&gt; file<br>Rerun done.<br><br>[Posted by Marmot, task_run:run-1]", f.last("MarmotAddUpdate").Vars["body"])
}

// Without a group the item goes to the top one. Which that is is not among the parameters, so the state after the change says it.
func TestReviewCreateItemNamesTheGroupItGoesTo(t *testing.T) {
	f := newFake(t)
	s, ctx := f.source(), context.Background()
	r := req(toolCreateItem, map[string]any{"board_id": "2001", "name": "Backfill orders"}, "")
	first, err := s.PlanTool(ctx, toolsConfig, r)
	require.NoError(t, err)
	b := f.board("2001")
	b["groups"] = append([]any{map[string]any{"id": "triage", "title": "Triage", "position": "10", "archived": false, "deleted": false}}, b["groups"].([]any)...)
	second, err := s.PlanTool(ctx, toolsConfig, r)
	require.NoError(t, err)
	require.NotEqual(t, first.Precondition, second.Precondition, "the board has another top group")
	t.Logf("first: %s: after %s", first.Summary, first.After)
	t.Logf("second: %s: after %s", second.Summary, second.After)
	assert.NotEqual(t, string(first.After), string(second.After), "two groups, and the state after the change is the same")
}
