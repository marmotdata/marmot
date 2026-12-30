package asana

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testToken = "asana-test-token"

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Agent  string
	Body   map[string]any
}

// fake is an Asana REST API 1.0 fake, shaped after Asana's published OpenAPI description (github.com/Asana/openapi, defs/asana_oas.yaml): every answer under "data", lists paged with limit and an opaque offset from next_page, compact objects as {gid, resource_type, name}, errors as {"errors": [{"message"}]} and /events answering 412 with a fresh sync token.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// pages splits each list into pages of this size, to exercise pagination; 0 serves one page.
	pages int
	// fail answers this path with the status.
	fail map[string]int

	workspaces   []map[string]any
	teams        map[string][]map[string]any
	projects     map[string]map[string]any
	teamProjects map[string][]string
	wsProjects   map[string][]string
	sections     map[string][]map[string]any
	portfolios   map[string][]map[string]any
	items        map[string][]map[string]any
	customFields map[string][]map[string]any
	// members holds the teams each project is shared with.
	members       map[string][]string
	goals         []map[string]any
	relationships map[string][]map[string]any
	tasks         map[string]map[string]any
	projectTasks  map[string][]string
	statusUpdates map[string]map[string]any
	// events holds the event pages each project serves after its first sync, in order.
	events  map[string][]map[string]any
	syncs   int
	nextGID int
	clock   int
}

