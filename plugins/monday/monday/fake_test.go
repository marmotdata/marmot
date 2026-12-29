package monday

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/status"
)

const testToken = "monday-test-token"

// recorded is one GraphQL request the fake served.
type recorded struct {
	Operation string
	Query     string
	Vars      map[string]any
	Auth      string
	Version   string
	Agent     string
}

// fake is a monday.com GraphQL API v2 fake, shaped after monday.com's published schema (https://api.monday.com/v2/get_schema?format=sdl&version=2026-10) and API reference: every answer under "data", lists paged with limit and page, column settings as JSON, errors in an "errors" list with extensions.code, and the older top-level error_code form for ComplexityException.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// failOp answers this operation with a GraphQL error.
	failOp map[string]string
	// noScope answers this operation as one the token lacks workspaces:read for.
	noScope map[string]bool
	// budget answers this many requests with a complexity error before serving them.
	budget int
	// legacyBudget sends the complexity error in the older top-level form.
	legacyBudget bool

	workspaces []map[string]any
	// unlisted are workspaces that only a board in them tells of.
	unlisted []map[string]any
	boards   []map[string]any
	items    map[string]map[string]any
	meID     string
	// activity holds each board's activity log, newest first.
	activity map[string][]map[string]any
	nextID   int
	clock    int
}

func col(id, title, typ, desc string, settings any) map[string]any {
	return map[string]any{"id": id, "title": title, "type": typ, "description": desc, "archived": false, "settings": settings}
}

