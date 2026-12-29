package dropbox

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

func toolConfig(folders ...any) pluginsdk.RawConfig {
	return tokenConfig(map[string]any{"tools": map[string]any{"folders": folders}})
}

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Origin: "run-1"}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestManifestsAreValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	for _, spec := range ToolSpecs() {
		assert.Equal(t, pluginsdk.RiskRead, spec.Risk, spec.Name)
		assert.Equal(t, pluginsdk.ReversibilityReadOnly, spec.Reversibility, spec.Name)
	}
}

func (f *fake) searchable() {
	f.on(`files/search_v2 {"query":"expense","options":{"path":"/Policies","max_results":100,"file_status":"active","filename_only":false}}`, 200, `{"matches":[
		{"match_type":{".tag":"filename"},"metadata":{".tag":"metadata","metadata":{".tag":"file","name":"guide.md","path_lower":"/policies/guide.md","path_display":"/Policies/guide.md","id":"id:guide00000000000000001","server_modified":"2026-03-01T09:00:05Z","rev":"a1","size":64,"sharing_info":{"read_only":false,"parent_shared_folder_id":"1","modified_by":"`+trapModifier+`"}}}},
		{"match_type":{".tag":"content"},"metadata":{".tag":"metadata","metadata":{".tag":"folder","name":"Expenses","path_lower":"/policies/expenses","path_display":"/Policies/Expenses","id":"id:expfolder"}}},
		{"match_type":{".tag":"content"},"metadata":{".tag":"metadata","metadata":{".tag":"file","name":"leak.md","path_lower":"/private/leak.md","path_display":"/Private/leak.md","id":"id:leak","server_modified":"2026-03-01T09:00:05Z","rev":"a2","size":1}}}],"has_more":false}`)
	f.on(`files/get_metadata {"path":"id:guide00000000000000001"}`, 200, `{".tag":"file","name":"guide.md","path_lower":"/policies/guide.md","path_display":"/Policies/guide.md","id":"id:guide00000000000000001","server_modified":"2026-03-01T09:00:05Z","rev":"a1","size":64,"is_downloadable":true}`)
	f.on(`files/get_metadata {"path":"id:contract0000000000001"}`, 200, `{".tag":"file","name":"contract.pdf","path_lower":"/policies/legal/contract.pdf","path_display":"/Policies/Legal/contract.pdf","id":"id:contract0000000000001","rev":"1","size":4096,"is_downloadable":true}`)
	f.on(`files/get_metadata {"path":"id:secret000000000000001"}`, 200, `{".tag":"file","name":"secret.md","path_lower":"/private/secret.md","path_display":"/Private/secret.md","id":"id:secret000000000000001","rev":"1","size":10,"is_downloadable":true}`)
	f.on(`files/get_metadata {"path":"id:terms00000000000000001"}`, 200, `{".tag":"file","name":"Terms.paper","path_lower":"/policies/legal/terms.paper","path_display":"/Policies/Legal/Terms.paper","id":"id:terms00000000000000001","rev":"1","size":900,"is_downloadable":false,"export_info":{"export_as":"html","export_options":["html","markdown"]}}`)
}

func TestSearchFilesStaysInScope(t *testing.T) {
	f := newFake(t)
	f.account()
	f.searchable()
	res, err := f.source().ExecuteTool(context.Background(), toolConfig("/Policies"), toolReq(toolSearchFiles, map[string]any{"query": "expense"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Files []match `json:"files"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, []match{{ID: "id:guide00000000000000001", Name: "guide.md", Path: "/Policies/guide.md", Extension: "md", Modified: "2026-03-01T09:00:05Z", URL: "https://www.dropbox.com/preview/Policies/guide.md"}}, out.Files, "folders and files outside tools.folders are dropped")
	assert.NotContains(t, string(res.Output), trapModifier)

	_, err = f.source().ExecuteTool(context.Background(), toolConfig("/Policies"), toolReq(toolSearchFiles, map[string]any{"query": "expense", "folder": "/Private"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = f.source().ExecuteTool(context.Background(), toolConfig("/Policies"), toolReq(toolSearchFiles, map[string]any{"query": "expense", "folder": "/"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "the root is allowed only when tools.folders allows the whole account")
	_, err = f.source().ExecuteTool(context.Background(), tokenConfig(nil), toolReq(toolSearchFiles, map[string]any{"query": "expense"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "no tools.folders allows nothing")
}

func TestReadFile(t *testing.T) {
	f := newFake(t)
	f.account()
	f.searchable()
	s := f.source()
	res, err := s.ExecuteTool(context.Background(), toolConfig("/policies"), toolReq(toolReadFile, map[string]any{"file_id": "id:guide00000000000000001"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "# Expense guide\n\n  Claims over 500 need approval from a manager.", out["text"])
	assert.Equal(t, false, out["truncated"])
	dl := f.callsTo("files/download")
	require.Len(t, dl, 1)
	assert.Equal(t, "bytes=0-65539", dl[0].headers.Get("Range"))

	res, err = s.ExecuteTool(context.Background(), toolConfig("/Policies/Legal"), toolReq(toolReadFile, map[string]any{"file_id": "id:terms00000000000000001"}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "# Terms\n\n- Payment within 30 days", out["text"])

	_, err = s.ExecuteTool(context.Background(), toolConfig("/Policies"), toolReq(toolReadFile, map[string]any{"file_id": "id:secret000000000000001"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Len(t, f.callsTo("files/download"), 1, "a file out of scope is never downloaded")
	_, err = s.ExecuteTool(context.Background(), toolConfig("/Policies"), toolReq(toolReadFile, map[string]any{"file_id": "id:contract0000000000001"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err), "a PDF has no text the plugin reads")
	_, err = s.ExecuteTool(context.Background(), toolConfig("/Policies"), toolReq(toolReadFile, map[string]any{"file_id": "id:missing0000000000001"}))
	assert.Equal(t, codes.NotFound, codeOf(err))
	_, err = s.ExecuteTool(context.Background(), toolConfig("/Pol"), toolReq(toolReadFile, map[string]any{"file_id": "id:guide00000000000000001"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err), "a folder whose name is a prefix of another is not its parent")
}

func TestReadFileSaysWhenCut(t *testing.T) {
	f := newFake(t)
	f.account()
	f.searchable()
	long := make([]byte, maxToolText+4)
	for i := range long {
		long[i] = 'a'
	}
	f.on(`files/download {"path":"id:guide00000000000000001"}`, 206, string(long))
	res, err := f.source().ExecuteTool(context.Background(), toolConfig("/Policies"), toolReq(toolReadFile, map[string]any{"file_id": "id:guide00000000000000001"}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, true, out["truncated"])
	assert.Len(t, out["text"], maxToolText)
}

func TestPlanToolIsRefused(t *testing.T) {
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig("/A"), toolReq(toolReadFile, nil))
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}