func ref(gid, typ, name string) map[string]any {
	return map[string]any{"gid": gid, "resource_type": typ, "name": name}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, nextGID: 9000, events: map[string][]map[string]any{}}
	ada := ref("1100", "user", "Ada Lovelace")
	grace := ref("1101", "user", "Grace Hopper")
	dataTeam := ref("2001", "team", "Data Platform")
	f.workspaces = []map[string]any{
		{"gid": "1001", "resource_type": "workspace", "name": "Acme", "is_organization": true},
		{"gid": "1002", "resource_type": "workspace", "name": "Side projects", "is_organization": false},
	}
	f.teams = map[string][]map[string]any{"1001": {
		{"gid": "2001", "visibility": "public", "resource_type": "team", "name": "Data Platform", "description": "Owns the warehouse", "permalink_url": "https://app.asana.com/0/team/2001"},
		{"gid": "2002", "visibility": "public", "resource_type": "team", "name": "Marketing", "description": "", "permalink_url": "https://app.asana.com/0/team/2002"},
	}}
	cfPriority := map[string]any{"gid": "6001", "resource_type": "custom_field", "name": "Priority", "privacy_setting": "public_with_guests", "resource_subtype": "enum", "description": "How urgent"}
	cfEstimate := map[string]any{"gid": "6002", "resource_type": "custom_field", "name": "Estimate", "privacy_setting": "public_with_guests", "resource_subtype": "number", "description": ""}
	f.projects = map[string]map[string]any{
		"3001": {
			"gid": "3001", "workspace": ref("1001", "workspace", "Acme"), "privacy_setting": "public_to_workspace", "resource_type": "project", "name": "Warehouse migration", "notes": "Move the warehouse to the new cluster.\nSee the runbook.",
			"archived": false, "permalink_url": "https://app.asana.com/0/3001/list", "created_at": "2026-01-05T10:00:00.000Z", "modified_at": "2026-12-19T10:00:00.000Z",
			"start_on": "2026-01-10", "due_on": "2027-03-31", "owner": ada, "team": dataTeam,
			"current_status_update": map[string]any{"gid": "7001", "resource_type": "status_update", "resource_subtype": "project_status_update", "title": "Week 50: on track"},
			"created_from_template": ref("5001", "project_template", "Migration template"),
			"custom_field_settings": []any{
				map[string]any{"gid": "8001", "resource_type": "custom_field_setting", "is_important": true, "custom_field": cfPriority},
				map[string]any{"gid": "8002", "resource_type": "custom_field_setting", "is_important": false, "custom_field": cfEstimate},
			},
		},
		"3002": {
			"gid": "3002", "workspace": ref("1001", "workspace", "Acme"), "privacy_setting": "public_to_workspace", "resource_type": "project", "name": "Campaign Q1", "notes": "", "archived": false,
			"permalink_url": "https://app.asana.com/0/3002/list", "created_at": "2026-02-01T10:00:00.000Z", "modified_at": "2026-12-01T10:00:00.000Z",
			"start_on": nil, "due_on": nil, "owner": nil, "team": ref("2002", "team", "Marketing"),
			"current_status_update": nil, "created_from_template": nil, "custom_field_settings": []any{},
		},
		"3003": {
			"gid": "3003", "workspace": ref("1001", "workspace", "Acme"), "privacy_setting": "public_to_workspace", "resource_type": "project", "name": "Old pipeline", "notes": "", "archived": true,
			"permalink_url": "https://app.asana.com/0/3003/list", "created_at": "2024-02-01T10:00:00.000Z", "modified_at": "2025-01-01T10:00:00.000Z",
			"owner": grace, "team": dataTeam, "current_status_update": nil, "created_from_template": nil, "custom_field_settings": []any{},
		},
		"3004": {
			"gid": "3004", "workspace": ref("1002", "workspace", "Side projects"), "privacy_setting": "public_to_workspace", "resource_type": "project", "name": "Garden", "notes": "", "archived": false,
			"permalink_url": "https://app.asana.com/0/3004/list", "created_at": "2025-02-01T10:00:00.000Z", "modified_at": "2025-03-01T10:00:00.000Z",
			"owner": grace, "team": nil, "current_status_update": nil, "created_from_template": nil, "custom_field_settings": []any{},
		},
	}
	f.teamProjects = map[string][]string{"2001": {"3001", "3003"}, "2002": {"3002"}}
	f.wsProjects = map[string][]string{"1002": {"3004"}}
	f.sections = map[string][]map[string]any{
		"3001": {
			{"gid": "4001", "resource_type": "section", "name": "To do", "created_at": "2026-01-05T10:00:00.000Z", "project": ref("3001", "project", "Warehouse migration")},
			{"gid": "4002", "resource_type": "section", "name": "Done", "created_at": "2026-01-05T10:00:01.000Z", "project": ref("3001", "project", "Warehouse migration")},
		},
		"3002": {{"gid": "4003", "resource_type": "section", "name": "Untitled section", "created_at": "2026-02-01T10:00:00.000Z", "project": ref("3002", "project", "Campaign Q1")}},
		"3004": {},
	}
	f.portfolios = map[string][]map[string]any{"1001": {
		{
			"gid": "5101", "resource_type": "portfolio", "name": "Data roadmap", "privacy_setting": "public_to_domain", "permalink_url": "https://app.asana.com/0/portfolio/5101/list", "created_at": "2026-01-02T10:00:00.000Z",
			"owner": ada, "current_status_update": map[string]any{"gid": "7101", "resource_type": "status_update", "title": "Roadmap review"},
		},
		{"gid": "5102", "resource_type": "portfolio", "name": "Infrastructure", "privacy_setting": "public_to_domain", "permalink_url": "https://app.asana.com/0/portfolio/5102/list", "created_at": "2026-01-03T10:00:00.000Z", "owner": nil, "current_status_update": nil},
	}}
	f.items = map[string][]map[string]any{
		"5101": {ref("3001", "project", "Warehouse migration"), ref("3002", "project", "Campaign Q1"), ref("5102", "portfolio", "Infrastructure"), ref("3999", "project", "Hidden project")},
		"5102": {},
	}
	f.customFields = map[string][]map[string]any{
		"1001": {
			{
				"gid": "6001", "resource_type": "custom_field", "name": "Priority", "privacy_setting": "public_with_guests", "description": "How urgent", "resource_subtype": "enum", "type": "enum",
				"is_formula_field": false, "is_global_to_workspace": true, "created_by": ada,
				"enum_options": []any{
					map[string]any{"gid": "6101", "resource_type": "enum_option", "name": "High", "enabled": true, "color": "red"},
					map[string]any{"gid": "6102", "resource_type": "enum_option", "name": "Low", "enabled": true, "color": "green"},
					map[string]any{"gid": "6103", "resource_type": "enum_option", "name": "Retired", "enabled": false, "color": "none"},
				},
			},
			{"gid": "6002", "resource_type": "custom_field", "name": "Estimate", "privacy_setting": "public_with_guests", "description": "", "resource_subtype": "number", "type": "number", "is_formula_field": false, "is_global_to_workspace": false, "precision": 1},
		},
		"1002": {},
	}
	f.goals = []map[string]any{
		{
			"gid": "7201", "resource_type": "goal", "name": "Reliable data", "privacy_setting": "public_to_workspace", "notes": "Every dashboard on fresh data.", "is_workspace_level": true,
			"start_on": "2026-10-01", "due_on": "2026-12-31", "owner": grace, "team": nil, "workspace": ref("1001", "workspace", "Acme"),
			"time_period": map[string]any{"gid": "7301", "resource_type": "time_period", "display_name": "Q4 FY26", "period": "Q4", "start_on": "2026-10-01", "end_on": "2026-12-31"},
			"status":      "green",
		},
		{
			"gid": "7202", "resource_type": "goal", "name": "Migrate the warehouse", "privacy_setting": "public_to_workspace", "notes": "", "is_workspace_level": false,
			"start_on": nil, "due_on": "2027-03-31", "owner": ada, "team": dataTeam, "workspace": ref("1001", "workspace", "Acme"), "time_period": nil, "status": "yellow",
		},
	}
	f.relationships = map[string][]map[string]any{
		"7201": {
			{"gid": "7401", "resource_type": "goal_relationship", "resource_subtype": "subgoal", "supporting_resource": ref("7202", "goal", "Migrate the warehouse"), "contribution_weight": 1},
			{"gid": "7402", "resource_type": "goal_relationship", "resource_subtype": "supporting_work", "supporting_resource": ref("5101", "portfolio", "Data roadmap"), "contribution_weight": 0.5},
		},
		"7202": {
			{"gid": "7403", "resource_type": "goal_relationship", "resource_subtype": "supporting_work", "supporting_resource": ref("3001", "project", "Warehouse migration"), "contribution_weight": 1},
			{"gid": "7404", "resource_type": "goal_relationship", "resource_subtype": "supporting_work", "supporting_resource": ref("9901", "task", "Sign off"), "contribution_weight": 0},
		},
	}
	member := func(project, projectName, section, sectionName string) map[string]any {
		return map[string]any{"project": ref(project, "project", projectName), "section": ref(section, "section", sectionName)}
	}
	f.tasks = map[string]map[string]any{
		"9001": {
			"gid": "9001", "resource_type": "task", "name": "Move the orders table", "notes": "Copy orders, then switch readers.", "completed": false,
			"resource_subtype": "default_task", "due_on": "2027-01-15", "permalink_url": "https://app.asana.com/0/3001/9001",
			"created_at": "2026-11-01T10:00:00.000Z", "modified_at": "2026-12-18T10:00:00.000Z", "assignee": ada,
			"tags":        []any{ref("9501", "tag", "blocked")},
			"memberships": []any{member("3001", "Warehouse migration", "4001", "To do")},
		},
		"9002": {
			"gid": "9002", "resource_type": "task", "name": "Set up dbt", "notes": "", "completed": true,
			"resource_subtype": "milestone", "due_on": nil, "permalink_url": "https://app.asana.com/0/3001/9002",
			"created_at": "2026-10-01T10:00:00.000Z", "modified_at": "2026-11-18T10:00:00.000Z", "assignee": nil, "tags": []any{},
			"memberships": []any{member("3001", "Warehouse migration", "4002", "Done")},
		},
		"9003": {
			"gid": "9003", "resource_type": "task", "name": "Write launch copy", "notes": "", "completed": false,
			"resource_subtype": "default_task", "due_on": nil, "permalink_url": "https://app.asana.com/0/3002/9003",
			"created_at": "2026-11-01T10:00:00.000Z", "modified_at": "2026-12-01T10:00:00.000Z", "assignee": grace, "tags": []any{},
			"memberships": []any{member("3002", "Campaign Q1", "4003", "Untitled section")},
		},
	}
	f.projectTasks = map[string][]string{"3001": {"9001", "9002"}, "3002": {"9003"}, "3004": {}}
	f.statusUpdates = map[string]map[string]any{
		"7001": {"gid": "7001", "resource_type": "status_update", "title": "Week 50: on track", "status_type": "on_track", "created_at": "2026-12-15T10:00:00.000Z"},
	}

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// reqs returns the recorded requests with this method whose path starts with prefix.
func (f *fake) reqs(method, prefix string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.Method == method && strings.HasPrefix(r.Path, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func (f *fake) tick() string {
	f.clock++
	return fmt.Sprintf("2026-12-20T10:%02d:00.000Z", f.clock)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), Agent: r.Header.Get("User-Agent")}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				f.t.Errorf("request body is not JSON: %s", raw)
			}
			rec.Body = body
		}
	}
	f.requests = append(f.requests, rec)

	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeErr(w, http.StatusUnauthorized, "Not Authorized")
		return
	}
	if code, ok := f.fail[r.URL.Path]; ok {
		writeErr(w, code, "failure for the test")
		return
	}
	q := r.URL.Query()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	get := r.Method == http.MethodGet

	switch {
	case get && r.URL.Path == "/workspaces":
		f.list(w, r, f.workspaces)
	case get && len(parts) == 3 && parts[0] == "workspaces" && parts[2] == "teams":
		f.list(w, r, f.teams[parts[1]])
	case get && len(parts) == 3 && parts[0] == "teams" && parts[2] == "projects":
		f.list(w, r, f.projectList(f.teamProjects[parts[1]], q.Get("archived")))
	case get && r.URL.Path == "/projects":
		f.list(w, r, f.projectList(f.wsProjects[q.Get("workspace")], q.Get("archived")))
	case get && r.URL.Path == "/memberships":
		var out []map[string]any
		for _, m := range f.members[q.Get("parent")] {
			if q.Get("member") == m {
				out = append(out, map[string]any{"gid": "9" + m, "resource_type": "membership", "resource_subtype": "project_membership", "member": map[string]any{"gid": m, "resource_type": "team"}})
			}
		}
		f.list(w, r, out)
	case get && len(parts) == 2 && parts[0] == "teams":
		for _, teams := range f.teams {
			for _, t := range teams {
				if t["gid"] == parts[1] {
					writeData(w, t)
					return
				}
			}
		}
		writeErr(w, http.StatusNotFound, "team: Unknown object: "+parts[1])
	case get && len(parts) == 2 && parts[0] == "projects":
		p, ok := f.projects[parts[1]]
		if !ok {
			writeErr(w, http.StatusNotFound, "project: Unknown object: "+parts[1])
			return
		}
		writeData(w, p)
	case get && len(parts) == 3 && parts[0] == "projects" && parts[2] == "sections":
		f.list(w, r, f.sections[parts[1]])
	case get && len(parts) == 3 && parts[0] == "projects" && parts[2] == "tasks":
		f.list(w, r, f.taskList(f.projectTasks[parts[1]], q.Get("completed_since")))
	case get && r.URL.Path == "/portfolios":
		if q.Get("workspace") == "" {
			writeErr(w, http.StatusBadRequest, "workspace: Missing input")
			return
		}
		f.list(w, r, f.portfolios[q.Get("workspace")])
	case get && len(parts) == 3 && parts[0] == "portfolios" && parts[2] == "items":
		f.list(w, r, f.items[parts[1]])
	case get && len(parts) == 3 && parts[0] == "workspaces" && parts[2] == "custom_fields":
		f.list(w, r, f.customFields[parts[1]])
	case get && r.URL.Path == "/goals":
		var out []map[string]any
		for _, g := range f.goals {
			ws := g["workspace"].(map[string]any)["gid"]
			team, _ := g["team"].(map[string]any)
			switch {
			case q.Get("team") != "" && team != nil && team["gid"] == q.Get("team"):
				out = append(out, g)
			case q.Get("workspace") != "" && ws == q.Get("workspace"):
				out = append(out, g)
			}
		}
		f.list(w, r, out)
	case get && r.URL.Path == "/goal_relationships":
		if q.Get("supported_goal") == "" {
			writeErr(w, http.StatusBadRequest, "supported_goal: Missing input")
			return
		}
		f.list(w, r, f.relationships[q.Get("supported_goal")])
	case len(parts) == 2 && parts[0] == "tasks":
		f.serveTask(w, r, parts[1])
	case r.Method == http.MethodPost && r.URL.Path == "/tasks":
		f.createTask(w, rec.Body)
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "tasks" && parts[2] == "stories":
		t, ok := f.tasks[parts[1]]
		if !ok {
			writeErr(w, http.StatusNotFound, "task: Unknown object")
			return
		}
		t["modified_at"] = f.tick()
		data, _ := rec.Body["data"].(map[string]any)
		f.nextGID++
		writeData(w, map[string]any{"gid": strconv.Itoa(f.nextGID), "resource_type": "story", "resource_subtype": "comment_added", "text": data["text"]})
	case get && len(parts) == 2 && parts[0] == "sections":
		if s := f.section(parts[1]); s != nil {
			writeData(w, s)
			return
		}
		writeErr(w, http.StatusNotFound, "section: Unknown object")
	case get && len(parts) == 3 && parts[0] == "sections" && parts[2] == "tasks":
		var ids []string
		for _, id := range sortedKeys(f.tasks) {
			for _, m := range f.tasks[id]["memberships"].([]any) {
				if m.(map[string]any)["section"].(map[string]any)["gid"] == parts[1] {
					ids = append(ids, id)
				}
			}
		}
		f.list(w, r, f.taskList(ids, q.Get("completed_since")))
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "sections" && parts[2] == "addTask":
		s := f.section(parts[1])
		data, _ := rec.Body["data"].(map[string]any)
		t, ok := f.tasks[fmt.Sprint(data["task"])]
		if s == nil || !ok {
			writeErr(w, http.StatusNotFound, "Unknown object")
			return
		}
		project := s["project"].(map[string]any)
		for _, m := range t["memberships"].([]any) {
			mm := m.(map[string]any)
			if mm["project"].(map[string]any)["gid"] == project["gid"] {
				mm["section"] = ref(s["gid"].(string), "section", s["name"].(string))
			}
		}
		t["modified_at"] = f.tick()
		writeData(w, map[string]any{})
	case get && len(parts) == 2 && parts[0] == "status_updates":
		su, ok := f.statusUpdates[parts[1]]
		if !ok {
			writeErr(w, http.StatusNotFound, "status_update: Unknown object")
			return
		}
		writeData(w, su)
	case get && r.URL.Path == "/events":
		f.serveEvents(w, q.Get("resource"), q.Get("sync"))
	default:
		writeErr(w, http.StatusNotFound, "no route "+r.Method+" "+r.URL.Path)
	}
}

