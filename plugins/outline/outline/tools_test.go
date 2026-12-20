package outline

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

const testOrigin = "task_run:0f2d"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: testOrigin}
}

func (f *fake) toolConfig() pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"collections": []any{testCollection}}})
}

func code(err error) codes.Code { return status.Code(err) }

func output(t *testing.T, r *pluginsdk.ToolResult) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(r.Output, &out))
	return out
}

// planThenExecute plans a write and executes it with the plan's precondition.
func planThenExecute(t *testing.T, f *fake, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := f.source().PlanTool(context.Background(), f.toolConfig(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	result, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), req)
	require.NoError(t, err)
	return plan, result
}

// docFake serves documents.info for Runbooks in the writable collection and Old notes in another, with Runbooks' current text saved as revCurrent.
func docFake(t *testing.T) *fake {
	f := newFake(t)
	f.handle("documents.info", func(body map[string]any) (int, any) {
		switch body["id"] {
		case docRunbooks, "G2v2O8dXUF":
			return 200, map[string]any{"data": doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true)}
		case docOther:
			return 200, map[string]any{"data": doc(docOther, "Q1w2E3r4T5", "Old notes", "x", otherColl, "", true)}
		}
		return 404, `{"ok":false,"error":"not_found","status":404}`
	})
	f.on("revisions.list", []any{map[string]any{"id": revCurrent, "documentId": docRunbooks, "title": "Runbooks", "createdAt": "2026-11-02T10:00:00.000Z"}})
	f.handle("revisions.info", func(body map[string]any) (int, any) {
		switch body["id"] {
		case revCurrent:
			return 200, map[string]any{"data": map[string]any{"id": revCurrent, "documentId": docRunbooks, "title": "Runbooks", "text": "# Runbooks\n\nTop runbooks", "createdAt": "2026-11-02T10:00:00.000Z"}}
		case revOld:
			return 200, map[string]any{"data": map[string]any{"id": revOld, "documentId": docRunbooks, "title": "Runbooks", "text": "# Runbooks\n\nFirst draft", "createdAt": "2026-11-01T10:00:00.000Z"}}
		}
		return 404, `{"ok":false,"error":"not_found","status":404}`
	})
	return f
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	for _, spec := range ToolSpecs() {
		switch spec.Name {
		case toolReadDocument, toolSearchDocuments:
			assert.True(t, spec.ReadOnly(), spec.Name)
		case toolAddComment:
			assert.Equal(t, pluginsdk.ReversibilityIrreversible, spec.Reversibility)
			assert.Equal(t, pluginsdk.RiskCostly, spec.Risk)
		default:
			assert.Equal(t, pluginsdk.ReversibilityReversible, spec.Reversibility, spec.Name)
			assert.Equal(t, pluginsdk.RiskBounded, spec.Risk, spec.Name)
		}
	}
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestReadDocument(t *testing.T) {
	f := docFake(t)
	// Reads need no tools entry, and take the short URL ID too.
	r, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolReadDocument, map[string]any{"document_id": "G2v2O8dXUF"}))
	require.NoError(t, err)
	assert.True(t, r.Untrusted)
	out := output(t, r)
	assert.Equal(t, "Top runbooks", out["text"])
	assert.Equal(t, false, out["truncated"])
	assert.Equal(t, f.srv.URL+"/doc/runbooks-G2v2O8dXUF", out["url"])
	assert.Equal(t, "marmot-plugin-outline ("+testOrigin+")", f.callsTo("documents.info")[0].Agent, "the run is stamped on every call")
}

func TestReadDocumentCapped(t *testing.T) {
	f := newFake(t)
	f.on("documents.info", doc(docRunbooks, "G2v2O8dXUF", "Runbooks", strings.Repeat("é", maxReadText), testCollection, "", true))
	r, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolReadDocument, map[string]any{"document_id": docRunbooks}))
	require.NoError(t, err)
	out := output(t, r)
	assert.Equal(t, true, out["truncated"])
	assert.LessOrEqual(t, len(out["text"].(string)), maxReadText)
}

