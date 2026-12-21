package bookstack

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

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:a@example.com", Origin: "task_run:run-1"}
}

func code(err error) codes.Code { return status.Code(err) }

// write plans a tool and executes it against the plan's precondition.
func write(t *testing.T, s *Source, config pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), config, req)
	require.NoError(t, err)
	return plan, res
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestSearchPages(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	res, err := s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "orders {created_by:me} [secret]"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Pages []pageHit `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	var ids []int64
	for _, h := range out.Pages {
		ids = append(ids, h.PageID)
		assert.Equal(t, "handbook", h.Book)
	}
	// Never the draft 13, or page 20 in a book tools.books leaves out.
	assert.ElementsMatch(t, []int64{10, 11, 12, 14}, ids)
	assert.Equal(t, "Deploying orders preview", out.Pages[0].Extract)
	assert.Equal(t, []string{"kind: runbook"}, out.Pages[0].Tags)
	assert.Equal(t, 1, f.callsTo("GET /api/search/book/1?count=10&query=orders+%7Btype%3Apage%7D"), "filters and tag terms are dropped")
	assert.Zero(t, f.callsTo("GET /api/search/book/3"))
	assert.NotContains(t, string(res.Output), trapEmail)

	_, err = s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "x", "book": "other"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "{type:book}"}))
	assert.Equal(t, codes.InvalidArgument, code(err))
	_, err = s.ExecuteTool(context.Background(), f.config(nil), toolReq(toolSearchPages, map[string]any{"query": "x"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "no tools.books allows nothing")
}

func TestReadPage(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	res, err := s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"page_id": 12}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "## Overview\n\nSome **bold** text.\n\n```sql\nselect 1;\n```", out["text"])
	assert.Equal(t, false, out["truncated"])
	assert.Equal(t, f.url()+"/books/handbook/page/wysiwyg-page", out["url"])
	assert.NotContains(t, string(res.Output), trapComment)

	f.page(12).html = "<p>" + strings.Repeat("x", maxReadText+10) + "</p>"
	res, err = s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"page_id": 12}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, true, out["truncated"])
	assert.Len(t, out["text"], maxReadText)

	for id, want := range map[int64]codes.Code{20: codes.PermissionDenied, 13: codes.PermissionDenied, 999: codes.NotFound} {
		_, err := s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"page_id": id}))
		assert.Equal(t, want, code(err), id)
	}
}

func TestUpdatePageAndUndo(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	config := f.toolConfig()
	plan, res := write(t, s, config, toolReq(toolUpdatePage, map[string]any{"page_id": 12, "content": "# New\n\nText.", "name": "Renamed"}))
	assert.Contains(t, plan.Diff, "- <h2>Overview</h2>")
	assert.Contains(t, plan.Diff, "+ # New")
	assert.Equal(t, []string{"the page is stored as html and will be stored as markdown"}, plan.Warnings)
	assert.Equal(t, map[string]any{"markdown": "# New\n\nText.", "name": "Renamed", "changelog": "Marmot task run run-1"}, f.updates[0])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolUpdatePage, res.Undo.Tool)
	assert.Equal(t, map[string]any{"page_id": int64(12), "content": `<h2>Overview</h2><p>Some <strong>bold</strong> text.</p><pre><code class="language-sql">select 1;</code></pre>`, "format": "html", "name": "WYSIWYG page"}, res.Undo.Params)

	// The undo puts the HTML and the name back.
	write(t, s, config, toolReq(res.Undo.Tool, res.Undo.Params))
	p := f.page(12)
	assert.Equal(t, "WYSIWYG page", p.name)
	assert.Equal(t, "", p.markdown)
	assert.Contains(t, p.html, "<h2>Overview</h2>")

	// A page changed after its plan is refused.
	req := toolReq(toolUpdatePage, map[string]any{"page_id": 10, "content": "x"})
	plan, err := s.PlanTool(context.Background(), config, req)
	require.NoError(t, err)
	f.page(10).updatedAt = "2026-03-03T00:00:00.000000Z"
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), config, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))

	// A page too large for the undo to carry back is refused.
	f.page(11).html = strings.Repeat("y", maxWriteText+1)
	_, err = s.PlanTool(context.Background(), config, toolReq(toolUpdatePage, map[string]any{"page_id": 11, "content": "x"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))

	for id, want := range map[int64]codes.Code{20: codes.PermissionDenied, 13: codes.PermissionDenied} {
		_, err := s.PlanTool(context.Background(), config, toolReq(toolUpdatePage, map[string]any{"page_id": id, "content": "x"}))
		assert.Equal(t, want, code(err), id)
	}
	assert.Len(t, f.updates, 2)
}

func TestCreatePageAndUndo(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	config := f.toolConfig()
	plan, res := write(t, s, config, toolReq(toolCreatePage, map[string]any{"book": "handbook", "chapter": "runbooks", "name": "New runbook", "content": "Steps.\n"}))
	assert.Equal(t, "handbook/runbooks", plan.Target)
	require.Len(t, f.created, 1)
	assert.Equal(t, map[string]any{"chapter_id": float64(2), "name": "New runbook", "markdown": "Steps.\n\n_Created by a Marmot task (run run-1)_", "changelog": "Marmot task run run-1"}, f.created[0])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteCreatedPage, res.Undo.Tool)

	// Another page's ID with this receipt is refused, and so is a made-up receipt.
	receipt := res.Undo.Params["receipt"].(string)
	_, err := s.PlanTool(context.Background(), config, toolReq(toolDeleteCreatedPage, map[string]any{"page_id": 10, "receipt": receipt}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.PlanTool(context.Background(), config, toolReq(toolDeleteCreatedPage, map[string]any{"page_id": res.Undo.Params["page_id"], "receipt": strings.Repeat("0", 32)}))
	assert.Equal(t, codes.PermissionDenied, code(err))

	write(t, s, config, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []int64{101}, f.deleted)

	_, err = s.PlanTool(context.Background(), config, toolReq(toolCreatePage, map[string]any{"book": "other", "name": "x", "content": "x"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = s.PlanTool(context.Background(), config, toolReq(toolCreatePage, map[string]any{"book": "handbook", "chapter": "nope", "name": "x", "content": "x"}))
	assert.Equal(t, codes.NotFound, code(err))
	_, err = s.ExecuteTool(context.Background(), config, toolReq(toolCreatePage, map[string]any{"book": "handbook", "name": "x", "content": "x"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a write without its plan's precondition is refused")
	assert.Len(t, f.created, 1)
}
