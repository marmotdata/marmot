package wikijs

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

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:e2e@example.com", Origin: "task_run:t1"}
}

func codeOf(err error) codes.Code { return status.Code(err) }

// run plans a write and executes it with the plan's precondition.
func run(t *testing.T, s *Source, cfg pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	return plan, res
}

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestReadAndSearch(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	ctx := context.Background()

	res, err := s.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadPage, map[string]any{"locale": "en", "path": "engineering/runbooks"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "# Runbooks\n\nSee [deploy](/en/engineering/runbooks/deploy).", out["content"])
	assert.Equal(t, false, out["truncated"])

	for _, refused := range []map[string]any{
		{"locale": "en", "path": "home"},          // outside tools.paths
		{"locale": "en", "path": "drafts/salary"}, // allowed path, but unpublished
	} {
		_, err := s.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadPage, refused))
		assert.Equal(t, codes.PermissionDenied, codeOf(err), "%v: %v", refused, err)
	}
	_, err = s.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadPage, map[string]any{"locale": "en", "path": "engineering/nope"}))
	assert.Equal(t, codes.NotFound, codeOf(err))

	res, err = s.ExecuteTool(ctx, f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "run"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Contains(t, string(res.Output), `"path":"engineering/runbooks"`)
	assert.NotContains(t, string(res.Output), `"home"`)
}

func TestUpdateAndUndo(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	ctx := context.Background()
	cfg := f.toolConfig()
	req := toolReq(toolUpdatePage, map[string]any{"locale": "en", "path": "engineering/runbooks", "content": "# Runbooks\n\nMoved.", "title": "Runbooks (moved)"})

	plan, err := s.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.Contains(t, plan.Diff, "+ Moved.")
	assert.Empty(t, f.updates, "planning changes nothing")

	// Someone edits the page after the plan: the write is refused as stale.
	f.mu.Lock()
	f.touch(f.pages[2])
	f.mu.Unlock()
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, cfg, req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.updates)

	_, res := run(t, s, cfg, req)
	require.Len(t, f.updates, 1)
	sent := f.updates[0]
	assert.Equal(t, "Runbooks (moved)", sent["title"])
	assert.Equal(t, "All runbooks", sent["description"], "an unchanged description is sent back")
	assert.Equal(t, ".x{color:red}", sent["scriptCss"], "the page's styles are sent back unchanged")
	assert.Equal(t, []any{"ops", "runbook"}, sent["tags"])
	assert.Nil(t, sent["publishStartDate"])
	assert.Equal(t, "# Runbooks\n\nMoved.", f.pages[2].Content)

	require.NotNil(t, res.Undo)
	assert.Equal(t, toolUpdatePage, res.Undo.Tool)
	run(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, "# Runbooks\n\nSee [deploy](/en/engineering/runbooks/deploy).", f.pages[2].Content)
	assert.Equal(t, "Runbooks", f.pages[2].Title)

	// Writes are limited to tools.write_paths, even where reads are allowed.
	_, err = s.PlanTool(ctx, cfg, toolReq(toolUpdatePage, map[string]any{"locale": "en", "path": "drafts/salary", "content": "x"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestCreateAndDeleteThroughUndo(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	ctx := context.Background()
	cfg := f.toolConfig()

	_, err := s.PlanTool(ctx, cfg, toolReq(toolCreatePage, map[string]any{"locale": "en", "path": "engineering/runbooks/deploy", "title": "Deploy", "content": "x"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "a taken path is refused at plan")

	_, res := run(t, s, cfg, toolReq(toolCreatePage, map[string]any{"locale": "en", "path": "engineering/runbooks/rollback", "title": "Rollback", "content": "Roll back with make rollback.", "tags": "Runbook,ops"}))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteCreatedPage, res.Undo.Tool)
	id := res.Undo.Params["page_id"].(int64)
	assert.Equal(t, []string{"runbook", "ops"}, f.pages[id].Tags)

	// A receipt for another page, or a made-up one, is refused.
	_, err = s.PlanTool(ctx, cfg, toolReq(toolDeleteCreatedPage, map[string]any{"page_id": int64(3), "receipt": res.Undo.Params["receipt"]}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	// Once someone edits the created page, the receipt no longer matches and the page stays.
	f.mu.Lock()
	saved := f.pages[id].Content
	f.pages[id].Content = "Someone else's edit."
	f.mu.Unlock()
	_, err = s.PlanTool(ctx, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	f.mu.Lock()
	f.pages[id].Content = saved
	f.mu.Unlock()

	run(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []int64{id}, f.deleted)
	assert.NotContains(t, f.pages, id)
}

func TestToolsNeedAnAllowList(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolReadPage, map[string]any{"locale": "en", "path": "home"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}
