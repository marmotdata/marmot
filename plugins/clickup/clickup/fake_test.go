package clickup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/status"
)

const testToken = "pk_test_token"

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  map[string]string
	Auth   string
	Body   map[string]any
}

// fake is a ClickUp REST API v2 fake, shaped after ClickUp's published OpenAPI reference (https://developer.clickup.com/openapi/clickup-api-v2-reference.json): teams, spaces, folders and lists each listed under their own key, archived objects listed only with archived=true, errors as {"err", "ECODE"} and the rate limit as a 429 with X-RateLimit-Reset. Every answer carries the extra fields the real API sends, email addresses included, so tests can check the plugin drops them.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// fail answers a path with this status.
	fail map[string]int
	// limited answers this many requests with a 429 before serving them.
	limited int
	// limitedACLs does so for the requests that ask who may see something.
	limitedACLs int
	resetAt     string

	teams          []map[string]any
	spaces         map[string][]map[string]any
	folders        map[string][]map[string]any
	folderless     map[string][]map[string]any
	folderLists    map[string][]map[string]any
	fields         map[string][]map[string]any
	listDetail     map[string]map[string]any
	tasks          map[string]map[string]any
	taskOrder      map[string][]string
	nextTask       int
	clockMillis    int64
	comments       []map[string]any
	archivedSpaces map[string][]map[string]any
	// private holds the folders and lists that are private, by ID, and untold those whose access ClickUp does not tell this token.
	private, untold map[string]bool
}

func st(name, typ string, i int) map[string]any {
	return map[string]any{"id": "p_" + strings.ReplaceAll(name, " ", "_"), "status": name, "type": typ, "orderindex": i, "color": "#d3d3d3"}
}

