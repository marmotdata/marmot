package freshdesk

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func ticketBody(overrides map[string]any) map[string]any {
	t := map[string]any{
		"id": 4521, "subject": "Printer on fire", "status": 2, "priority": 3, "type": "Incident", "source": 1,
		"group_id": 41, "requester_id": 777, "responder_id": 902, "email_config_id": nil, "product_id": nil,
		"description": "<div>The fire is very colorful.</div>", "description_text": "The fire is very colorful.",
		"cc_emails": []string{"boss@customer.example"}, "to_emails": []string{"help@acme.example"},
		"created_at": "2026-12-20T09:12:00Z", "updated_at": "2026-12-20T09:40:00Z",
	}
	for k, v := range overrides {
		t[k] = v
	}
	return t
}

func (f *fakeFreshdesk) ticket(overrides map[string]any) {
	f.override(route{Method: http.MethodGet, Path: "/api/v2/tickets/4521", Body: ticketBody(overrides)})
}

func articleBody(overrides map[string]any) map[string]any {
	a := map[string]any{
		"id": 33, "type": 2, "category_id": 11, "folder_id": 22, "agent_id": 902, "title": "Reset your password",
		"description": "<p>Old steps</p>", "description_text": "Old steps", "status": 2, "tags": []string{"password"},
		"created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-03-01T12:00:00Z",
	}
	for k, v := range overrides {
		a[k] = v
	}
	return a
}

func (f *fakeFreshdesk) article(overrides map[string]any) {
	f.override(route{Method: http.MethodGet, Path: "/api/v2/solutions/articles/33", Body: articleBody(overrides)})
}

func toolConfig(f *fakeFreshdesk, extra map[string]any) pluginsdk.RawConfig {
	tools := map[string]any{"groups": []string{"41", "42"}, "folders": []string{"22"}}
	for k, v := range extra {
		tools[k] = v
	}
	return f.config(map[string]any{"tools": tools})
}

func request(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: testOrigin}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestAddTicketNote(t *testing.T) {
	f := newFake(t)
	f.ticket(nil)
	f.override(route{Method: http.MethodPost, Path: "/api/v2/tickets/4521/notes", Status: http.StatusCreated, Body: map[string]any{"id": 5, "private": true, "ticket_id": 4521}})
	s, ctx := f.source(), context.Background()
	req := request(toolAddNote, map[string]any{"ticket_id": "4521", "note": "Rolled back deploy <812>.\nSee the run."})

	plan, err := s.PlanTool(ctx, toolConfig(f, nil), req)
	require.NoError(t, err)
	assert.Equal(t, "updated:2026-12-20T09:40:00Z", plan.Precondition)
	assert.Empty(t, f.calls(http.MethodPost, "/api/v2/tickets/4521/notes"), "planning changes nothing")

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolConfig(f, nil), req)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	posts := f.calls(http.MethodPost, "/api/v2/tickets/4521/notes")
	require.Len(t, posts, 1)
	assert.Equal(t, map[string]any{
		"body":    "<div>Rolled back deploy &lt;812&gt;.<br>See the run.<br><br>[Posted by Marmot, task_run:0f4c1e1a-5d2b-4d8e-9a43-0c7f1d2b3a10]</div>",
		"private": true,
	}, posts[0].Body, "only a private note, with no one notified")
	assert.NotContains(t, string(res.After), "colorful", "the ticket's description is never read back")
}