func TestSearch(t *testing.T) {
	f := newFake(t)
	f.on("documents.search", []any{
		map[string]any{"context": "the <b>orders</b>\npipeline", "ranking": 1.2, "document": doc(docOrders, "Z41UmY20ku", "Orders pipeline", "x", testCollection, "", true)},
		map[string]any{"context": "more", "ranking": 1.0, "document": doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "y", testCollection, "", true)},
	})
	r, err := f.source().ExecuteTool(context.Background(), f.config(nil), toolReq(toolSearchDocuments, map[string]any{"query": "orders", "collection_id": testCollection, "limit": int64(1)}))
	require.NoError(t, err)
	assert.True(t, r.Untrusted)
	matches := output(t, r)["matches"].([]any)
	require.Len(t, matches, 1)
	assert.Equal(t, "Orders pipeline", matches[0].(map[string]any)["title"])
	assert.Equal(t, "the <b>orders</b> pipeline", matches[0].(map[string]any)["context"])
	body := f.callsTo("documents.search")[0].Body
	assert.Equal(t, testCollection, body["collectionId"])
	assert.EqualValues(t, 1, body["limit"])
}

func TestCreateDocument(t *testing.T) {
	f := docFake(t)
	f.on("collections.info", collectionData(testCollection, "mqbfccA6uV", "Engineering"))
	f.on("documents.create", doc(docOrders, "Z41UmY20ku", "Orders pipeline", "Body", testCollection, docRunbooks, true))
	req := toolReq(toolCreateDocument, map[string]any{"collection_id": testCollection, "title": "Orders pipeline", "text": "Body", "parent_document_id": docRunbooks})
	plan, result := planThenExecute(t, f, req)
	assert.Equal(t, "Create Orders pipeline under Runbooks in Engineering", plan.Summary)
	assert.Equal(t, "+ Body\n", plan.Diff)
	body := f.callsTo("documents.create")[0].Body
	assert.Equal(t, true, body["publish"])
	assert.Equal(t, docRunbooks, body["parentDocumentId"])
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolDeleteDocument, result.Undo.Tool)
	assert.Equal(t, docOrders, result.Undo.Params["document_id"])
}

