package intercom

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

const origin = pluginsdk.TaskRunOrigin + "run-42"

func toolConfig(tools map[string]any) pluginsdk.RawConfig {
	cfg := baseConfig()
	cfg["tools"] = tools
	return cfg
}

func allowAll() pluginsdk.RawConfig {
	return toolConfig(map[string]any{"teams": []any{"7", "9"}, "collections": []any{"101"}, "read_conversations": true})
}

func plan(t *testing.T, s *Source, cfg pluginsdk.RawConfig, tool string, params map[string]any) (*pluginsdk.ToolPlan, error) {
	t.Helper()
	return s.PlanTool(context.Background(), cfg, pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin})
}

func execute(t *testing.T, s *Source, cfg pluginsdk.RawConfig, tool string, params map[string]any, precondition string) (*pluginsdk.ToolResult, error) {
	t.Helper()
	return s.ExecuteTool(context.Background(), cfg, pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin, Precondition: precondition})
}

func codeOf(err error) codes.Code {
	return status.Code(err)
}

func TestToolSpecsAreValid(t *testing.T) {
	for _, spec := range ToolSpecs() {
		assert.NotEmpty(t, spec.Description, spec.Name)
		for _, p := range spec.Params {
			assert.NotEmpty(t, p.Description, spec.Name+"."+p.Name)
		}
	}
	// The SDK refuses an invalid manifest when it digests it.
	assert.NotEmpty(t, pluginsdk.ManifestDigest(ToolSpecs()))
}

