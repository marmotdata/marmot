package outline

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

const docAbsent = "00000000-0000-4000-8000-000000000000"

// serveCollection answers for the Archive collection with the permission Outline sends for it, in the list and by ID.
func (f *fake) serveCollection(set func(c map[string]any)) {
	other := collectionData(otherColl, "zzbfccA6uV", "Archive")
	set(other)
	f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), other})
	f.handle("collections.info", func(body map[string]any) (int, any) {
		if body["id"] == otherColl {
			return 200, map[string]any{"data": other}
		}
		return 404, `{"ok":false,"error":"not_found","status":404}`
	})
}

var private = map[string]func(c map[string]any){
	"private":  func(c map[string]any) { c["permission"] = nil },
	"unknown":  func(c map[string]any) { c["permission"] = "something new" },
	"not sent": func(c map[string]any) { delete(c, "permission") },
}

func TestToolsAnswerForAPrivateDocumentAsForNone(t *testing.T) {
	for name, set := range private {
		t.Run(name, func(t *testing.T) {
			f := docFake(t)
			f.serveCollection(set)
			run := func(tool, id string) error {
				params := map[string]any{"document_id": id}
				if tool == toolReadDocument {
					_, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(tool, params))
					return err
				}
				if tool != toolDeleteDocument && tool != toolRestoreDocument {
					params["text"] = "new"
				}
				_, err := f.source().PlanTool(t.Context(), f.toolConfig(), toolReq(tool, params))
				return err
			}
			for _, tool := range []string{toolReadDocument, toolUpdateDocument, toolDeleteDocument, toolRestoreDocument, toolAddComment} {
				hidden, absent := run(tool, docOther), run(tool, docAbsent)
				require.Error(t, hidden, tool)
				assert.Equal(t, codes.NotFound, code(hidden), tool)
				assert.Equal(t, strings.ReplaceAll(absent.Error(), docAbsent, docOther), hidden.Error(), tool)
			}
			for _, config := range []map[string]any{{"collections": []any{otherColl}}, {"tools": map[string]any{"collections": []any{otherColl}}}} {
				r, err := f.source().ExecuteTool(t.Context(), f.config(config), toolReq(toolReadDocument, map[string]any{"document_id": docOther}))
				require.NoError(t, err, "the settings name the collection")
				assert.Equal(t, "x", output(t, r)["text"])
			}
		})
	}
}

func TestReadLeavesOutADraft(t *testing.T) {
	f := newFake(t)
	f.on("documents.info", doc(docDraft, "wHd1h8JZ7g", "My draft", "x", testCollection, "", false))
	_, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolReadDocument, map[string]any{"document_id": docDraft}))
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, code(err))
	assert.ErrorContains(t, err, "Marmot also leaves out what only some people may see")
	assert.NotContains(t, err.Error(), "My draft")
}