func (f *fake) serveTask(w http.ResponseWriter, r *http.Request, id string) {
	t, ok := f.tasks[id]
	if !ok {
		writeErr(w, http.StatusNotFound, "task: Unknown object: "+id)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeData(w, t)
	case http.MethodPut:
		body := f.requests[len(f.requests)-1].Body
		data, _ := body["data"].(map[string]any)
		if c, ok := data["completed"].(bool); ok {
			t["completed"] = c
		}
		t["modified_at"] = f.tick()
		writeData(w, t)
	case http.MethodDelete:
		delete(f.tasks, id)
		for p, ids := range f.projectTasks {
			var kept []string
			for _, x := range ids {
				if x != id {
					kept = append(kept, x)
				}
			}
			f.projectTasks[p] = kept
		}
		writeData(w, map[string]any{})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method")
	}
}

func (f *fake) createTask(w http.ResponseWriter, body map[string]any) {
	data, _ := body["data"].(map[string]any)
	f.nextGID++
	gid := strconv.Itoa(f.nextGID)
	var memberships []any
	if ms, ok := data["memberships"].([]any); ok {
		for _, m := range ms {
			mm := m.(map[string]any)
			p := fmt.Sprint(mm["project"])
			s := f.section(fmt.Sprint(mm["section"]))
			memberships = append(memberships, map[string]any{"project": ref(p, "project", fmt.Sprint(f.projects[p]["name"])), "section": ref(s["gid"].(string), "section", s["name"].(string))})
			f.projectTasks[p] = append(f.projectTasks[p], gid)
		}
	}
	if ps, ok := data["projects"].([]any); ok {
		for _, p := range ps {
			first := f.sections[fmt.Sprint(p)][0]
			memberships = append(memberships, map[string]any{"project": ref(fmt.Sprint(p), "project", fmt.Sprint(f.projects[fmt.Sprint(p)]["name"])), "section": ref(first["gid"].(string), "section", first["name"].(string))})
			f.projectTasks[fmt.Sprint(p)] = append(f.projectTasks[fmt.Sprint(p)], gid)
		}
	}
	t := map[string]any{
		"gid": gid, "resource_type": "task", "name": data["name"], "notes": data["notes"], "completed": false, "resource_subtype": "default_task",
		"permalink_url": "https://app.asana.com/0/0/" + gid, "created_at": f.tick(), "modified_at": f.tick(), "assignee": nil, "tags": []any{}, "memberships": memberships,
	}
	f.tasks[gid] = t
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": t})
}