func TestSearchArticles(t *testing.T) {
	f := newFake(t)
	res, err := execute(t, f.source(), baseConfig(), toolSearchArticles, map[string]any{"query": "refund"}, "")
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Articles []articleHit `json:"articles"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Articles, 1, "only published articles are returned")
	assert.Equal(t, "302", out.Articles[0].ID)
	assert.Equal(t, "published", out.Articles[0].Snippet)
	assert.Empty(t, f.writes())
}

func TestGetConversation(t *testing.T) {
	f := newFake(t)
	s := f.source()

	_, err := execute(t, s, toolConfig(map[string]any{"teams": []any{"7"}}), toolGetConv, map[string]any{"conversation_id": "5001"}, "")
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "conversation reads are off by default")

	_, err = execute(t, s, allowAll(), toolGetConv, map[string]any{"conversation_id": "5002"}, "")
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "a conversation of a team outside the scope is refused")

	_, err = execute(t, s, allowAll(), toolGetConv, map[string]any{"conversation_id": "404"}, "")
	assert.Equal(t, codes.NotFound, codeOf(err))

	res, err := execute(t, s, allowAll(), toolGetConv, map[string]any{"conversation_id": "5001"}, "")
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	out := string(res.Output)
	assert.Contains(t, out, "Card declined twice")
	assert.Contains(t, out, "Grace Customer")
	assert.Contains(t, out, "Looking into it")
	for _, private := range []string{"grace@customer.test", "ada@acme.test", "ext-1", "secret"} {
		assert.NotContains(t, out, private, "emails, contact IDs and redacted parts never leave the plugin")
	}
}

func TestAddNote(t *testing.T) {
	f := newFake(t)
	s := f.source()
	params := map[string]any{"conversation_id": "5001", "note": "Found <b>the</b> cause\n\nSee run"}

	p, err := plan(t, s, allowAll(), toolAddNote, params)
	require.NoError(t, err)
	assert.Equal(t, "team:7/state:open", p.Precondition)
	assert.Empty(t, f.writes(), "planning writes nothing")

	res, err := execute(t, s, allowAll(), toolAddNote, params, p.Precondition)
	require.NoError(t, err)
	assert.Nil(t, res.Undo, "a note cannot be removed")
	w := f.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "/conversations/5001/reply", w[0].Path)
	assert.Equal(t, "note", w[0].Body["message_type"])
	assert.Equal(t, "5", w[0].Body["admin_id"], "the token's own teammate, from /me")
	body := w[0].Body["body"].(string)
	assert.Contains(t, body, "Found &lt;b&gt;the&lt;/b&gt; cause")
	assert.Contains(t, body, "[Posted by Marmot, "+origin+"]")

	_, err = execute(t, s, allowAll(), toolAddNote, params, "team:8/state:open")
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "a changed conversation is refused")

	_, err = plan(t, s, allowAll(), toolAddNote, map[string]any{"conversation_id": "5002", "note": "x"})
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestAddNoteUsesConfiguredAdmin(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := toolConfig(map[string]any{"teams": []any{"7"}, "admin_id": "77"})
	params := map[string]any{"conversation_id": "5001", "note": "x"}
	p, err := plan(t, s, cfg, toolAddNote, params)
	require.NoError(t, err)
	_, err = execute(t, s, cfg, toolAddNote, params, p.Precondition)
	require.NoError(t, err)
	assert.Equal(t, "77", f.writes()[0].Body["admin_id"])
	for _, c := range f.recorded() {
		assert.NotEqual(t, "/me", c.Path)
	}
}

func TestAssignConversation(t *testing.T) {
	f := newFake(t)
	s := f.source()
	params := map[string]any{"conversation_id": "5001", "team_id": "9"}

	_, err := plan(t, s, allowAll(), toolAssign, map[string]any{"conversation_id": "5001", "team_id": "8"})
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "a team outside the scope is refused")
	_, err = plan(t, s, allowAll(), toolAssign, map[string]any{"conversation_id": "5001", "team_id": "7"})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "already with that team")

	p, err := plan(t, s, allowAll(), toolAssign, params)
	require.NoError(t, err)
	assert.Equal(t, "updated:1765000060", p.Precondition)

	_, err = execute(t, s, allowAll(), toolAssign, params, "updated:1")
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.writes())

	res, err := execute(t, s, allowAll(), toolAssign, params, p.Precondition)
	require.NoError(t, err)
	w := f.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "/conversations/5001/parts", w[0].Path)
	assert.Equal(t, map[string]any{"message_type": "assignment", "type": "team", "admin_id": "5", "assignee_id": "9"}, w[0].Body)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolAssign, res.Undo.Tool)
	assert.Equal(t, map[string]any{"conversation_id": "5001", "team_id": "7"}, res.Undo.Params)

	// The undo plans and runs against the new state.
	up, err := plan(t, s, allowAll(), res.Undo.Tool, res.Undo.Params)
	require.NoError(t, err)
	_, err = execute(t, s, allowAll(), res.Undo.Tool, res.Undo.Params, up.Precondition)
	require.NoError(t, err)
	assert.Equal(t, "7", f.conversations["5001"]["team_assignee_id"])
}

func TestCreateDraftArticle(t *testing.T) {
	f := newFake(t)
	s := f.source()

	_, err := plan(t, s, allowAll(), toolCreateDraft, map[string]any{"collection_id": "100", "title": "New", "body": "<p>x</p>"})
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	_, err = plan(t, s, allowAll(), toolCreateDraft, map[string]any{"collection_id": "101", "title": "draft refunds", "body": "<p>x</p>"})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "a title the collection already holds is refused")

	params := map[string]any{"collection_id": "101", "title": "Chargebacks", "body": "<p>How chargebacks work</p>"}
	p, err := plan(t, s, allowAll(), toolCreateDraft, params)
	require.NoError(t, err)
	res, err := execute(t, s, allowAll(), toolCreateDraft, params, p.Precondition)
	require.NoError(t, err)
	w := f.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "draft", w[0].Body["state"])
	assert.Equal(t, float64(101), w[0].Body["parent_id"])
	assert.Equal(t, float64(5), w[0].Body["author_id"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolDeleteDraft, res.Undo.Tool)

	// Undo: delete the new draft.
	up, err := plan(t, s, allowAll(), res.Undo.Tool, res.Undo.Params)
	require.NoError(t, err)
	undone, err := execute(t, s, allowAll(), res.Undo.Tool, res.Undo.Params, up.Precondition)
	require.NoError(t, err)
	assert.NotContains(t, f.articles, res.Undo.Params["article_id"])
	require.NotNil(t, undone.Undo)
	assert.Equal(t, map[string]any{"collection_id": "101", "title": "Chargebacks", "body": "<p>How chargebacks work</p>"}, undone.Undo.Params)
}

func TestUpdateDraftArticle(t *testing.T) {
	f := newFake(t)
	s := f.source()

	_, err := plan(t, s, allowAll(), toolUpdateDraft, map[string]any{"article_id": "302", "title": "t", "body": "b"})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "a published article is refused")
	_, err = plan(t, s, allowAll(), toolUpdateDraft, map[string]any{"article_id": "303", "title": "t", "body": "b"})
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "a draft outside the allowed collections is refused")

	params := map[string]any{"article_id": "301", "title": "Refunds (draft)", "body": "<p>new body</p>"}
	p, err := plan(t, s, allowAll(), toolUpdateDraft, params)
	require.NoError(t, err)
	res, err := execute(t, s, allowAll(), toolUpdateDraft, params, p.Precondition)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"article_id": "301", "title": "Draft refunds", "body": "<p>old body</p>"}, res.Undo.Params)

	_, err = execute(t, s, allowAll(), toolUpdateDraft, params, p.Precondition)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "the article changed since the plan")
}

func TestDeleteDraftRefusesPublished(t *testing.T) {
	f := newFake(t)
	_, err := plan(t, f.source(), allowAll(), toolDeleteDraft, map[string]any{"article_id": "302"})
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.writes())
}

func TestWritesNeedScope(t *testing.T) {
	f := newFake(t)
	for tool, params := range map[string]map[string]any{
		toolAddNote:     {"conversation_id": "5001", "note": "x"},
		toolAssign:      {"conversation_id": "5001", "team_id": "9"},
		toolCreateDraft: {"collection_id": "101", "title": "t", "body": "b"},
		toolUpdateDraft: {"article_id": "301", "title": "t", "body": "b"},
		toolDeleteDraft: {"article_id": "301"},
	} {
		_, err := plan(t, f.source(), baseConfig(), tool, params)
		assert.Equal(t, codes.PermissionDenied, codeOf(err), tool+" with an empty scope")
	}
	assert.Empty(t, f.writes())
}

func TestNoteHTML(t *testing.T) {
	assert.Equal(t, "<p>a &lt;i&gt;<br>b</p><p>c</p>", noteHTML("a <i>\nb\n\nc"))
	assert.False(t, strings.Contains(noteHTML("<script>"), "<script>"))
}
