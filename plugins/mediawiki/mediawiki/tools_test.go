package mediawiki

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

const testOrigin = "task_run:0f2d"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: testOrigin}
}

// toolConfig signs in with a bot password and lets tools touch the Help namespace and the Pipelines category.
func (f *fake) toolConfig() pluginsdk.RawConfig {
	return f.config(map[string]any{
		"username": "Bot@marmot", "bot_password": fakeBotPassword,
		"tools": map[string]any{"namespaces": []any{12}, "categories": []any{"pipelines"}},
	})
}

func code(err error) codes.Code { return status.Code(err) }

func output(t *testing.T, r *pluginsdk.ToolResult) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(r.Output, &out))
	return out
}

func toolFake(t *testing.T) *fake {
	f := newFake(t)
	seedWiki(f)
	return f
}

// planThenExecute plans a write and executes it with the plan's precondition.
func planThenExecute(t *testing.T, f *fake, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := f.source().PlanTool(context.Background(), f.toolConfig(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), req)
	require.NoError(t, err)
	// Marmot stamps the run on an undo it sends.
	if result.Undo != nil {
		result.Undo.Identity, result.Undo.Origin = req.Identity, req.Origin
	}
	return plan, result
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	for _, spec := range ToolSpecs() {
		switch spec.Name {
		case toolReadPage, toolSearchPages:
			assert.True(t, spec.ReadOnly(), spec.Name)
		default:
			assert.Equal(t, pluginsdk.ReversibilityReversible, spec.Reversibility, spec.Name)
			assert.Equal(t, pluginsdk.RiskBounded, spec.Risk, spec.Name)
		}
	}
	for _, name := range []string{"delete_page", "protect_page", "move_page"} {
		for _, spec := range ToolSpecs() {
			assert.NotEqual(t, name, spec.Name)
		}
	}
}

func TestReadPage(t *testing.T) {
	f := toolFake(t)
	r, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"title": "Orders"}))
	require.NoError(t, err)
	assert.True(t, r.Untrusted)
	out := output(t, r)
	assert.Equal(t, "Orders", out["title"])
	assert.Equal(t, []any{"Pipelines"}, out["categories"], "hidden categories are left out")
	assert.Contains(t, out["text"], "The '''orders''' pipeline.")
	assert.Equal(t, "http://wiki.acme.test/wiki/Orders", out["url"])
	assert.Equal(t, false, out["truncated"])

	// Help is allowed by namespace.
	_, err = f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"title": "Help:Style"}))
	require.NoError(t, err)

	for title, want := range map[string]codes.Code{
		"Runbooks":     codes.PermissionDenied, // in no allowed namespace or category
		"User:Ada":     codes.PermissionDenied, // user pages, even in an allowed category
		"Talk:Orders":  codes.PermissionDenied, // talk pages only through namespaces
		"No such page": codes.NotFound,
	} {
		_, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"title": title}))
		assert.Equal(t, want, code(err), title)
	}
}

func TestToolsNeedAnAllowList(t *testing.T) {
	f := toolFake(t)
	_, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolReadPage, map[string]any{"title": "Orders"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.callsWith("titles", "Orders"), "nothing is read without an allow-list")
}

func TestSearchPagesIsBoundedToTheAllowList(t *testing.T) {
	f := toolFake(t)
	r, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "pipeline"}))
	require.NoError(t, err)
	assert.True(t, r.Untrusted)
	matches := output(t, r)["matches"].([]any)
	// Orders matches and is in Pipelines; Kategorie:Pipelines and User:Ada also hold the word but are not searched.
	require.Len(t, matches, 1)
	m := matches[0].(map[string]any)
	assert.Equal(t, "Orders", m["title"])
	assert.Equal(t, "a pipeline & more", m["snippet"])
	calls := f.callsWith("list", "search")
	require.Len(t, calls, 1)
	assert.Equal(t, "12|0", calls[0].Get("srnamespace"), "the allowed namespace, and the catalogued namespace for the allowed category")

	// Runbooks is in namespace 0 but not in Pipelines, so its hit is dropped.
	r, err = f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "top runbooks"}))
	require.NoError(t, err)
	assert.Empty(t, output(t, r)["matches"])
}