func labels(names ...string) map[string]any {
	var out []any
	for i, n := range names {
		out = append(out, map[string]any{"id": i, "label": n, "color": "grass_green", "index": i, "is_done": false})
	}
	return map[string]any{"labels": out}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, failOp: map[string]string{}, meID: "7001", nextID: 9000, activity: map[string][]map[string]any{}}
	f.workspaces = []map[string]any{
		{"id": "1001", "name": "Data Platform", "kind": "open", "description": "Pipelines and datasets.", "created_at": "2025-03-01"},
		{"id": "1002", "name": "Marketing", "kind": "open", "description": nil, "created_at": "2025-04-01"},
	}
	statusSettings := labels("Working on it", "Done", "Stuck")
	statusSettings["labels"] = append(statusSettings["labels"].([]any), map[string]any{"id": 5, "label": "Old", "is_deactivated": true})
	incidents := map[string]any{
		"id": "2001", "name": "Pipeline incidents", "description": "Every pipeline incident.\nOne item per incident.", "board_kind": "public", "state": "active", "type": "board",
		"workspace_id": "1001", "board_folder_id": "3001", "item_terminology": "Incident", "url": "https://example.monday.com/boards/2001",
		"folder": map[string]any{"id": "3001", "name": "Operations"},
		"owners": []any{map[string]any{"name": "Ada Lovelace"}, nil},
		"groups": []any{
			map[string]any{"id": "resolved", "title": "Resolved", "position": "2000.5", "archived": false, "deleted": false},
			map[string]any{"id": "topics", "title": "Open", "position": "1000", "archived": false, "deleted": false},
			map[string]any{"id": "old", "title": "Old", "position": "500", "archived": true, "deleted": false},
		},
		"columns": []any{
			col("name", "Name", "name", "", map[string]any{}),
			col("status", "Status", "status", "Where the incident stands", statusSettings),
			col("person", "Owner", "people", "", map[string]any{}),
			col("email", "Reporter email", "email", "", map[string]any{}),
			col("connect_boards", "Datasets", "board_relation", "", map[string]any{"boardIds": []any{2002}, "allowMultipleItems": true}),
			col("mirror", "Dataset tier", "mirror", "", map[string]any{"relation_column": map[string]any{"connect_boards": true}, "displayed_linked_columns": []any{map[string]any{"board_id": "2002", "column_ids": []any{"tier"}}}}),
			map[string]any{"id": "notes", "title": "Notes", "type": "long_text", "description": "", "archived": true, "settings": map[string]any{}},
		},
	}
	datasets := map[string]any{
		"id": "2002", "name": "Datasets", "description": "", "board_kind": "public", "state": "active", "type": "board",
		"workspace_id": "1001", "board_folder_id": nil, "item_terminology": "Item", "url": "https://example.monday.com/boards/2002",
		"folder": nil, "owners": []any{map[string]any{"name": "Grace Hopper"}},
		"groups": []any{map[string]any{"id": "topics", "title": "Tables", "position": "1", "archived": false, "deleted": false}},
		"columns": []any{
			col("name", "Name", "name", "", map[string]any{}),
			col("tier", "Tier", "dropdown", "Service tier", labels("Gold", "Silver", "Bronze")),
			col("connect_boards", "Incidents", "board_relation", "", map[string]any{"boardIds": []any{"2001"}}),
		},
	}
	manyLabels := make([]string, 0, 52)
	for i := range 52 {
		manyLabels = append(manyLabels, "Channel "+strconv.Itoa(i+1))
	}
	calendar := map[string]any{
		"id": "2003", "name": "Campaign calendar", "description": "Launch dates", "board_kind": "public", "state": "active", "type": "board",
		"workspace_id": "1002", "board_folder_id": nil, "item_terminology": nil, "url": "https://example.monday.com/boards/2003",
		"folder": nil, "owners": []any{},
		"groups": []any{},
		"columns": []any{
			col("name", "Name", "name", "", map[string]any{}),
			col("dropdown", "Channel", "dropdown", "", labels(manyLabels...)),
			col("text", "Notes", "text", "", map[string]any{}),
			col("text0", "Notes", "text", "", map[string]any{}),
			col("connect_boards", "Elsewhere", "board_relation", "", map[string]any{"boardIds": []any{9999}}),
		},
	}
	subitems := map[string]any{"id": "2004", "name": "Subitems of Pipeline incidents", "type": "sub_items_board", "state": "active", "workspace_id": "1001", "columns": []any{}, "groups": []any{}, "owners": []any{}}
	doc := map[string]any{"id": "2005", "name": "Runbook", "type": "document", "state": "active", "workspace_id": "1001", "columns": []any{}, "groups": []any{}, "owners": []any{}}
	f.boards = []map[string]any{incidents, datasets, calendar, subitems, doc}
	f.items = map[string]map[string]any{
		"5001": {"id": "5001", "name": "Orders load failed", "state": "active", "creator_id": "7002", "updated_at": "2026-12-20T10:00:00Z", "board": "2001", "group": "topics", "status": "Working on it",
			"values": map[string]string{"status": "Working on it", "person": "Ada Lovelace", "email": "trap@private.example", "connect_boards": "orders", "mirror": "Gold"}},
		"5002": {"id": "5002", "name": "Created by Marmot", "state": "active", "creator_id": "7001", "updated_at": "2026-12-20T11:00:00Z", "board": "2001", "group": "resolved", "status": "",
			"values": map[string]string{}},
		"5003": {"id": "5003", "name": "Spring launch", "state": "active", "creator_id": "7001", "updated_at": "2026-12-20T11:00:00Z", "board": "2003", "group": "topics", "status": "", "values": map[string]string{}},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/v2", sleep: func(context.Context, time.Duration) error { return nil }}
}

func (f *fake) board(id string) map[string]any {
	for _, b := range f.boards {
		if b["id"] == id {
			return b
		}
	}
	return nil
}

// withWorkspace returns a board with the workspace it is in, which a query can ask a board for.
func (f *fake) withWorkspace(b map[string]any) map[string]any {
	out := maps.Clone(b)
	out["workspace"] = nil
	for _, w := range append(slices.Clone(f.workspaces), f.unlisted...) {
		if w["id"] == b["workspace_id"] {
			out["workspace"] = w
		}
	}
	return out
}