func TestTicketToolsRefuse(t *testing.T) {
	ctx := context.Background()
	note := map[string]any{"ticket_id": "4521", "note": "x"}
	t.Run("stale plan", func(t *testing.T) {
		f := newFake(t)
		f.ticket(map[string]any{"updated_at": "2026-12-20T09:45:00Z"})
		req := request(toolAddNote, note)
		req.Precondition = "updated:2026-12-20T09:40:00Z"
		_, err := f.source().ExecuteTool(ctx, toolConfig(f, nil), req)
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
		assert.Empty(t, f.calls(http.MethodPost, "/api/v2/tickets/4521/notes"))
	})
	t.Run("group not allowed", func(t *testing.T) {
		f := newFake(t)
		f.ticket(map[string]any{"group_id": 99})
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAddNote, note))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	})
	t.Run("no group", func(t *testing.T) {
		f := newFake(t)
		f.ticket(map[string]any{"group_id": nil})
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAddNote, note))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	})
	t.Run("no tools config", func(t *testing.T) {
		f := newFake(t)
		f.ticket(nil)
		_, err := f.source().PlanTool(ctx, f.config(nil), request(toolAddNote, note))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	})
	t.Run("closed ticket", func(t *testing.T) {
		f := newFake(t)
		f.ticket(map[string]any{"status": 5})
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAddNote, note))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	})
	t.Run("missing ticket", func(t *testing.T) {
		f := newFake(t)
		f.override(route{Method: http.MethodGet, Path: "/api/v2/tickets/4521", Status: http.StatusNotFound})
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAddNote, note))
		assert.Equal(t, codes.NotFound, codeOf(err))
	})
	t.Run("move to a group not allowed", func(t *testing.T) {
		f := newFake(t)
		f.ticket(nil)
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAssignGroup, map[string]any{"ticket_id": "4521", "group_id": "99"}))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
		assert.Empty(t, f.calls(http.MethodGet, "/api/v2/tickets/4521"), "refused before reading the ticket")
	})
	t.Run("move a resolved ticket", func(t *testing.T) {
		f := newFake(t)
		f.ticket(map[string]any{"status": 4})
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAssignGroup, map[string]any{"ticket_id": "4521", "group_id": "42"}))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	})
	t.Run("move to the same group", func(t *testing.T) {
		f := newFake(t)
		f.ticket(nil)
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAssignGroup, map[string]any{"ticket_id": "4521", "group_id": "41"}))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	})
	t.Run("pattern", func(t *testing.T) {
		f := newFake(t)
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolAssignGroup, map[string]any{"ticket_id": "4521", "group_id": "none"}))
		assert.Error(t, err)
	})
}