func TestEditPageAndUndo(t *testing.T) {
	f := toolFake(t)
	req := toolReq(toolEditPage, map[string]any{"title": "Orders", "text": "New text.\n\n[[Kategorie:Pipelines]]", "summary": "Tidy up"})
	plan, result := planThenExecute(t, f, req)
	assert.Equal(t, "Replace the text of Orders", plan.Summary)
	assert.Contains(t, plan.Diff, "+ New text.")
	require.Len(t, f.edits, 1)
	e := f.edits[0]
	assert.Equal(t, "4", e.Get("pageid"))
	assert.Equal(t, "104", e.Get("baserevid"), "the plan's revision is sent so a conflicting edit is refused")
	assert.Equal(t, "1", e.Get("nocreate"))
	assert.Equal(t, "1", e.Get("bot"), "the account has the bot right")
	assert.Equal(t, "Tidy up (Marmot task run "+testOrigin+")", e.Get("summary"))
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolRestoreRevision, result.Undo.Tool)
	assert.Equal(t, map[string]any{"title": "Orders", "revision_id": "104"}, result.Undo.Params)

	// The undo restores the old text, and its own undo goes back to the edit.
	_, undone := planThenExecute(t, f, *result.Undo)
	assert.Equal(t, "The '''orders''' pipeline.\n\nSee [[Ops runbooks]] and [[Help:Style|style]].\n\n[[Kategorie:Pipelines]]\n[[Category:Maintenance]]", f.byID(4).text)
	assert.Equal(t, "Restore revision 104 (Marmot task run "+testOrigin+")", f.edits[1].Get("summary"))
	assert.Equal(t, map[string]any{"title": "Orders", "revision_id": "111"}, undone.Undo.Params)
}

func TestEditIsNotABotEditWithoutTheRight(t *testing.T) {
	f := toolFake(t)
	f.rights = []string{"read", "edit"}
	planThenExecute(t, f, toolReq(toolEditPage, map[string]any{"title": "Help:Style", "text": "Changed."}))
	assert.Empty(t, f.edits[0].Get("bot"))
	assert.Equal(t, "Edit (Marmot task run "+testOrigin+")", f.edits[0].Get("summary"))
}

func TestEditRefusesAStalePlan(t *testing.T) {
	f := toolFake(t)
	req := toolReq(toolEditPage, map[string]any{"title": "Orders", "text": "Mine."})
	plan, err := f.source().PlanTool(context.Background(), f.toolConfig(), req)
	require.NoError(t, err)

	// Someone else edits between plan and execute.
	f.mu.Lock()
	f.nextRev++
	f.revs[f.nextRev] = &fakeRev{page: 4, text: "Theirs."}
	f.byID(4).revs = append(f.byID(4).revs, f.nextRev)
	f.byID(4).text = "Theirs."
	f.mu.Unlock()

	req.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), f.toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.edits)
}

func TestEditConflictFromTheWikiIsStale(t *testing.T) {
	f := toolFake(t)
	e := &engine{client: f.source().client(&Config{URL: f.endpoint(), Username: "Bot@marmot", BotPassword: fakeBotPassword}, "test"), origin: testOrigin}
	cur := &current{page: &page{PageID: 4, Title: "Orders"}, rev: &revision{RevID: 1}}
	_, _, err := e.edit(context.Background(), &state{cur: cur, text: "x", summary: "s"})
	assert.ErrorIs(t, err, ErrStale)
}

func TestWritesNeedAnAccount(t *testing.T) {
	f := toolFake(t)
	cfg := f.config(map[string]any{"tools": map[string]any{"namespaces": []any{12}}})
	req := toolReq(toolEditPage, map[string]any{"title": "Help:Style", "text": "Anonymous edit."})
	plan, err := f.source().PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.edits)
}