func (f *fake) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Operation)
	}
	return out
}

func (f *fake) last(op string) *recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].Operation == op {
			r := f.requests[i]
			return &r
		}
	}
	return nil
}

var opPattern = regexp.MustCompile(`^(?:query|mutation) (\w+)`)

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v2" || json.Unmarshal(raw, &body) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	m := opPattern.FindStringSubmatch(body.Query)
	op := ""
	if m != nil {
		op = m[1]
	}
	f.requests = append(f.requests, recorded{Operation: op, Query: body.Query, Vars: body.Variables, Auth: r.Header.Get("Authorization"), Version: r.Header.Get("API-Version"), Agent: r.Header.Get("User-Agent")})
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != testToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"message":"Not Authenticated","extensions":{"code":"UNAUTHORIZED","status_code":401}}]}`))
		return
	}
	if f.budget > 0 {
		f.budget--
		if f.legacyBudget {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error_code":"ComplexityException","status_code":429,"error_message":"Complexity budget exhausted, query cost 30001 budget remaining 18 out of 1000000 reset in 12 seconds"}`))
			return
		}
		_, _ = w.Write([]byte(`{"errors":[{"message":"Complexity budget exhausted","extensions":{"code":"COMPLEXITY_BUDGET_EXHAUSTED","retry_in_seconds":7,"status_code":429}}],"account_id":1}`))
		return
	}
	if f.noScope[op] {
		_, _ = w.Write([]byte(`{"errors":[{"message":"Unauthorized field or type","path":["boards",0,"workspace"],"extensions":{"code":"missingRequiredPermissions","service":"workspaces","requiredScopes":["workspaces:read"]}}],"data":null}`))
		return
	}
	if msg, ok := f.failOp[op]; ok {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]any{"message": msg, "extensions": map[string]any{"code": "USER_UNAUTHORIZED"}}}, "account_id": 1})
		return
	}
	data, err := f.answer(op, body.Variables)
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]any{"message": err.Error()}}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "account_id": 1})
}

func strs(v any) []string {
	var out []string
	if list, ok := v.([]any); ok {
		for _, x := range list {
			out = append(out, fmt.Sprint(x))
		}
	}
	return out
}

func pageOf[T any](list []T, page, size int) []T {
	start := (page - 1) * size
	if start >= len(list) {
		return []T{}
	}
	return list[start:min(start+size, len(list))]
}

