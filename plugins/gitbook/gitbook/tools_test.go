package gitbook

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

const origin = "task_run:3f1c2b8e-5d4a-4c1e-9b7f-2a6d8e0c4b91"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: origin}
}

func (f *fake) toolConfig() pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"spaces": []any{"sp1"}, "propose_spaces": []any{"sp1"}}})
}

func code(err error) codes.Code { return status.Code(err) }

func TestManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestReadPageIsUntrustedAndScoped(t *testing.T) {
	f := newFake(t)
	s := f.source()
	res, err := s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"space_id": "sp1", "page_id": "p1"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Welcome", out["title"])
	assert.Contains(t, out["text"], "Read the **setup guide** first, then deploy.")
	assert.NotContains(t, string(res.Output), trapUserID)
	assert.Equal(t, false, out["truncated"])

	_, err = s.ExecuteTool(context.Background(), f.config(nil), toolReq(toolReadPage, map[string]any{"space_id": "sp1", "page_id": "p1"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "reads need the space in tools.spaces")
	_, err = s.ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"space_id": "sp2", "page_id": "p4"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Empty(t, f.callsTo("/spaces/sp2/content/page/p4"))
}

func TestReadPageCapsText(t *testing.T) {
	f := newFake(t)
	long := make([]byte, maxReadText+100)
	for i := range long {
		long[i] = 'a'
	}
	f.routes["/spaces/sp1/content/page/p2"] = pageDoc("p2", "Setup", "welcome/setup", "", doc(block("paragraph", text(string(long)))))
	res, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"space_id": "sp1", "page_id": "p2"}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Len(t, out["text"], maxReadText)
	assert.Equal(t, true, out["truncated"])
}

func TestSearchPages(t *testing.T) {
	f := newFake(t)
	res, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"space_id": "sp1", "query": "toolchain", "limit": int64(5)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Matches []map[string]any `json:"matches"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Matches, 1)
	assert.Equal(t, "p2", out.Matches[0]["page_id"])
	assert.Equal(t, "Install the toolchain.", out.Matches[0]["snippet"])
	calls := f.callsTo("/spaces/sp1/search")
	require.Len(t, calls, 1)
	assert.Equal(t, "limit=5&query=toolchain", calls[0].Query)
}

func TestProposePageChangeAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolProposePageChange, map[string]any{"space_id": "sp1", "page_id": "p2", "subject": "Clarify setup", "markdown": "Install the toolchain with `make setup`.\n"})
	plan, err := s.PlanTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, kindPage, plan.TargetKind)
	assert.Contains(t, plan.Diff, "- Install the toolchain.\n+ Install the toolchain with `make setup`.")
	assert.Empty(t, f.callsTo("/spaces/sp1/change-requests"), "a plan changes nothing")

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, kindChangeRequest, res.TargetKind)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolCloseChangeRequest, res.Undo.Tool)
	id := res.Undo.Params["change_request_id"].(string)
	cr := f.crs[id]
	assert.Equal(t, "Clarify setup", cr["subject"])
	assert.Equal(t, map[string]any{"changes": []any{map[string]any{"operation": "update_page", "page": "p2", "document": map[string]any{"markdown": "Install the toolchain with `make setup`.\n"}}}}, cr["content"])
	created := f.callsTo("/spaces/sp1/change-requests")[0]
	raw, _ := json.Marshal(created.Body["description"])
	assert.Contains(t, string(raw), origin, "the change request names the run that opened it")
	assert.NotContains(t, string(res.After), trapEmail)

	// Undo: close it, then reopen it as it was.
	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	plan, err = s.PlanTool(ctx, f.toolConfig(), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	closed, err := s.ExecuteTool(ctx, f.toolConfig(), undo)
	require.NoError(t, err)
	assert.Equal(t, "archived", f.crs[id]["status"])
	require.NotNil(t, closed.Undo)
	assert.Equal(t, map[string]any{"space_id": "sp1", "change_request_id": id, "status": "draft"}, closed.Undo.Params)

	reopen := toolReq(closed.Undo.Tool, closed.Undo.Params)
	plan, err = s.PlanTool(ctx, f.toolConfig(), reopen)
	require.NoError(t, err)
	reopen.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, f.toolConfig(), reopen)
	require.NoError(t, err)
	assert.Equal(t, "draft", f.crs[id]["status"])

	for _, p := range f.paths() {
		assert.NotContains(t, p, "comments")
		assert.NotRegexp(t, `^GET .*/change-requests/[^/]+/(content|changes)`, p, "a change request's content is never read")
	}
}

func TestProposeRefusesStaleAndOutOfScope(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolProposePageChange, map[string]any{"space_id": "sp1", "page_id": "p2", "subject": "x", "markdown": "New text"})
	plan, err := s.PlanTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	f.routes["/spaces/sp1/content/page/p2"] = pageDoc("p2", "Setup", "welcome/setup", "", doc(block("paragraph", text("Someone changed it."))))
	f.routes["/spaces/sp1/content/page/p2"].(map[string]any)["updatedAt"] = "2026-12-21T12:00:00.000Z"
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, f.toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.crs)

	_, err = s.PlanTool(ctx, f.config(map[string]any{"tools": map[string]any{"spaces": []any{"sp1"}}}), req)
	assert.Equal(t, codes.PermissionDenied, code(err), "reading a space does not allow proposing in it")

	front := toolReq(toolProposePageChange, map[string]any{"space_id": "sp1", "page_id": "p2", "subject": "x", "markdown": "---\ntags: [secret]\n---\nBody"})
	_, err = s.PlanTool(ctx, f.toolConfig(), front)
	assert.Equal(t, codes.InvalidArgument, code(err))

	group := toolReq(toolProposePageChange, map[string]any{"space_id": "sp1", "page_id": "g1", "subject": "x", "markdown": "Body"})
	f.routes["/spaces/sp1/content/page/g1"] = map[string]any{"id": "g1", "title": "Guides", "type": "group"}
	_, err = s.PlanTool(ctx, f.toolConfig(), group)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestProposeClosesTheChangeRequestWhenTheTextFails(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolProposePageChange, map[string]any{"space_id": "sp1", "page_id": "p2", "subject": "x", "markdown": "New text"})
	plan, err := s.PlanTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	f.fail["/spaces/sp1/change-requests/cr8/content"] = []int{http.StatusBadRequest}
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, f.toolConfig(), req)
	require.Error(t, err)
	assert.Equal(t, "archived", f.crs["cr8"]["status"])
}

func TestCloseRefusesAMergedChangeRequest(t *testing.T) {
	f := newFake(t)
	f.crs["cr1"] = map[string]any{"id": "cr1", "number": 1, "status": "merged", "space": "sp1", "updatedAt": "2026-01-01T00:00:00Z"}
	_, err := f.source().PlanTool(context.Background(), f.toolConfig(), toolReq(toolCloseChangeRequest, map[string]any{"space_id": "sp1", "change_request_id": "cr1"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}
