package trello

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toolsConfig(f *fake) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"boards": []any{bInc}}})
}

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

func TestCreateCardArchiveAndRestore(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := toolsConfig(f)
	plan, res := planAndRun(t, s, cfg, req(toolCreateCard, map[string]any{"board_id": bInc, "list_id": lTriage, "name": "  Backfill   orders "}, ""))
	assert.Equal(t, "board/"+bInc, plan.Target)
	assert.Equal(t, `Create card "Backfill orders" in list "Triage" of board "Pipeline incidents"`, plan.Summary)
	post := f.last("POST", "/cards")
	require.NotNil(t, post)
	assert.Equal(t, lTriage, post.Query.Get("idList"))
	assert.Equal(t, "Backfill orders", post.Query.Get("name"))
	assert.Contains(t, post.Agent, "origin task_run:run-1")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolArchiveCard, res.Undo.Tool)
	newID := res.Undo.Params["card_id"].(string)
	assert.Equal(t, receipt(testToken, newID), res.Undo.Params["receipt"])

	// The undo archives the card the tool made.
	_, res = planAndRun(t, s, cfg, req(res.Undo.Tool, res.Undo.Params, ""))
	assert.Equal(t, true, f.cards[newID]["closed"])
	assert.Equal(t, "true", f.last("PUT", "/cards/"+newID).Query.Get("closed"))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolUnarchiveCard, res.Undo.Tool)

	// And restoring it undoes the archive.
	_, res = planAndRun(t, s, cfg, req(res.Undo.Tool, res.Undo.Params, ""))
	assert.Equal(t, false, f.cards[newID]["closed"])
	assert.Equal(t, toolArchiveCard, res.Undo.Tool)
}

func TestArchiveNeedsTheReceipt(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	_, err := s.PlanTool(ctx, toolsConfig(f), req(toolArchiveCard, map[string]any{"card_id": cardOne, "receipt": "00000000000000000000000000000000"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "a card create_card did not make is never archived")
	_, err = s.PlanTool(ctx, toolsConfig(f), req(toolArchiveCard, map[string]any{"card_id": cardOne, "receipt": receipt("another-token", cardOne)}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	assert.Nil(t, f.last("GET", "/cards/"+cardOne), "the card is not even read")
	assert.Nil(t, f.last("PUT", "/cards/"+cardOne))

	// A valid receipt still needs the card's board in scope.
	_, err = s.PlanTool(ctx, toolsConfig(f), req(toolArchiveCard, map[string]any{"card_id": cardCal, "receipt": receipt(testToken, cardCal)}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))
}

func TestToolScope(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	_, err := s.PlanTool(ctx, toolsConfig(f), req(toolCreateCard, map[string]any{"board_id": bCal, "list_id": lCal, "name": "x"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err))
	_, err = s.PlanTool(ctx, f.config(nil), req(toolAddComment, map[string]any{"card_id": cardOne, "text": "x"}, ""))
	assert.Equal(t, "PermissionDenied", codeOf(err), "an empty tools.boards allows no changes")
	_, err = s.PlanTool(ctx, toolsConfig(f), req(toolCreateCard, map[string]any{"board_id": bInc, "list_id": lCal, "name": "x"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a list of another board is refused")
	_, err = s.PlanTool(ctx, toolsConfig(f), req(toolCreateCard, map[string]any{"board_id": bInc, "list_id": lGone, "name": "x"}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "an archived list is refused")
	_, err = s.PlanTool(ctx, toolsConfig(f), req(toolMoveCard, map[string]any{"card_id": "ab00000000000000000000ff", "list_id": lDone}, ""))
	assert.Equal(t, "NotFound", codeOf(err))
	assert.Nil(t, f.last("POST", "/cards"))
}

func TestMoveCardAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := toolsConfig(f)
	plan, res := planAndRun(t, s, cfg, req(toolMoveCard, map[string]any{"card_id": cardOne, "list_id": lDone}, ""))
	assert.Equal(t, `{"list_id":"`+lOpen+`"}`, string(plan.Before))
	assert.Equal(t, `{"list_id":"`+lDone+`"}`, string(plan.After))
	assert.Equal(t, lDone, f.cards[cardOne]["idList"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, pluginsdk.ToolRequest{Tool: toolMoveCard, Params: map[string]any{"card_id": cardOne, "list_id": lOpen}}, *res.Undo)
	_, _ = planAndRun(t, s, cfg, req(res.Undo.Tool, res.Undo.Params, ""))
	assert.Equal(t, lOpen, f.cards[cardOne]["idList"])

	ctx := context.Background()
	_, err := s.PlanTool(ctx, cfg, req(toolMoveCard, map[string]any{"card_id": cardOne, "list_id": lOpen}, ""))
	assert.Equal(t, "FailedPrecondition", codeOf(err), "already in that list")
}

func TestStalePlanIsRefused(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	r := req(toolMoveCard, map[string]any{"card_id": cardOne, "list_id": lDone}, "")
	plan, err := s.PlanTool(ctx, toolsConfig(f), r)
	require.NoError(t, err)
	f.cards[cardOne]["dateLastActivity"] = "2026-12-20T12:00:00.000Z"
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, toolsConfig(f), r)
	assert.Equal(t, "FailedPrecondition", codeOf(err), "a card changed since the plan is stale")
	assert.Nil(t, f.last("PUT", "/cards/"+cardOne))
}

func TestAddComment(t *testing.T) {
	f := newFake(t)
	_, res := planAndRun(t, f.source(), toolsConfig(f), req(toolAddComment, map[string]any{"card_id": cardOne, "text": "Root cause: late file\nRerun done."}, ""))
	assert.Nil(t, res.Undo, "a comment cannot be taken back")
	assert.Equal(t, []string{"Root cause: late file\nRerun done.\n\n[Posted by Marmot, task_run:run-1]"}, f.comments)
}