func (f *fake) serveEvents(w http.ResponseWriter, resource, sync string) {
	if resource == "" {
		writeErr(w, http.StatusBadRequest, "resource: Missing input")
		return
	}
	if sync == "" || sync == "expired" {
		f.syncs++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPreconditionFailed)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errors": []any{map[string]any{"message": "Sync token invalid or too old. If you are attempting to keep resources in sync, you must fetch the full dataset for this query now and use the new sync token for the next sync."}},
			"sync":   fmt.Sprintf("sync-%s-%d", resource, f.syncs),
		})
		return
	}
	pages := f.events[resource]
	if len(pages) == 0 {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "sync": sync, "has_more": false})
		return
	}
	page := pages[0]
	f.events[resource] = pages[1:]
	f.syncs++
	page["sync"] = fmt.Sprintf("sync-%s-%d", resource, f.syncs)
	_ = json.NewEncoder(w).Encode(page)
}

func (f *fake) section(id string) map[string]any {
	for _, secs := range f.sections {
		for _, s := range secs {
			if s["gid"] == id {
				return s
			}
		}
	}
	return nil
}

func (f *fake) projectList(ids []string, archived string) []map[string]any {
	var out []map[string]any
	for _, id := range ids {
		p := f.projects[id]
		if archived == "false" && p["archived"] == true {
			continue
		}
		out = append(out, p)
	}
	return out
}