func user(id int, name, email string) map[string]any {
	return map[string]any{"user": map[string]any{"id": id, "username": name, "email": email, "color": "#000000", "profilePicture": "https://attachments.example/" + strconv.Itoa(id) + ".jpg", "initials": "XX"}}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, private: map[string]bool{}, untold: map[string]bool{}, nextTask: 1, clockMillis: 1767225600000}
	f.teams = []map[string]any{{
		"id": "9001", "name": "Acme Analytics", "color": "#000000", "avatar": nil,
		"members": []any{user(1, "Ada Lovelace", "ada@private.example"), user(2, "Grace Hopper", "grace@private.example")},
	}}
	spaceStatuses := []any{st("in progress", "custom", 1), st("to do", "open", 0), st("complete", "closed", 2)}
	f.spaces = map[string][]map[string]any{"9001": {
		{
			"id": "90010", "name": "Data Platform", "private": false, "color": nil, "archived": false, "statuses": spaceStatuses, "multiple_assignees": true,
			"features": map[string]any{"due_dates": map[string]any{"enabled": true}, "time_tracking": map[string]any{"enabled": false}, "custom_fields": map[string]any{"enabled": true}},
			"members":  []any{user(1, "Ada Lovelace", "ada@private.example")},
		},
		{"id": "90011", "name": "Finance", "private": false, "archived": false, "statuses": []any{st("open", "open", 0), st("closed", "closed", 1)}, "multiple_assignees": false},
	}}
	f.archivedSpaces = map[string][]map[string]any{"9001": {
		{"id": "90019", "name": "Old space", "private": false, "archived": true, "statuses": []any{st("open", "open", 0)}},
	}}
	f.folders = map[string][]map[string]any{
		"90010": {
			{"id": "300", "name": "Pipelines", "orderindex": 0, "override_statuses": false, "hidden": false, "space": map[string]any{"id": "90010"}, "task_count": "12", "statuses": []any{}, "lists": []any{}},
			{"id": "301", "name": "Dashboards", "orderindex": 1, "override_statuses": true, "hidden": true, "space": map[string]any{"id": "90010"}, "task_count": "3", "statuses": []any{st("draft", "open", 0), st("published", "closed", 1)}, "lists": []any{}},
			{"id": "302", "name": "Ingestion jobs", "orderindex": 2, "override_statuses": false, "hidden": false, "space": map[string]any{"id": "90010"}, "task_count": "0", "statuses": []any{}, "lists": []any{}, "parent_folder": "300"},
		},
	}
	list := func(id, name, content string, folderID string, extra map[string]any) map[string]any {
		l := map[string]any{
			"id": id, "name": name, "orderindex": 0, "content": content, "status": nil, "priority": nil, "assignee": nil,
			"task_count": 7, "due_date": nil, "start_date": nil, "archived": false, "override_statuses": false, "permission_level": "create",
			"space":  map[string]any{"id": "90010", "name": "Data Platform", "access": true},
			"folder": map[string]any{"id": "hidden_" + id, "name": "hidden", "hidden": true, "access": true},
		}
		if folderID != "" {
			l["folder"] = map[string]any{"id": folderID, "name": "folder", "hidden": false, "access": true}
		}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	f.folderLists = map[string][]map[string]any{
		"300": {list("4001", "Incidents", "Every pipeline incident.\nOne task per incident.", "300", map[string]any{"priority": map[string]any{"priority": "high", "color": "#f50000"}, "due_date": "1767225600000"})},
		"301": {list("4002", "Executive dashboards", "", "301", nil)},
		"302": {list("4004", "Nightly loads", "", "302", map[string]any{"override_statuses": true, "statuses": []any{st("queued", "open", 0), st("done", "closed", 1)}})},
	}
	f.folderless = map[string][]map[string]any{
		"90010": {list("4003", "Datasets", "Every dataset we publish.", "", nil)},
		"90011": {list("4005", "Budgets", "", "", map[string]any{"space": map[string]any{"id": "90011", "name": "Finance"}})},
	}
	var tiers []any
	for i := range 52 {
		tiers = append(tiers, map[string]any{"id": fmt.Sprintf("tier-%d", i), "label": fmt.Sprintf("Tier %d", 51-i), "color": nil, "orderindex": 51 - i})
	}
	f.fields = map[string][]map[string]any{
		"4001": {
			{"id": "f-sev", "name": "Severity", "type": "drop_down", "type_config": map[string]any{"options": []any{
				map[string]any{"id": "o-high", "name": "High", "orderindex": 1, "color": "#f00"},
				map[string]any{"id": "o-low", "name": "Low", "orderindex": 0, "color": "#0f0"},
			}}, "date_created": "1566400407303", "hide_from_guests": false},
			{"id": "f-email", "name": "Reporter email", "type": "email", "type_config": map[string]any{}, "date_created": "1566400407303", "hide_from_guests": true},
			{"id": "f-notes", "name": "Root cause", "type": "text", "type_config": map[string]any{}, "date_created": "1566400407303", "hide_from_guests": false},
			{"id": "f-owner", "name": "Owner", "type": "users", "type_config": map[string]any{}, "date_created": "1566400407303", "hide_from_guests": false},
			{"id": "f-rel", "name": "Datasets", "type": "list_relationship", "type_config": map[string]any{"fields": []any{}, "subcategory_id": "4003", "linked_subcategory_access": true}, "date_created": "1566400407303", "hide_from_guests": false},
		},
		"4003": {
			{"id": "f-tier", "name": "Tier", "type": "labels", "type_config": map[string]any{"options": tiers}, "date_created": "1566400407303", "hide_from_guests": false},
			{"id": "f-ext", "name": "Upstream", "type": "list_relationship", "type_config": map[string]any{"subcategory_id": "9999"}, "date_created": "1566400407303", "hide_from_guests": false},
		},
	}
	f.listDetail = map[string]map[string]any{
		"4001": {"id": "4001", "name": "Incidents", "archived": false, "space": map[string]any{"id": "90010"}, "statuses": spaceStatuses, "inbound_address": "add.task.4001@tasks.clickup.example"},
		"4003": {"id": "4003", "name": "Datasets", "archived": false, "space": map[string]any{"id": "90010"}, "statuses": spaceStatuses},
	}
	f.tasks = map[string]map[string]any{}
	f.taskOrder = map[string][]string{}
	f.addTask("4001", "abc123", "Nightly load failed", "to do", 1767225000000, 1767225000000)
	f.addTask("4001", "abc124", "E2E-TRAP-TASK reported by Jane Roe", "complete", 1767225000000, 1767225000000)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) addTask(listID, id, name, statusName string, created, updated int64) {
	f.tasks[id] = map[string]any{
		"id": id, "custom_id": nil, "name": name, "text_content": "secret body E2E-TRAP-BODY", "description": "secret body E2E-TRAP-BODY",
		"status":       map[string]any{"status": statusName, "color": "#d3d3d3", "type": "custom", "orderindex": 1},
		"date_created": strconv.FormatInt(created, 10), "date_updated": strconv.FormatInt(updated, 10), "archived": false,
		"creator":   map[string]any{"id": 1, "username": "Ada Lovelace", "email": "ada@private.example"},
		"assignees": []any{map[string]any{"id": 2, "username": "Grace Hopper", "email": "grace@private.example"}},
		"list":      map[string]any{"id": listID, "name": "Incidents"},
		"custom_fields": []any{
			map[string]any{"id": "f-sev", "name": "Severity", "type": "drop_down", "value": 1},
			map[string]any{"id": "f-email", "name": "Reporter email", "type": "email", "value": "trap@private.example"},
			map[string]any{"id": "f-notes", "name": "Root cause", "type": "text", "value": "Disk full"},
			map[string]any{"id": "f-owner", "name": "Owner", "type": "users", "value": []any{map[string]any{"id": 2, "email": "grace@private.example"}}},
			map[string]any{"id": "f-other", "name": "Unasked", "type": "text", "value": "E2E-TRAP-UNASKED"},
		},
	}
	f.taskOrder[listID] = append(f.taskOrder[listID], id)
}