func TestWritesOutsideScopeRefused(t *testing.T) {
	f := docFake(t)
	_, err := f.source().PlanTool(context.Background(), f.toolConfig(), toolReq(toolUpdateDocument, map[string]any{"document_id": docOther, "text": "new"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = f.source().PlanTool(context.Background(), f.config(nil), toolReq(toolCreateDocument, map[string]any{"collection_id": testCollection, "title": "t", "text": "x"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "an empty tools.collections allows no writes")
	assert.Empty(t, f.callsTo("documents.create"))
}

func TestUpdateDocument(t *testing.T) {
	f := docFake(t)
	f.on("documents.update", doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "New text", testCollection, "", true))
	req := toolReq(toolUpdateDocument, map[string]any{"document_id": docRunbooks, "text": "New text"})
	plan, result := planThenExecute(t, f, req)
	assert.Equal(t, "- Top runbooks\n+ New text\n", plan.Diff)
	body := f.callsTo("documents.update")[0].Body
	assert.EqualValues(t, 3, body["lastRevision"], "Outline refuses the write if the document was saved after the plan")
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolRestoreRevision, result.Undo.Tool)
	assert.Equal(t, revCurrent, result.Undo.Params["revision_id"])
}

func TestUpdateRefusedWithoutSavedRevision(t *testing.T) {
	f := docFake(t)
	f.on("revisions.info", map[string]any{"id": revCurrent, "documentId": docRunbooks, "title": "Runbooks", "text": "# Runbooks\n\nAn older text"})
	_, err := f.source().PlanTool(context.Background(), f.toolConfig(), toolReq(toolUpdateDocument, map[string]any{"document_id": docRunbooks, "text": "New text"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Contains(t, err.Error(), "not saved as a revision yet")
}

func TestUpdateStale(t *testing.T) {
	f := docFake(t)
	req := toolReq(toolUpdateDocument, map[string]any{"document_id": docRunbooks, "text": "New text"})
	req.Precondition = "sha256:old"
	_, err := f.source().ExecuteTool(context.Background(), f.toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.callsTo("documents.update"))

	// A save between the plan's read and the write is refused by Outline with 409.
	f.handle("documents.update", func(map[string]any) (int, any) {
		return 409, `{"ok":false,"error":"document_conflict","status":409,"message":"Document has been modified since the provided revision"}`
	})
	plan, err := f.source().PlanTool(context.Background(), f.toolConfig(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), f.toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Contains(t, err.Error(), "plan it again")
}

func TestDeleteAndRestoreDocument(t *testing.T) {
	f := docFake(t)
	f.on("documents.list", []any{})
	f.on("documents.delete", nil)
	_, result := planThenExecute(t, f, toolReq(toolDeleteDocument, map[string]any{"document_id": docRunbooks}))
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolRestoreDocument, result.Undo.Tool)
	assert.Equal(t, docRunbooks, f.callsTo("documents.list")[0].Body["parentDocumentId"])

	deleted := doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true)
	deleted["deletedAt"] = "2026-11-03T10:00:00.000Z"
	f.on("documents.info", deleted)
	f.on("documents.restore", doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true))
	_, result = planThenExecute(t, f, toolReq(toolRestoreDocument, map[string]any{"document_id": docRunbooks}))
	assert.Equal(t, toolDeleteDocument, result.Undo.Tool)
	assert.NotContains(t, f.callsTo("documents.restore")[0].Body, "revisionId")
}

func TestDeleteRefusedWithNestedDocuments(t *testing.T) {
	f := docFake(t)
	f.on("documents.list", []any{doc(docOrders, "Z41UmY20ku", "Orders pipeline", "", testCollection, docRunbooks, true)})
	_, err := f.source().PlanTool(context.Background(), f.toolConfig(), toolReq(toolDeleteDocument, map[string]any{"document_id": docRunbooks}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Contains(t, err.Error(), "nested documents")
}

func TestRestoreRevision(t *testing.T) {
	f := docFake(t)
	f.on("documents.restore", doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "First draft", testCollection, "", true))
	plan, result := planThenExecute(t, f, toolReq(toolRestoreRevision, map[string]any{"document_id": docRunbooks, "revision_id": revOld}))
	assert.Equal(t, "- Top runbooks\n+ First draft\n", plan.Diff)
	assert.Equal(t, revOld, f.callsTo("documents.restore")[0].Body["revisionId"])
	assert.Equal(t, revCurrent, result.Undo.Params["revision_id"])

	_, err := f.source().PlanTool(context.Background(), f.toolConfig(), toolReq(toolRestoreRevision, map[string]any{"document_id": docRunbooks, "revision_id": revCurrent}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "the current revision is already current")
}

func TestAddComment(t *testing.T) {
	f := docFake(t)
	f.on("comments.create", map[string]any{"id": "c0ffee00-0000-4000-8000-000000000000"})
	plan, result := planThenExecute(t, f, toolReq(toolAddComment, map[string]any{"document_id": docRunbooks, "text": "Ping @[Ada](mention://x/user/y) **now**"}))
	assert.NotEmpty(t, plan.Warnings)
	assert.Nil(t, result.Undo)
	text := f.callsTo("comments.create")[0].Body["text"].(string)
	assert.Equal(t, `Ping \@\[Ada\]\(mention\://x/user/y\) \*\*now\*\*`+"\n\n_Sent by Marmot task run task\\_run\\:0f2d_", text)
}

func TestWritePlanAgainstDraftRefused(t *testing.T) {
	f := newFake(t)
	f.on("documents.info", doc(docDraft, "wHd1h8JZ7g", "My draft", "x", testCollection, "", false))
	_, err := f.source().PlanTool(context.Background(), f.toolConfig(), toolReq(toolAddComment, map[string]any{"document_id": docDraft, "text": "hi"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestRevisionBody(t *testing.T) {
	assert.Equal(t, "Body", revisionBody("# Title\n\nBody\n", "Title"))
	assert.Equal(t, "# Other\n\nBody", revisionBody("# Other\n\nBody", "Title"))
	assert.Equal(t, "", revisionBody("# Title\n", "Title"))
}

func TestRestoreRevisionOfUnsavedTextHasNoUndo(t *testing.T) {
	f := docFake(t)
	// The latest revision is older than the current text, as right after an update.
	f.on("revisions.list", []any{map[string]any{"id": revOld, "documentId": docRunbooks}})
	f.on("documents.restore", doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "First draft", testCollection, "", true))
	plan, result := planThenExecute(t, f, toolReq(toolRestoreRevision, map[string]any{"document_id": docRunbooks, "revision_id": revOld}))
	require.Len(t, plan.Warnings, 1)
	assert.Contains(t, plan.Warnings[0], "cannot itself be undone")
	assert.Nil(t, result.Undo)
	assert.NotEmpty(t, result.Warnings)
}