func TestReadRefusesWhenTheCollectionCannotBeRead(t *testing.T) {
	f := docFake(t)
	fail := func(map[string]any) (int, any) { return 500, `{"ok":false,"error":"internal_error","status":500}` }
	f.handle("collections.info", fail)
	f.handle("collections.list", fail)
	_, err := f.source().ExecuteTool(t.Context(), f.config(nil), toolReq(toolReadDocument, map[string]any{"document_id": docOther}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "Old notes")
	f.on("documents.search", []any{map[string]any{"context": "x", "document": doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", true)}})
	_, err = f.source().ExecuteTool(t.Context(), f.config(nil), toolReq(toolSearchDocuments, map[string]any{"query": "orders"}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "Old notes")
}

func TestSearchLeavesOutPrivateCollections(t *testing.T) {
	for name, set := range private {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.serveCollection(set)
			all := []any{
				map[string]any{"context": "a", "document": doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", true)},
				map[string]any{"context": "b", "document": doc(docDraft, "wHd1h8JZ7g", "My draft", "", testCollection, "", false)},
				map[string]any{"context": "c", "document": doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "", testCollection, "", true)},
				map[string]any{"context": "d", "document": doc(docOrders, "Z41UmY20ku", "Orders pipeline", "", testCollection, "", true)},
			}
			f.handle("documents.search", func(body map[string]any) (int, any) {
				offset, limit := int(body["offset"].(float64)), int(body["limit"].(float64))
				return 200, map[string]any{"data": all[min(offset, len(all)):min(offset+limit, len(all))]}
			})
			r, err := f.source().ExecuteTool(t.Context(), f.config(nil), toolReq(toolSearchDocuments, map[string]any{"query": "x", "limit": int64(2)}))
			require.NoError(t, err)
			var titles []any
			for _, m := range output(t, r)["matches"].([]any) {
				titles = append(titles, m.(map[string]any)["title"])
			}
			assert.Equal(t, []any{"Runbooks", "Orders pipeline"}, titles, "the places of the hidden matches are filled")
			assert.Equal(t, "2 matching documents", r.Summary)
			assert.Len(t, f.callsTo("collections.list"), 1)

			search := func(id string) error {
				_, err := f.source().ExecuteTool(t.Context(), f.config(nil), toolReq(toolSearchDocuments, map[string]any{"query": "x", "collection_id": id}))
				return err
			}
			hidden, absent := search(otherColl), search(docAbsent)
			require.Error(t, hidden)
			assert.Equal(t, codes.NotFound, code(hidden))
			assert.Equal(t, strings.ReplaceAll(absent.Error(), docAbsent, otherColl), hidden.Error())
		})
	}
}

func TestSearchLimitsAgreeWithHiddenHitsFirst(t *testing.T) {
	f := newFake(t)
	f.serveCollection(private["private"])
	all := []any{}
	for range 5 {
		all = append(all, map[string]any{"context": "a", "document": doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", true)})
	}
	all = append(all, map[string]any{"context": "c", "document": doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "", testCollection, "", true)})
	f.handle("documents.search", func(body map[string]any) (int, any) {
		offset, limit := int(body["offset"].(float64)), int(body["limit"].(float64))
		return 200, map[string]any{"data": all[min(offset, len(all)):min(offset+limit, len(all))]}
	})
	search := func(limit int64) *pluginsdk.ToolResult {
		r, err := f.source().ExecuteTool(t.Context(), f.config(nil), toolReq(toolSearchDocuments, map[string]any{"query": "x", "limit": limit}))
		require.NoError(t, err)
		return r
	}
	assert.Equal(t, search(10), search(1))
	assert.Contains(t, string(search(1).Output), "Runbooks")
}

func TestSearchSaysThatItStoppedEarly(t *testing.T) {
	f := newFake(t)
	f.serveCollection(private["private"])
	full := []any{}
	for range searchPage {
		full = append(full, map[string]any{"context": "a", "document": doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", true)})
	}
	f.handle("documents.search", func(map[string]any) (int, any) { return 200, map[string]any{"data": full} })
	r, err := f.source().ExecuteTool(t.Context(), f.config(nil), toolReq(toolSearchDocuments, map[string]any{"query": "x"}))
	require.NoError(t, err)
	assert.Equal(t, []string{stoppedEarly}, r.Warnings)
	assert.Len(t, f.callsTo("documents.search"), maxSearchPages)
}

func TestASearchOutlineRefusesNamesThePermission(t *testing.T) {
	refused := func(map[string]any) (int, any) {
		return 403, map[string]any{"ok": false, "error": "authorization_error", "message": "Authorization error"}
	}
	f := newFake(t)
	search := func() (*pluginsdk.ToolResult, error) {
		return f.source().ExecuteTool(t.Context(), f.config(nil), toolReq(toolSearchDocuments, map[string]any{"query": "x"}))
	}
	f.on("documents.search", []any{map[string]any{"context": "x", "document": doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", true)}})
	f.handle("collections.list", refused)
	unchecked, err := search()
	require.NoError(t, err)
	f.on("documents.search", []any{})
	none, err := search()
	require.NoError(t, err)
	assert.Equal(t, none, unchecked, "a match that cannot be checked is answered as no match")
	require.Len(t, none.Warnings, 1)
	assert.Contains(t, none.Warnings[0], "collections.list")

	f.handle("documents.search", refused)
	_, err = search()
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.ErrorContains(t, err, "The connection may lack a permission: it needs an API key with the read scope, or with documents.search")
}