// spaceOf names the space and folder of a folder or list.
func (f *fake) spaceOf(kind, id string) (space, folder string) {
	for sp, fs := range f.folders {
		for _, fo := range fs {
			if kind == "folder" && fo["id"] == id {
				parent, _ := fo["parent_folder"].(string)
				return sp, parent
			}
			for _, l := range f.folderLists[fo["id"].(string)] {
				if kind == "list" && l["id"] == id {
					return sp, fo["id"].(string)
				}
			}
		}
	}
	for sp, ls := range f.folderless {
		for _, l := range ls {
			if kind == "list" && l["id"] == id {
				return sp, ""
			}
		}
	}
	return "", ""
}

func (f *fake) parentPrivate(kind, id string) bool {
	sp, folder := f.spaceOf(kind, id)
	for _, s := range f.spaces["9001"] {
		if s["id"] == sp && s["private"] == true {
			return true
		}
	}
	return folder != "" && (f.private[folder] || f.parentPrivate("folder", folder))
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/api/v2", sleep: func(context.Context, time.Duration) error { return nil }}
}

func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

func (f *fake) lastBody(method, path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].Method == method && f.requests[i].Path == path {
			return f.requests[i].Body
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v2")
	rec := recorded{Method: r.Method, Path: path, Query: map[string]string{}, Auth: r.Header.Get("Authorization")}
	for k := range r.URL.Query() {
		rec.Query[k] = r.URL.Query().Get(k)
	}
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &rec.Body)
	}
	f.requests = append(f.requests, rec)

	if rec.Auth != testToken && rec.Auth != "Bearer oauth-token" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"err": "Token invalid", "ECODE": "OAUTH_025"})
		return
	}
	acl := strings.HasSuffix(path, "/acls") && f.limitedACLs > 0
	if acl {
		f.limitedACLs--
	}
	if f.limited > 0 || acl {
		if !acl {
			f.limited--
		}
		w.Header().Set("X-RateLimit-Limit", "100")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", f.resetAt)
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"err": "Rate limit reached", "ECODE": "APP_002"})
		return
	}
	if code, ok := f.fail[path]; ok {
		writeJSON(w, code, map[string]any{"err": "Team not authorized", "ECODE": "OAUTH_027"})
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	archived := r.URL.Query().Get("archived") == "true"
	switch {
	case r.Method == http.MethodGet && len(parts) == 7 && parts[1] == "v3" && parts[2] == "workspaces" && parts[6] == "acls":
		id := parts[5]
		if f.untold[id] {
			writeJSON(w, 404, map[string]any{"status": 404, "message": "Not found"})
			return
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"id": id, "object_type": parts[4], "workspace_id": parts[3], "creator": "1", "private": f.private[id], "parent_private": f.parentPrivate(parts[4], id), "links": map[string]any{"entries": "https://api.clickup.com/entries"}}})
	case r.Method == http.MethodGet && path == "/team":
		writeJSON(w, 200, map[string]any{"teams": f.teams})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "team" && parts[2] == "space":
		if archived {
			writeJSON(w, 200, map[string]any{"spaces": orEmpty(f.archivedSpaces[parts[1]])})
			return
		}
		writeJSON(w, 200, map[string]any{"spaces": orEmpty(f.spaces[parts[1]])})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "space" && parts[2] == "folder":
		if archived {
			writeJSON(w, 200, map[string]any{"folders": []any{}})
			return
		}
		writeJSON(w, 200, map[string]any{"folders": orEmpty(f.folders[parts[1]])})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "space" && parts[2] == "list":
		if archived {
			writeJSON(w, 200, map[string]any{"lists": []any{}})
			return
		}
		writeJSON(w, 200, map[string]any{"lists": orEmpty(f.folderless[parts[1]])})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "folder" && parts[2] == "list":
		if archived {
			writeJSON(w, 200, map[string]any{"lists": []any{}})
			return
		}
		writeJSON(w, 200, map[string]any{"lists": orEmpty(f.folderLists[parts[1]])})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "list" && parts[2] == "field":
		writeJSON(w, 200, map[string]any{"fields": orEmpty(f.fields[parts[1]])})
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "list":
		l, ok := f.listDetail[parts[1]]
		if !ok {
			writeJSON(w, 404, map[string]any{"err": "List not found", "ECODE": "SUBCAT_016"})
			return
		}
		writeJSON(w, 200, l)
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "list" && parts[2] == "task":
		var out []any
		gt, _ := strconv.ParseInt(r.URL.Query().Get("date_updated_gt"), 10, 64)
		for _, id := range f.taskOrder[parts[1]] {
			t, ok := f.tasks[id]
			if !ok {
				continue
			}
			u, _ := strconv.ParseInt(t["date_updated"].(string), 10, 64)
			if u > gt {
				out = append(out, t)
			}
		}
		writeJSON(w, 200, map[string]any{"tasks": orEmpty(out), "last_page": true})
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "list" && parts[2] == "task":
		id := fmt.Sprintf("new%d", f.nextTask)
		f.nextTask++
		statusName, _ := rec.Body["status"].(string)
		if statusName == "" {
			statusName = "to do"
		}
		name, _ := rec.Body["name"].(string)
		f.addTask(parts[1], id, name, statusName, f.clockMillis, f.clockMillis)
		t := f.tasks[id]
		t["url"] = "https://app.clickup.com/t/" + id
		writeJSON(w, 200, t)
	case len(parts) == 2 && parts[0] == "task":
		t, ok := f.tasks[parts[1]]
		if !ok {
			writeJSON(w, 404, map[string]any{"err": "Task not found", "ECODE": "ITEM_013"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, t)
		case http.MethodPut:
			if s, ok := rec.Body["status"].(string); ok {
				t["status"] = map[string]any{"status": s}
				f.clockMillis += 1000
				t["date_updated"] = strconv.FormatInt(f.clockMillis, 10)
			}
			writeJSON(w, 200, t)
		case http.MethodDelete:
			delete(f.tasks, parts[1])
			w.WriteHeader(200)
			_, _ = w.Write([]byte("{}"))
		}
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "task" && parts[2] == "comment":
		f.comments = append(f.comments, rec.Body)
		writeJSON(w, 200, map[string]any{"id": 458, "hist_id": "26508", "date": 1568036964079})
	default:
		writeJSON(w, 404, map[string]any{"err": "Route not found", "ECODE": "APP_001"})
	}
}

func orEmpty[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func codeOf(err error) string {
	return status.Code(err).String()
}

func discover(t *testing.T, f *fake, config pluginsdk.RawConfig) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := f.source().Discover(context.Background(), config)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	return res
}
