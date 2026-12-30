package figma

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const testToken = "figd_0a1b2c3d4e5f60718293a4b5c6d7e8f9"

// Privacy traps the fake puts where Figma does: the user on each component and style, the file's creator and last editor, and a comment the plugin must never ask for.
const (
	trapHandle  = "ada.private.handle"
	trapEmail   = "ada@private.example"
	trapComment = "Secret launch date is 3 March"
)

type recorded struct {
	Method string
	Path   string
	Auth   string
	Token  string
	Body   map[string]any
}

// fake is a Figma REST API fake, shaped after Figma's published OpenAPI description (github.com/figma/rest-api-spec, openapi/openapi.yaml, version 0.47.0): library lists under meta, team and project lists without paging, dev resources under dev_resources, and errors as {status, err}.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	fail     map[string]int
	files    map[string]map[string]any
	projects map[string]map[string]any
	teams    map[string]map[string]any
	comps    map[string][]map[string]any
	sets     map[string][]map[string]any
	styles   map[string][]map[string]any
	devRes   map[string][]map[string]any
	vars     map[string]map[string]any
	nextID   int
	// audience is who may open each project, by ID.
	audience map[string]string
}

func user() map[string]any {
	return map[string]any{"id": "77", "handle": trapHandle, "img_url": "https://s3.example/" + trapEmail + ".png", "email": trapEmail}
}

