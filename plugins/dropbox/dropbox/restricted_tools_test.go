package dropbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const noInherit = `"access_inheritance":{".tag":"no_inherit"}`

// sameRefusal checks that what discovery leaves out is refused in the words for something that is not there.
func sameRefusal(t *testing.T, hidden, absent error, hiddenID, absentID string) {
	t.Helper()
	require.Error(t, hidden)
	require.Error(t, absent)
	assert.ErrorContains(t, hidden, "the connection may lack a permission")
	assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
	assert.Equal(t, codes.NotFound, codeOf(hidden))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, "X"), strings.ReplaceAll(hidden.Error(), hiddenID, "X"))
}

// oldInArchive serves old.docx, in Archive in the shared folder Legal, with what Dropbox says of Archive.
func (f *fake) oldInArchive(archive string) {
	f.on(`files/get_metadata {"path":"id:old0000000000000000001"}`, 200, `{".tag":"file","name":"old.md","path_lower":"/policies/legal/archive/old.md","path_display":"/Policies/Legal/Archive/old.md","id":"id:old0000000000000000001","rev":"0161","size":10,"is_downloadable":true,"sharing_info":{"read_only":false,"parent_shared_folder_id":"84528192421"}}`)
	f.on(`files/get_metadata {"path":"/policies/legal/archive"}`, 200, `{".tag":"folder","name":"Archive","path_lower":"/policies/legal/archive","path_display":"/Policies/Legal/Archive","id":"id:archive00000000000001","sharing_info":{"read_only":false,`+archive+`}}`)
	f.on(`files/download {"path":"id:old0000000000000000001"}`, 200, "Old terms")
}

func TestReadFileAnswersForAFolderLeftOutAsForNone(t *testing.T) {
	for name, hide := range map[string]func(*fake){
		"own members":    func(f *fake) { f.restrictLegal(noInherit) },
		"not known here": func(f *fake) { f.restrictLegal(`"access_inheritance":{".tag":"other"}`) },
		"may not open":   func(f *fake) { f.oldInArchive(`"no_access":true`) },
		"passes through": func(f *fake) { f.oldInArchive(`"traverse_only":true`) },
		"not in the list": func(f *fake) {
			f.on(`sharing/list_folders {"limit":1000}`, 200, `{"entries":[]}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.account()
			f.oldInArchive(`"parent_shared_folder_id":"84528192421"`)
			hide(f)
			read := func(id string, folders ...any) error {
				_, err := f.source().ExecuteTool(t.Context(), toolConfig(folders...), toolReq(toolReadFile, map[string]any{"file_id": id}))
				return err
			}
			for _, scope := range []string{"/Policies", "/", "/Handbook"} {
				sameRefusal(t, read("id:old0000000000000000001", scope), read("id:missing0000000000001", scope), "id:old0000000000000000001", "id:missing0000000000001")
			}
			assert.Empty(t, f.callsTo("files/download"), "its text is not even read")
			assert.NoError(t, read("id:old0000000000000000001", "/Policies/Legal/Archive"), "tools.folders names a folder in it")
		})
	}
}

func TestSearchLeavesOutFoldersDiscoveryLeavesOut(t *testing.T) {
	hit := func(id, path string) string {
		return `{"metadata":{".tag":"metadata","metadata":{".tag":"file","name":"` + path[strings.LastIndex(path, "/")+1:] + `","path_lower":"` + strings.ToLower(path) + `","path_display":"` + path + `","id":"id:` + id + `","rev":"a1","size":1`
	}
	const legal = `,"sharing_info":{"parent_shared_folder_id":"84528192421"}}}}`
	f := newFake(t)
	f.account()
	f.restrictLegal(noInherit)
	f.on(`files/search_v2 {"query":"terms","options":{"path":"/Policies","max_results":100,"file_status":"active","filename_only":false}}`, 200, `{"matches":[`+hit("secret", "/Policies/Legal/Redundancies.md")+legal+`],"has_more":true,"cursor":"s2"}`)
	f.on(`files/search/continue_v2 {"cursor":"s2"}`, 200, `{"matches":[`+hit("guide", "/Policies/guide.md")+`}}}],"has_more":false}`)
	search := func(params map[string]any) (*pluginsdk.ToolResult, error) {
		params["query"], params["limit"] = "terms", int64(1)
		return f.source().ExecuteTool(t.Context(), toolConfig("/Policies"), toolReq(toolSearchFiles, params))
	}
	res, err := search(map[string]any{})
	require.NoError(t, err)
	var out struct {
		Files []match `json:"files"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Files, 1, "the place of the hidden file is filled")
	assert.Equal(t, "guide.md", out.Files[0].Name)

	_, hidden := search(map[string]any{"folder": "/Policies/Legal"})
	_, absent := search(map[string]any{"folder": "/Policies/Nothing"})
	sameRefusal(t, hidden, absent, "/Policies/Legal", "/Policies/Nothing")
}