func TestAssignTicketGroupAndUndo(t *testing.T) {
	f := newFake(t)
	f.ticket(nil)
	f.override(route{Method: http.MethodPut, Path: "/api/v2/tickets/4521", Body: ticketBody(map[string]any{"group_id": 42, "updated_at": "2026-12-20T09:41:00Z"})})
	s, ctx := f.source(), context.Background()
	req := request(toolAssignGroup, map[string]any{"ticket_id": "4521", "group_id": "42"})
	plan, err := s.PlanTool(ctx, toolConfig(f, nil), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"group_id":"41"}`, string(plan.Before))
	assert.JSONEq(t, `{"group_id":"42"}`, string(plan.After))

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolConfig(f, nil), req)
	require.NoError(t, err)
	puts := f.calls(http.MethodPut, "/api/v2/tickets/4521")
	require.Len(t, puts, 1)
	assert.Equal(t, map[string]any{"group_id": float64(42)}, puts[0].Body, "only the group is sent")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolAssignGroup, res.Undo.Tool)
	assert.Equal(t, map[string]any{"ticket_id": "4521", "group_id": "41"}, res.Undo.Params)

	// The undo plans against the moved ticket.
	f.ticket(map[string]any{"group_id": 42, "updated_at": "2026-12-20T09:41:00Z"})
	_, err = s.PlanTool(ctx, toolConfig(f, nil), request(res.Undo.Tool, res.Undo.Params))
	require.NoError(t, err)
}

func TestUpdateArticleAndUndo(t *testing.T) {
	f := newFake(t)
	f.article(nil)
	f.override(route{Method: http.MethodPut, Path: "/api/v2/solutions/articles/33", Body: articleBody(map[string]any{"description": "<p>New steps</p>", "updated_at": "2026-12-20T10:00:00Z"})})
	s, ctx := f.source(), context.Background()
	req := request(toolUpdateArticle, map[string]any{"article_id": "33", "body": "<p>New steps</p>"})
	plan, err := s.PlanTool(ctx, toolConfig(f, nil), req)
	require.NoError(t, err)
	assert.Equal(t, "updated:2026-03-01T12:00:00Z", plan.Precondition)
	assert.Contains(t, strings.Join(plan.Warnings, " "), "published")
	assert.Empty(t, f.calls(http.MethodPut, "/api/v2/solutions/articles/33"))

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolConfig(f, nil), req)
	require.NoError(t, err)
	puts := f.calls(http.MethodPut, "/api/v2/solutions/articles/33")
	require.Len(t, puts, 1)
	assert.Equal(t, map[string]any{"title": "Reset your password", "description": "<p>New steps</p>"}, puts[0].Body, "the status is left alone")
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"article_id": "33", "title": "Reset your password", "body": "<p>Old steps</p>"}, res.Undo.Params, "the undo restores the previous text")
	undo := request(res.Undo.Tool, res.Undo.Params)
	_, err = pluginsdk.CheckToolRequest(ToolSpecs(), undo, false)
	require.NoError(t, err, "the undo is a valid request")
}

func TestUpdateArticleRefuses(t *testing.T) {
	ctx := context.Background()
	t.Run("folder not allowed", func(t *testing.T) {
		f := newFake(t)
		f.article(map[string]any{"folder_id": 21})
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolUpdateArticle, map[string]any{"article_id": "33", "body": "x"}))
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	})
	t.Run("too long to restore", func(t *testing.T) {
		f := newFake(t)
		f.article(map[string]any{"description": strings.Repeat("a", pluginsdk.MaxLongStringParamLength+1)})
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolUpdateArticle, map[string]any{"article_id": "33", "body": "x"}))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	})
	t.Run("unchanged", func(t *testing.T) {
		f := newFake(t)
		f.article(nil)
		_, err := f.source().PlanTool(ctx, toolConfig(f, nil), request(toolUpdateArticle, map[string]any{"article_id": "33", "body": "<p>Old steps</p>"}))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	})
	t.Run("stale", func(t *testing.T) {
		f := newFake(t)
		f.article(nil)
		req := request(toolUpdateArticle, map[string]any{"article_id": "33", "body": "<p>x</p>"})
		req.Precondition = "updated:2026-01-01T00:00:00Z"
		_, err := f.source().ExecuteTool(ctx, toolConfig(f, nil), req)
		assert.Equal(t, codes.FailedPrecondition, codeOf(err))
		assert.Empty(t, f.calls(http.MethodPut, "/api/v2/solutions/articles/33"))
	})
}

func TestSearchArticles(t *testing.T) {
	f := newFake(t)
	f.override(route{Method: http.MethodGet, Path: "/api/v2/search/solutions", Query: map[string]string{"term": "password"}, Body: []map[string]any{
		articleBody(map[string]any{"description_text": strings.Repeat("Old steps ", 100)}),
		articleBody(map[string]any{"id": 34, "status": 1, "title": "Draft"}),
		articleBody(map[string]any{"id": 35, "title": "Second"}),
	}})
	res, err := f.source().ExecuteTool(context.Background(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "password", "limit": int64(1)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Articles []map[string]any `json:"articles"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Articles, 1)
	assert.Equal(t, "33", out.Articles[0]["article_id"])
	assert.Equal(t, f.base().String()+"/support/solutions/articles/33", out.Articles[0]["url"])
	assert.LessOrEqual(t, len(out.Articles[0]["snippet"].(string)), maxSnippetBytes)

	res, err = f.source().ExecuteTool(context.Background(), f.config(nil), request(toolSearchArticles, map[string]any{"query": "password"}))
	require.NoError(t, err)
	assert.NotContains(t, string(res.Output), "Draft", "drafts are left out")
}
