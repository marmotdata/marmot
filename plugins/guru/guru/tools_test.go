package guru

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
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "e2e@example.com", Origin: pluginsdk.TaskRunOrigin + "t1"}
}

func codeOf(err error) codes.Code { return status.Code(err) }

func (f *fake) writes() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.Method != "GET" {
			out = append(out, r)
		}
	}
	return out
}

func TestReadCard(t *testing.T) {
	f := newFake(t)
	res, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadCard, map[string]any{"card_id": c1}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Restore a database", out["title"])
	assert.Equal(t, "trusted", out["verification_state"])
	assert.Contains(t, out["text"], "## Restore a database")
	assert.NotContains(t, string(res.Output), trapEmail)

	// A card outside tools.collections is refused, as is an archived one.
	_, err = f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadCard, map[string]any{"card_id": c9}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolReadCard, map[string]any{"card_id": c4}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	_, err = f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolReadCard, map[string]any{"card_id": c1}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestSearchCards(t *testing.T) {
	f := newFake(t)
	res, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchCards, map[string]any{"query": "deploy", "limit": int64(5)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Matches []map[string]any `json:"matches"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Matches, 2, "the card of a collection tools may not read is dropped")
	assert.Equal(t, c1, out.Matches[0]["card_id"])
	assert.Equal(t, c2, out.Matches[1]["card_id"])
	assert.Equal(t, "Run `make deploy`.", out.Matches[1]["snippet"])

	_, err = f.source().ExecuteTool(context.Background(), f.toolConfig(), toolReq(toolSearchCards, map[string]any{"query": "x", "collection_id": col2}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolSearchCards, map[string]any{"query": "x"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestVerifyAndUnverify(t *testing.T) {
	f := newFake(t)
	src := f.source()
	ctx := context.Background()

	// c5 needs verification; c1 is trusted, so verifying it is refused.
	_, err := src.PlanTool(ctx, f.toolConfig(), toolReq(toolVerifyCard, map[string]any{"card_id": c1}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	req := toolReq(toolVerifyCard, map[string]any{"card_id": c5})
	plan, err := src.PlanTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, "card/"+c5, plan.Target)
	assert.JSONEq(t, `{"verification_state":"needs_verification"}`, string(plan.Before))
	assert.Empty(t, f.writes(), "a plan changes nothing")

	stale := req
	stale.Precondition = "sha256:00"
	_, err = src.ExecuteTool(ctx, f.toolConfig(), stale)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.writes())

	req.Precondition = plan.Precondition
	res, err := src.ExecuteTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolUnverifyCard, res.Undo.Tool)
	assert.Equal(t, c5, res.Undo.Params["card_id"])
	w := f.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "PUT", w[0].Method)
	assert.Equal(t, "/api/v1/cards/"+c5+"/verify", w[0].Path)

	// The undo plans and runs against the new state.
	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	uplan, err := src.PlanTool(ctx, f.toolConfig(), undo)
	require.NoError(t, err)
	undo.Precondition = uplan.Precondition
	ures, err := src.ExecuteTool(ctx, f.toolConfig(), undo)
	require.NoError(t, err)
	assert.Equal(t, toolVerifyCard, ures.Undo.Tool)
	w = f.writes()
	require.Len(t, w, 2)
	assert.Equal(t, "POST", w[1].Method)
	assert.Equal(t, "/api/v1/cards/"+c5+"/unverify", w[1].Path)

	// Outside tools.verify_collections nothing is planned.
	_, err = src.PlanTool(ctx, f.config(map[string]any{"tools": map[string]any{"collections": []any{col1}}}), toolReq(toolVerifyCard, map[string]any{"card_id": c5}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestProposeCardUpdate(t *testing.T) {
	f := newFake(t)
	src := f.source()
	ctx := context.Background()
	old := f.cards[c2]["content"].(string)

	req := toolReq(toolProposeCardUpdate, map[string]any{"card_id": c2, "content": "<p>Run <code>make release</code>.</p>"})
	plan, err := src.PlanTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	assert.Contains(t, plan.Diff, "- Run `make deploy`.")
	assert.Contains(t, plan.Diff, "+ Run `make release`.")
	assert.Empty(t, f.writes())

	req.Precondition = plan.Precondition
	res, err := src.ExecuteTool(ctx, f.toolConfig(), req)
	require.NoError(t, err)
	w := f.writes()
	require.Len(t, w, 1)
	assert.Equal(t, "PUT", w[0].Method)
	assert.Equal(t, "/api/v1/cards/"+c2+"/extended", w[0].Path)
	assert.Equal(t, "<p>Run <code>make release</code>.</p>", w[0].Body["content"])
	// Every other field goes back as Guru sent it, so the title, verifiers and tags stay.
	assert.Equal(t, "Deploy", w[0].Body["preferredPhrase"])
	assert.Len(t, w[0].Body["verifiers"], 2)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolProposeCardUpdate, res.Undo.Tool)
	assert.Equal(t, old, res.Undo.Params["content"])

	// Planned again on the old precondition, the card has moved on.
	_, err = src.ExecuteTool(ctx, f.toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	// The same content is refused, and so is a collection tools may not edit.
	_, err = src.PlanTool(ctx, f.toolConfig(), toolReq(toolProposeCardUpdate, map[string]any{"card_id": c2, "content": "<p>Run <code>make release</code>.</p>"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	_, err = src.PlanTool(ctx, f.toolConfig(), toolReq(toolProposeCardUpdate, map[string]any{"card_id": c9, "content": "x"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestProposeRefusesContentAnUndoCannotRestore(t *testing.T) {
	f := newFake(t)
	f.cards[c2]["content"] = "<p>a\x01b</p>"
	_, err := f.source().PlanTool(context.Background(), f.toolConfig(), toolReq(toolProposeCardUpdate, map[string]any{"card_id": c2, "content": "<p>new</p>"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
}