func TestToolsRefuseWhenTheSharedFoldersCannotBeRead(t *testing.T) {
	f := newFake(t)
	f.account()
	f.searchable()
	f.on(`sharing/list_folders {"limit":1000}`, 409, `{"error_summary":"other/..","error":{".tag":"other"}}`)
	_, err := f.source().ExecuteTool(t.Context(), toolConfig("/Policies"), toolReq(toolReadFile, map[string]any{"file_id": "id:guide00000000000000001"}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "guide.md")
}

func TestTriggerLeavesOutFoldersDiscoveryLeavesOut(t *testing.T) {
	f := newFake(t)
	f.account()
	f.restrictLegal(noInherit)
	f.handle = func(w http.ResponseWriter, route, body string, _ http.Header) bool {
		switch route {
		case "files/list_folder/get_latest_cursor":
			writeJSON(w, 200, `{"cursor":"c0"}`)
		case "files/list_folder/continue":
			if !strings.Contains(body, `"c0"`) {
				writeJSON(w, 200, `{"entries":[],"cursor":"c1","has_more":false}`)
				return true
			}
			// Legal itself is deleted, so Dropbox no longer lists it.
			f.routes[`sharing/list_folders `+compact(`{"limit":1000}`)] = reply{status: 200, body: `{"entries":[]}`}
			writeJSON(w, 200, `{"entries":[
				{".tag":"file","name":"a.md","path_lower":"/policies/legal/a.md","path_display":"/Policies/Legal/a.md","id":"id:a","rev":"1","sharing_info":{"parent_shared_folder_id":"84528192421"}},
				{".tag":"deleted","name":"b.md","path_lower":"/policies/legal/b.md","path_display":"/Policies/Legal/b.md"},
				{".tag":"deleted","name":"Legal","path_lower":"/policies/legal","path_display":"/Policies/Legal"},
				{".tag":"deleted","name":"gone.md","path_lower":"/policies/gone.md","path_display":"/Policies/gone.md"}],"cursor":"c1","has_more":false}`)
		default:
			return false
		}
		return true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got []string
	require.NoError(t, f.source().Watch(ctx, tokenConfig(nil), triggerFileChanged, map[string]any{"folders": []string{"/Policies"}}, func(e pluginsdk.TriggerEvent) error {
		got = append(got, e.Detail)
		if e.Detail == "/Policies/gone.md" {
			cancel()
		}
		return nil
	}))
	assert.Equal(t, []string{"/Policies/gone.md"}, got)
}

func TestToolsNameTheScopeTheAppLacks(t *testing.T) {
	f := newFake(t)
	f.account()
	f.on(`sharing/list_folders {"limit":1000}`, 401, `{"error_summary":"missing_scope/..","error":{".tag":"missing_scope","required_scope":"sharing.read"}}`)
	_, err := f.source().ExecuteTool(t.Context(), toolConfig("/Policies"), toolReq(toolSearchFiles, map[string]any{"query": "plan"}))
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.ErrorContains(t, err, "needs sharing.read")
}

func TestSearchLimitsAgreeWithHiddenHitsFirst(t *testing.T) {
	f := newFake(t)
	f.account()
	f.restrictLegal(noInherit)
	var all []string
	for i := range 5 {
		all = append(all, fmt.Sprintf(`{"metadata":{"metadata":{".tag":"file","name":"r%[1]d.md","path_lower":"/policies/legal/r%[1]d.md","path_display":"/Policies/Legal/r%[1]d.md","id":"id:secret%[1]d","rev":"a1","size":1,"sharing_info":{"parent_shared_folder_id":"84528192421"}}}}`, i))
	}
	all = append(all, `{"metadata":{"metadata":{".tag":"file","name":"guide.md","path_lower":"/policies/guide.md","path_display":"/Policies/guide.md","id":"id:guide","rev":"a1","size":1}}}`)
	at, size := 0, 0
	f.handle = func(w http.ResponseWriter, route, body string, _ http.Header) bool {
		if !strings.HasPrefix(route, "files/search") {
			return false
		}
		if route == "files/search_v2" {
			var arg struct {
				Options struct {
					MaxResults int `json:"max_results"`
				} `json:"options"`
			}
			assert.NoError(t, json.Unmarshal([]byte(body), &arg))
			at, size = 0, arg.Options.MaxResults
		}
		end := min(at+size, len(all))
		writeJSON(w, 200, fmt.Sprintf(`{"matches":[%s],"has_more":%t,"cursor":"c"}`, strings.Join(all[at:end], ","), end < len(all)))
		at = end
		return true
	}
	search := func(limit int64) *pluginsdk.ToolResult {
		res, err := f.source().ExecuteTool(t.Context(), toolConfig("/Policies"), toolReq(toolSearchFiles, map[string]any{"query": "terms", "limit": limit}))
		require.NoError(t, err)
		return res
	}
	assert.Equal(t, search(10), search(1))
	assert.Contains(t, string(search(1).Output), "guide.md")
}

func TestSearchSaysThatItStoppedEarly(t *testing.T) {
	f := newFake(t)
	f.account()
	f.restrictLegal(noInherit)
	calls := 0
	f.handle = func(w http.ResponseWriter, route, _ string, _ http.Header) bool {
		if !strings.HasPrefix(route, "files/search") {
			return false
		}
		calls++
		writeJSON(w, 200, `{"matches":[],"has_more":true,"cursor":"c"}`)
		return true
	}
	res, err := f.source().ExecuteTool(t.Context(), toolConfig("/Policies"), toolReq(toolSearchFiles, map[string]any{"query": "terms"}))
	require.NoError(t, err)
	assert.Equal(t, []string{stoppedEarly}, res.Warnings)
	assert.Equal(t, maxSearchPages, calls)
}

// Every hit is in a folder of its own, two below a folder they share, inside a shared folder the list does not hold.
func TestSearchLooksFoldersUpAFewAtATime(t *testing.T) {
	f := newFake(t)
	f.account()
	const hits = 40
	var all, want []string
	for i := range hits {
		all = append(all, fmt.Sprintf(`{"metadata":{"metadata":{".tag":"file","name":"r%[1]d.md","path_lower":"/policies/deep/d%[1]d/r%[1]d.md","path_display":"/Policies/Deep/d%[1]d/r%[1]d.md","id":"id:deep%[1]d","rev":"a1","size":1,"sharing_info":{"parent_shared_folder_id":"999"}}}}`, i))
		if i != 1 {
			want = append(want, fmt.Sprintf("id:deep%d", i))
		}
	}
	f.handle = func(w http.ResponseWriter, route, body string, _ http.Header) bool {
		switch {
		case strings.HasPrefix(route, "files/search"):
			writeJSON(w, 200, fmt.Sprintf(`{"matches":[%s],"has_more":false}`, strings.Join(all, ",")))
		case route == "files/get_metadata" && strings.Contains(body, "/policies/deep"):
			var arg struct {
				Path string `json:"path"`
			}
			assert.NoError(t, json.Unmarshal([]byte(body), &arg))
			sharing := ""
			if arg.Path == "/policies/deep/d1" {
				sharing = `,"sharing_info":{"shared_folder_id":"998"}`
			}
			writeJSON(w, 200, fmt.Sprintf(`{".tag":"folder","name":"x","path_lower":%[1]q,"path_display":%[1]q,"id":"id:x"%[2]s}`, arg.Path, sharing))
		default:
			return false
		}
		return true
	}
	var mu sync.Mutex
	now, most := 0, 0
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		next.ServeHTTP(w, r)
		mu.Lock()
		now--
		mu.Unlock()
	})
	search := func(limit int64) []string {
		res, err := f.source().ExecuteTool(t.Context(), toolConfig("/Policies"), toolReq(toolSearchFiles, map[string]any{"query": "r", "limit": limit}))
		require.NoError(t, err)
		var out struct {
			Files []match `json:"files"`
		}
		require.NoError(t, json.Unmarshal(res.Output, &out))
		var ids []string
		for _, m := range out.Files {
			ids = append(ids, m.ID)
		}
		return ids
	}
	assert.Equal(t, want, search(50), "in the order Dropbox gave them, without the one in a folder of its own")
	assert.Len(t, f.callsTo("files/get_metadata"), hits+1, "each folder is read once")
	assert.LessOrEqual(t, most, 4)
	assert.Greater(t, most, 1)

	before := len(f.callsTo("files/get_metadata"))
	assert.Equal(t, want[:4], search(4))
	assert.LessOrEqual(t, len(f.callsTo("files/get_metadata"))-before, 1+4+8, "no more than the places left need, then twice as many")
}