func comp(key, node, name, desc, page, frame string, set map[string]any) map[string]any {
	frameInfo := map[string]any{"nodeId": "9:1", "name": frame, "pageId": "0:1", "pageName": page, "backgroundColor": "#FFFFFF"}
	if set != nil {
		frameInfo["containingComponentSet"] = set
	}
	return map[string]any{
		"key": key, "file_key": "LIB1", "node_id": node, "name": name, "description": desc,
		"thumbnail_url": "https://thumb.example/" + key, "created_at": "2026-01-01T10:00:00Z", "updated_at": "2026-06-01T10:00:00Z",
		"user": user(), "containing_frame": frameInfo,
	}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, nextID: 500, audience: map[string]string{"2001": "plan_view", "2002": "plan_view"}}
	f.teams = map[string]map[string]any{"1001": {"name": "Design", "projects": []any{
		map[string]any{"id": "2001", "name": "Design system"},
		map[string]any{"id": "2002", "name": "Marketing site"},
	}}}
	f.projects = map[string]map[string]any{
		"2001": {"name": "Design system", "files": []any{map[string]any{"key": "LIB1", "name": "Core library", "thumbnail_url": "https://thumb.example/lib1", "last_modified": "2026-12-19T10:00:00Z"}}},
		"2002": {"name": "Marketing site", "files": []any{map[string]any{"key": "SITE2", "name": "Landing", "thumbnail_url": "https://thumb.example/site2", "last_modified": "2026-12-20T09:00:00Z"}}},
	}
	f.files = map[string]map[string]any{
		"LIB1":  {"name": "Core library", "folder_name": "Design system", "editorType": "figma", "url": "https://www.figma.com/design/LIB1", "version": "123", "last_touched_at": "2026-12-19T10:00:00Z", "creator": user(), "last_touched_by": user(), "link_access": "org_view"},
		"SITE2": {"name": "Landing", "folder_name": "Marketing site", "editorType": "figjam", "url": "https://www.figma.com/board/SITE2", "version": "9", "last_touched_at": "2026-12-20T09:00:00Z", "creator": user()},
	}
	buttonSet := map[string]any{"nodeId": "1:10", "name": "Button"}
	f.sets = map[string][]map[string]any{"LIB1": {comp("setbutton", "1:10", "Button", "Buttons trigger actions.\nUse primary once per screen.", "Components", "Actions", nil)}}
	f.comps = map[string][]map[string]any{"LIB1": {
		comp("cmpprimary", "1:11", "Type=Primary", "", "Components", "Actions", buttonSet),
		comp("cmpavatar", "1:20", "Avatar", "Shows who is here", "Components", "People", nil),
	}}
	f.styles = map[string][]map[string]any{"LIB1": {
		{"key": "sty-brand", "file_key": "LIB1", "node_id": "2:1", "style_type": "FILL", "name": "Brand/Primary", "description": "Main brand colour", "created_at": "2026-01-02T10:00:00Z", "updated_at": "2026-05-01T10:00:00Z", "sort_position": "a", "user": user(), "thumbnail_url": "https://thumb.example/sty"},
		{"key": "sty-body", "file_key": "LIB1", "node_id": "2:2", "style_type": "TEXT", "name": "Body", "description": "", "created_at": "2026-01-02T10:00:00Z", "updated_at": "2026-05-01T10:00:00Z", "sort_position": "b", "user": user()},
	}}
	f.devRes = map[string][]map[string]any{"LIB1": {
		{"id": "dr-1", "name": "Button.tsx", "url": "https://github.com/acme/web-ui/blob/main/src/Button.tsx", "file_key": "LIB1", "node_id": "1:10"},
		{"id": "dr-2", "name": "Storybook", "url": "https://storybook.acme.example/?path=/button", "file_key": "LIB1", "node_id": "1:10"},
		{"id": "dr-3", "name": "Avatar", "url": "https://gitlab.com/acme/design/avatar/-/tree/main/src", "file_key": "LIB1", "node_id": "1:20"},
		{"id": "dr-4", "name": "Page spec", "url": "https://linear.app/acme/issue/DS-1", "file_key": "LIB1", "node_id": "0:1"},
	}}
	f.vars = map[string]map[string]any{"LIB1": {
		"variableCollections": map[string]any{"VariableCollectionId:1:1": map[string]any{"id": "VariableCollectionId:1:1", "subscribed_id": "s1", "name": "Colours", "key": "vc-colours", "updatedAt": "2026-06-01T10:00:00Z"}},
		"variables": map[string]any{
			"VariableID:1:2": map[string]any{"id": "VariableID:1:2", "subscribed_id": "s2", "name": "surface", "key": "v2", "variableCollectionId": "VariableCollectionId:1:1", "resolvedDataType": "COLOR", "updatedAt": "2026-06-01T10:00:00Z"},
			"VariableID:1:3": map[string]any{"id": "VariableID:1:3", "subscribed_id": "s3", "name": "radius", "key": "v3", "variableCollectionId": "VariableCollectionId:1:1", "resolvedDataType": "FLOAT", "updatedAt": "2026-06-01T10:00:00Z"},
		},
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source { return &Source{baseURL: f.srv.URL} }

func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func (f *fake) writes() int {
	n := 0
	for _, p := range f.paths() {
		if !strings.HasPrefix(p, "GET ") {
			n++
		}
	}
	return n
}

func (f *fake) reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := recorded{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Token: r.Header.Get("X-Figma-Token")}
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &rec.Body)
	}
	f.requests = append(f.requests, rec)
	if rec.Token != testToken && rec.Auth != "Bearer "+testToken {
		f.reply(w, http.StatusForbidden, map[string]any{"status": 403, "err": "Invalid token"})
		return
	}
	if code, ok := f.fail[r.URL.Path]; ok {
		f.reply(w, code, map[string]any{"status": code, "err": fmt.Sprintf("failure %d", code)})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	notFound := func() {
		f.reply(w, http.StatusNotFound, map[string]any{"status": 404, "error": true, "message": "Not found"})
	}
	switch {
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "v2" && parts[1] == "teams" && parts[3] == "folders":
		var folders []any
		for _, id := range []string{"2001", "2002"} {
			folder := map[string]any{"id": id, "name": "Project " + id, "parent_folder_id": nil}
			if a := f.audience[id]; a != "" {
				folder["sharing_audience_control"] = a
			}
			folders = append(folders, folder)
		}
		f.reply(w, 200, map[string]any{"name": "Design", "folders": folders})
		return
	case r.Method == http.MethodGet && len(parts) == 4 && parts[1] == "teams" && parts[3] == "projects":
		if v, ok := f.teams[parts[2]]; ok {
			f.reply(w, 200, v)
			return
		}
	case r.Method == http.MethodGet && len(parts) == 4 && parts[1] == "projects" && parts[3] == "files":
		if v, ok := f.projects[parts[2]]; ok {
			f.reply(w, 200, v)
			return
		}
	case r.Method == http.MethodGet && len(parts) == 4 && parts[1] == "files":
		key := parts[2]
		if _, ok := f.files[key]; !ok {
			break
		}
		switch parts[3] {
		case "meta":
			f.reply(w, 200, map[string]any{"file": f.files[key]})
		case "components":
			f.reply(w, 200, map[string]any{"status": 200, "error": false, "meta": map[string]any{"components": nonNil(f.comps[key])}})
		case "component_sets":
			f.reply(w, 200, map[string]any{"status": 200, "error": false, "meta": map[string]any{"component_sets": nonNil(f.sets[key])}})
		case "styles":
			f.reply(w, 200, map[string]any{"status": 200, "error": false, "meta": map[string]any{"styles": nonNil(f.styles[key])}})
		case "dev_resources":
			f.reply(w, 200, map[string]any{"dev_resources": nonNil(f.devRes[key])})
		case "comments":
			f.reply(w, 200, map[string]any{"comments": []any{map[string]any{"id": "c1", "message": trapComment, "user": user()}}})
		default:
			notFound()
		}
		return
	case r.Method == http.MethodGet && len(parts) == 5 && parts[1] == "files" && parts[3] == "variables" && parts[4] == "published":
		if v, ok := f.vars[parts[2]]; ok {
			f.reply(w, 200, map[string]any{"status": 200, "error": false, "meta": v})
		} else {
			f.reply(w, 200, map[string]any{"status": 200, "error": false, "meta": map[string]any{"variables": map[string]any{}, "variableCollections": map[string]any{}}})
		}
		return
	case r.Method == http.MethodPost && r.URL.Path == "/v1/dev_resources":
		var created []any
		list, _ := rec.Body["dev_resources"].([]any)
		for _, item := range list {
			m := item.(map[string]any)
			f.nextID++
			res := map[string]any{"id": fmt.Sprintf("dr-%d", f.nextID), "name": m["name"], "url": m["url"], "file_key": m["file_key"], "node_id": m["node_id"]}
			key := m["file_key"].(string)
			f.devRes[key] = append(f.devRes[key], res)
			created = append(created, res)
		}
		f.reply(w, 200, map[string]any{"links_created": created, "errors": []any{}})
		return
	case r.Method == http.MethodDelete && len(parts) == 5 && parts[1] == "files" && parts[3] == "dev_resources":
		key, id := parts[2], parts[4]
		for i, res := range f.devRes[key] {
			if res["id"] == id {
				f.devRes[key] = append(f.devRes[key][:i], f.devRes[key][i+1:]...)
				w.WriteHeader(http.StatusOK)
				return
			}
		}
	}
	notFound()
}

func nonNil(l []map[string]any) []map[string]any {
	if l == nil {
		return []map[string]any{}
	}
	return l
}