func TestEditRefusals(t *testing.T) {
	f := toolFake(t)
	for name, tc := range map[string]struct {
		req  pluginsdk.ToolRequest
		want codes.Code
	}{
		"same text":    {toolReq(toolEditPage, map[string]any{"title": "Help:Style", "text": "How we write.\n\nMore."}), codes.FailedPrecondition},
		"out of scope": {toolReq(toolEditPage, map[string]any{"title": "Runbooks", "text": "x"}), codes.PermissionDenied},
		"user page":    {toolReq(toolEditPage, map[string]any{"title": "User:Ada", "text": "x"}), codes.PermissionDenied},
		"redirect":     {toolReq(toolEditPage, map[string]any{"title": "Ops runbooks", "text": "x"}), codes.PermissionDenied},
		"missing":      {toolReq(toolEditPage, map[string]any{"title": "Nothing here", "text": "x"}), codes.NotFound},
		"current rev":  {toolReq(toolRestoreRevision, map[string]any{"title": "Orders", "revision_id": "104"}), codes.FailedPrecondition},
		"other page":   {toolReq(toolRestoreRevision, map[string]any{"title": "Orders", "revision_id": "101"}), codes.NotFound},
		"unknown rev":  {toolReq(toolRestoreRevision, map[string]any{"title": "Orders", "revision_id": "999"}), codes.NotFound},
	} {
		_, err := f.source().PlanTool(context.Background(), f.toolConfig(), tc.req)
		assert.Equal(t, tc.want, code(err), name)
	}
	assert.Empty(t, f.edits)
}

func TestAddAndRemoveCategory(t *testing.T) {
	f := toolFake(t)
	plan, result := planThenExecute(t, f, toolReq(toolAddCategory, map[string]any{"title": "Orders", "category": "reviewed_pages"}))
	assert.Equal(t, "Add Orders to Reviewed pages", plan.Summary)
	assert.Contains(t, f.byID(4).text, "\n[[Kategorie:Reviewed pages]]", "the link uses the wiki's own category prefix")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolRemoveCategory, result.Undo.Tool)

	_, undone := planThenExecute(t, f, *result.Undo)
	assert.NotContains(t, f.byID(4).text, "Reviewed")
	assert.Equal(t, toolAddCategory, undone.Undo.Tool)

	// A category linked with the English prefix and a sort key is removed too.
	planThenExecute(t, f, toolReq(toolRemoveCategory, map[string]any{"title": "Orders", "category": "Kategorie:maintenance"}))
	assert.NotContains(t, f.byID(4).text, "Maintenance")
	assert.Contains(t, f.byID(4).text, "[[Kategorie:Pipelines]]")
}

func TestCategoryRefusals(t *testing.T) {
	f := toolFake(t)
	f.add(&fakePage{id: 20, ns: 12, title: "Help:Templated", text: "{{Pipeline box}}", categories: []string{"Kategorie:Boxes"}})
	for name, tc := range map[string]pluginsdk.ToolRequest{
		"already in":    toolReq(toolAddCategory, map[string]any{"title": "Orders", "category": "Pipelines"}),
		"not in":        toolReq(toolRemoveCategory, map[string]any{"title": "Orders", "category": "Elsewhere"}),
		"from template": toolReq(toolRemoveCategory, map[string]any{"title": "Help:Templated", "category": "Boxes"}),
	} {
		_, err := f.source().PlanTool(context.Background(), f.toolConfig(), tc)
		assert.Equal(t, codes.FailedPrecondition, code(err), name)
	}
}

func TestCategoryLinkPattern(t *testing.T) {
	e := &engine{site: testSite()}
	p := e.categoryLinkPattern("Data platform")
	for _, s := range []string{"[[Kategorie:Data platform]]", "[[category:data_platform|Sort]]", "[[ Category : Data  platform ]]\n"} {
		assert.True(t, p.MatchString(s), s)
	}
	for _, s := range []string{"[[Kategorie:Data platforms]]", "[[Data platform]]", "[[:Kategorie:Data platform x]]"} {
		assert.False(t, p.MatchString(s), s)
	}
}