func (f *fake) taskList(ids []string, completedSince string) []map[string]any {
	var out []map[string]any
	for _, id := range ids {
		t, ok := f.tasks[id]
		if !ok {
			continue
		}
		if completedSince == "now" && t["completed"] == true {
			continue
		}
		out = append(out, t)
	}
	return out
}

// list serves one page of items, following Asana's limit and offset paging.
func (f *fake) list(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit < 1 || limit > 100 {
		writeErr(w, http.StatusBadRequest, "limit: Must be between 1 and 100")
		return
	}
	if f.pages > 0 && f.pages < limit {
		limit = f.pages
	}
	start := 0
	if o := q.Get("offset"); o != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(o, "eyJ0"))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "offset: Invalid offset")
			return
		}
		start = n
	}
	end := min(start+limit, len(items))
	if start > len(items) {
		start = len(items)
	}
	page := items[start:end]
	if page == nil {
		page = []map[string]any{}
	}
	var next any
	if end < len(items) {
		offset := "eyJ0" + strconv.Itoa(end)
		next = map[string]any{"offset": offset, "path": r.URL.Path + "?limit=" + strconv.Itoa(limit) + "&offset=" + offset, "uri": "https://app.asana.com/api/1.0" + r.URL.Path}
	}
	writeJSON(w, map[string]any{"data": page, "next_page": next})
}

func sortedKeys(m map[string]map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}

func writeData(w http.ResponseWriter, v any) {
	writeJSON(w, map[string]any{"data": v})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any{map[string]any{"message": msg, "help": "For more information on API status codes and how to handle them, read the docs on errors: https://developers.asana.com/docs/errors"}}})
}