func (f *fake) answer(op string, vars map[string]any) (any, error) {
	page := 1
	if p, ok := vars["page"].(float64); ok {
		page = int(p)
	}
	switch op {
	case "MarmotWorkspaces", "MarmotWorkspacesByID":
		list := f.workspaces
		if ids := strs(vars["ids"]); ids != nil {
			list = nil
			for _, w := range f.workspaces {
				if slices.Contains(ids, w["id"].(string)) {
					list = append(list, w)
				}
			}
		}
		return map[string]any{"workspaces": pageOf(list, page, workspacePageSize)}, nil
	case "MarmotBoards", "MarmotBoardsIn":
		list := f.boards
		if ids := strs(vars["workspaceIds"]); ids != nil {
			list = nil
			for _, b := range f.boards {
				if slices.Contains(ids, b["workspace_id"].(string)) {
					list = append(list, b)
				}
			}
		}
		withWorkspaces := make([]map[string]any, len(list))
		for i, b := range list {
			withWorkspaces[i] = f.withWorkspace(b)
		}
		return map[string]any{"boards": pageOf(withWorkspaces, page, boardPageSize)}, nil
	case "MarmotPreviewColumns", "MarmotToolBoard", "MarmotLinkedBoards":
		var out []any
		for _, id := range append(strs(vars["board"]), strs(vars["ids"])...) {
			if b := f.board(id); b != nil {
				out = append(out, f.withWorkspace(b))
			}
		}
		return map[string]any{"boards": out}, nil
	case "MarmotPreviewItems", "MarmotPreviewNames":
		boardID := strs(vars["board"])[0]
		cols := strs(vars["columns"])
		var items []any
		for _, id := range []string{"5001", "5002", "5003"} {
			it := f.items[id]
			if it["board"] != boardID {
				continue
			}
			var values []any
			for _, c := range cols {
				text := it["values"].(map[string]string)[c]
				values = append(values, map[string]any{"id": c, "text": text})
			}
			items = append(items, map[string]any{"id": id, "name": it["name"], "column_values": values})
		}
		return map[string]any{"boards": []any{map[string]any{"items_page": map[string]any{"cursor": nil, "items": items}}}}, nil
	case "MarmotToolItem", "MarmotToolStatus":
		var out []any
		for _, id := range strs(vars["ids"]) {
			it, ok := f.items[id]
			if !ok {
				continue
			}
			b := f.board(it["board"].(string))
			entry := map[string]any{
				"id": it["id"], "name": it["name"], "state": it["state"], "creator_id": it["creator_id"], "updated_at": it["updated_at"],
				"board": f.withWorkspace(map[string]any{"id": b["id"], "name": b["name"], "state": b["state"], "board_kind": b["board_kind"], "workspace_id": b["workspace_id"]}),
				"group": map[string]any{"id": it["group"], "title": "Group"},
			}
			if op == "MarmotToolStatus" {
				want := strs(vars["columns"])
				var cols []any
				for _, c := range b["columns"].([]any) {
					if slices.Contains(want, c.(map[string]any)["id"].(string)) {
						cols = append(cols, c)
					}
				}
				entry["board"].(map[string]any)["columns"] = cols
				label := it["status"].(string)
				entry["column_values"] = []any{map[string]any{"id": want[0], "type": "status", "text": label, "label": label}}
			}
			out = append(out, entry)
		}
		return map[string]any{"items": out}, nil
	case "MarmotMe":
		return map[string]any{"me": map[string]any{"id": f.meID}}, nil
	case "MarmotCreateItem":
		f.nextID++
		id := strconv.Itoa(f.nextID)
		f.items[id] = map[string]any{"id": id, "name": vars["name"], "state": "active", "creator_id": f.meID, "updated_at": "2026-12-21T09:00:00Z", "board": vars["board"], "group": "topics", "status": "", "values": map[string]string{}}
		return map[string]any{"create_item": map[string]any{"id": id, "name": vars["name"], "url": "https://example.monday.com/boards/" + fmt.Sprint(vars["board"]) + "/pulses/" + id, "group": map[string]any{"id": "topics"}}}, nil
	case "MarmotArchiveItem":
		it := f.items[fmt.Sprint(vars["item"])]
		it["state"] = "archived"
		return map[string]any{"archive_item": map[string]any{"id": it["id"], "state": "archived"}}, nil
	case "MarmotChangeStatus":
		it := f.items[fmt.Sprint(vars["item"])]
		if v, ok := vars["value"].(string); ok {
			it["status"] = v
		} else {
			it["status"] = ""
		}
		f.clock++
		it["updated_at"] = fmt.Sprintf("2026-12-21T09:00:%02dZ", f.clock)
		return map[string]any{"change_simple_column_value": map[string]any{"id": it["id"]}}, nil
	case "MarmotAddUpdate":
		return map[string]any{"create_update": map[string]any{"id": "8001"}}, nil
	case "MarmotActivity":
		boardID := strs(vars["board"])[0]
		if f.board(boardID) == nil {
			return map[string]any{"boards": []any{}}, nil
		}
		logs := pageOf(f.activity[boardID], page, activityPageSize)
		return map[string]any{"boards": []any{map[string]any{"id": boardID, "activity_logs": logs}}}, nil
	}
	return nil, fmt.Errorf("the fake has no operation %q", op)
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
