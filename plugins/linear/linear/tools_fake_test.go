package linear

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// workspace is an in-memory Linear workspace the tools fake serves. Its shapes follow Linear's published GraphQL schema: https://github.com/linear/linear/blob/master/packages/sdk/src/schema.graphql
type workspace struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	clock     int
	ops       []string
	agents    []string
	vars      []map[string]any
	issues    []*fakeIssue
	relations []fakeRelation
	comments  []map[string]any
	// watch is what WatchIssues and WatchIssueStates return.
	watch []map[string]any
	// errNext answers the next request with this GraphQL error code.
	errNext string
	// visibility holds the teams that are not public, by key.
	visibility map[string]any
	// paged makes a search cut its answer at what was asked for, with a cursor to the rest.
	paged bool
	// filters makes a search leave out what its conditions on the team leave out.
	filters bool
}

type fakeIssue struct {
	ID, Identifier, Title, Description, Team, State, Assignee, Project string
	Priority                                                           int
	Labels                                                             []string
	UpdatedAt                                                          string
	Deleted                                                            bool
	Comments                                                           []map[string]any
}

type fakeRelation struct{ ID, From, To, Type string }

var (
	fakeTeams  = map[string]map[string]any{"ENG": {"id": "t-eng", "key": "ENG", "name": "Engineering", "visibility": "public"}, "OPS": {"id": "t-ops", "key": "OPS", "name": "Operations", "visibility": "public"}}
	fakeStates = map[string][]map[string]any{
		"t-eng": {{"id": "s-todo", "name": "Todo", "type": "unstarted"}, {"id": "s-doing", "name": "In Progress", "type": "started"}, {"id": "s-done", "name": "Done", "type": "completed"}},
	}
	fakeLabels = []map[string]any{
		{"id": "l-bug", "name": "Bug", "team": map[string]any{"id": "t-eng"}},
		{"id": "l-bug-ops", "name": "Bug", "team": map[string]any{"id": "t-ops"}},
		{"id": "l-infra", "name": "infra", "team": nil},
	}
	fakeUsers = []map[string]any{
		{"id": "0000000a-0000-4000-8000-000000000001", "name": "Alice Smith", "displayName": "alice", "active": true},
		{"id": "0000000b-0000-4000-8000-000000000002", "name": "Bob Jones", "displayName": "bob", "active": false},
	}
	projectID = "00000000-0000-4000-8000-0000000000f1"
)

func newWorkspace(t *testing.T) *workspace {
	w := &workspace{t: t, clock: 1}
	w.issues = []*fakeIssue{
		{ID: "i-1", Identifier: "ENG-1", Title: "Flaky deploys", Description: "Deploys fail", Team: "ENG", State: "s-todo", Priority: 2, Labels: []string{"l-bug"}, UpdatedAt: w.stamp(),
			Comments: []map[string]any{
				{"id": "c-1", "body": "first", "createdAt": "2026-12-01T00:00:00.000Z", "user": map[string]any{"id": "u", "name": "Alice Smith", "displayName": "alice"}},
				{"id": "c-2", "body": "second", "createdAt": "2026-12-02T00:00:00.000Z", "user": nil},
			}},
		{ID: "i-2", Identifier: "ENG-2", Title: "Write runbook", Team: "ENG", State: "s-doing", Assignee: "0000000a-0000-4000-8000-000000000001", UpdatedAt: w.stamp()},
		{ID: "i-3", Identifier: "OPS-1", Title: "Rotate keys", Team: "OPS", State: "s-todo", UpdatedAt: w.stamp()},
	}
	w.srv = httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(w.srv.Close)
	return w
}

func (w *workspace) stamp() string {
	w.clock++
	return time.Date(2026, 12, 1, 0, 0, w.clock, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
}

func (w *workspace) find(id string) *fakeIssue {
	for _, is := range w.issues {
		if !is.Deleted && (is.ID == id || strings.EqualFold(is.Identifier, id)) {
			return is
		}
	}
	return nil
}

// mutations counts the mutations the fake received.
func (w *workspace) mutations() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, op := range w.ops {
		if strings.HasPrefix(op, "mutation ") {
			n++
		}
	}
	return n
}

// team is a team as an issue names it.
func (w *workspace) team(key string) map[string]any {
	t := fakeTeams[key]
	visibility := t["visibility"]
	if v, ok := w.visibility[key]; ok {
		visibility = v
	}
	return map[string]any{"id": t["id"], "key": t["key"], "visibility": visibility}
}

func (w *workspace) issueJSON(is *fakeIssue, comments int) map[string]any {
	var state map[string]any
	for _, s := range fakeStates["t-eng"] {
		if s["id"] == is.State {
			state = s
		}
	}
	if state == nil {
		state = map[string]any{"id": is.State, "name": "Todo", "type": "unstarted"}
	}
	var labels []any
	for _, id := range is.Labels {
		for _, l := range fakeLabels {
			if l["id"] == id {
				labels = append(labels, map[string]any{"id": id, "name": l["name"]})
			}
		}
	}
	var rels []any
	for _, r := range w.relations {
		if r.From == is.ID {
			to := w.find(r.To)
			rels = append(rels, map[string]any{"id": r.ID, "type": r.Type, "relatedIssue": map[string]any{"id": to.ID, "identifier": to.Identifier, "team": w.team(to.Team)}})
		}
	}
	var assignee any
	for _, u := range fakeUsers {
		if u["id"] == is.Assignee {
			assignee = u
		}
	}
	var project any
	if is.Project != "" {
		project = map[string]any{"id": is.Project, "name": "Platform"}
	}
	out := map[string]any{
		"id": is.ID, "identifier": is.Identifier, "title": is.Title, "description": is.Description,
		"url": "https://linear.app/acme/issue/" + is.Identifier, "priority": is.Priority,
		"createdAt": "2026-11-01T00:00:00.000Z", "updatedAt": is.UpdatedAt,
		"team": w.team(is.Team), "state": state, "assignee": assignee, "project": project,
		"labels": map[string]any{"nodes": labels}, "relations": map[string]any{"nodes": rels},
	}
	if comments > 0 {
		c := is.Comments
		if len(c) > comments {
			c = c[:comments]
		}
		out["comments"] = map[string]any{"nodes": c}
	}
	return out
}

var operation = regexp.MustCompile(`^(query|mutation) (\w+)`)

func (w *workspace) serve(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	require.NoError(w.t, json.NewDecoder(r.Body).Decode(&req))
	w.mu.Lock()
	defer w.mu.Unlock()
	m := operation.FindStringSubmatch(req.Query)
	require.NotNil(w.t, m, "query without an operation name: %s", req.Query)
	w.ops = append(w.ops, m[1]+" "+m[2])
	w.agents = append(w.agents, r.Header.Get("User-Agent"))
	w.vars = append(w.vars, req.Variables)
	rw.Header().Set("Content-Type", "application/json")
	if w.errNext != "" {
		code := w.errNext
		w.errNext = ""
		_ = json.NewEncoder(rw).Encode(map[string]any{"errors": []any{map[string]any{"message": "refused", "extensions": map[string]any{"code": code}}}})
		return
	}
	op := m[2]
	if op == "IssueLabel" {
		op = "IssueRemoveLabel"
		if strings.Contains(req.Query, "issueAddLabel(") {
			op = "IssueAddLabel"
		}
	}
	data, err := w.answer(op, req.Variables)
	if err != "" {
		_ = json.NewEncoder(rw).Encode(map[string]any{"errors": []any{map[string]any{"message": err, "extensions": map[string]any{"code": "INVALID_INPUT"}}}})
		return
	}
	_ = json.NewEncoder(rw).Encode(map[string]any{"data": data})
}

func str(v any) string { s, _ := v.(string); return s }

func (w *workspace) answer(op string, v map[string]any) (map[string]any, string) {
	switch op {
	case "ToolIssue", "GetIssue":
		is := w.find(str(v["id"]))
		if is == nil {
			return nil, "Entity not found: Issue"
		}
		n, _ := v["comments"].(float64)
		return map[string]any{"issue": w.issueJSON(is, int(n))}, ""
	case "ToolTeam":
		var nodes []any
		if t, ok := fakeTeams[strings.ToUpper(str(v["key"]))]; ok {
			nodes = append(nodes, t)
		}
		return map[string]any{"teams": map[string]any{"nodes": nodes}}, ""
	case "ToolLabel":
		var nodes []any
		for _, l := range fakeLabels {
			if strings.EqualFold(str(l["name"]), str(v["name"])) {
				nodes = append(nodes, l)
			}
		}
		return map[string]any{"issueLabels": map[string]any{"nodes": nodes}}, ""
	case "ToolProject":
		if str(v["id"]) != projectID {
			return map[string]any{"project": nil}, ""
		}
		return map[string]any{"project": map[string]any{"id": projectID, "name": "Platform", "teams": map[string]any{"nodes": []any{w.team("ENG")}}}}, ""
	case "ToolStates":
		return map[string]any{"team": map[string]any{"states": map[string]any{"nodes": fakeStates[str(v["team"])]}}}, ""
	case "ToolUser":
		for _, u := range fakeUsers {
			if u["id"] == v["id"] {
				return map[string]any{"user": u}, ""
			}
		}
		return map[string]any{"user": nil}, ""
	case "ToolUsers":
		var nodes []any
		for _, u := range fakeUsers {
			if strings.EqualFold(str(u["displayName"]), str(v["name"])) && u["active"] == true {
				nodes = append(nodes, u)
			}
		}
		return map[string]any{"users": map[string]any{"nodes": nodes}}, ""
	case "SearchIssues":
		var nodes []any
		for _, is := range w.issues {
			if !is.Deleted && !(w.filters && leftOutByTeam(v["filter"], w.team(is.Team))) {
				nodes = append(nodes, w.issueJSON(is, 0))
			}
		}
		if w.paged {
			from, _ := strconv.Atoi(str(v["after"]))
			to := min(from+int(v["first"].(float64)), len(nodes))
			return map[string]any{"issues": map[string]any{"nodes": nodes[from:to], "pageInfo": map[string]any{"hasNextPage": to < len(nodes), "endCursor": strconv.Itoa(to)}}}, ""
		}
		return map[string]any{"issues": map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": true, "endCursor": "c"}}}, ""
	case "WatchIssues", "WatchIssueStates":
		nodes := w.watch
		if nodes == nil {
			nodes = []map[string]any{}
		}
		return map[string]any{"issues": map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}}}, ""
	case "IssueCreate":
		in := v["input"].(map[string]any)
		key := ""
		for k, t := range fakeTeams {
			if t["id"] == in["teamId"] {
				key = k
			}
		}
		n := 0
		for _, is := range w.issues {
			if is.Team == key {
				n++
			}
		}
		is := &fakeIssue{ID: fmt.Sprintf("i-new-%d", len(w.issues)+1), Identifier: fmt.Sprintf("%s-%d", key, n+1), Title: str(in["title"]), Description: str(in["description"]), Team: key, State: "s-todo", UpdatedAt: w.stamp(), Project: str(in["projectId"])}
		if p, ok := in["priority"].(float64); ok {
			is.Priority = int(p)
		}
		if ids, ok := in["labelIds"].([]any); ok {
			for _, id := range ids {
				is.Labels = append(is.Labels, str(id))
			}
		}
		w.issues = append(w.issues, is)
		return map[string]any{"issueCreate": map[string]any{"success": true, "issue": map[string]any{"id": is.ID, "identifier": is.Identifier, "url": "https://linear.app/acme/issue/" + is.Identifier}}}, ""
	case "IssueDelete":
		is := w.find(str(v["id"]))
		is.Deleted = true
		return map[string]any{"issueDelete": map[string]any{"success": true}}, ""
	case "CommentCreate":
		in := v["input"].(map[string]any)
		w.comments = append(w.comments, in)
		return map[string]any{"commentCreate": map[string]any{"success": true, "comment": map[string]any{"id": "c-new", "url": "https://linear.app/acme/issue/x#comment-new"}}}, ""
	case "IssueUpdate":
		is := w.find(str(v["id"]))
		in := v["input"].(map[string]any)
		if s, ok := in["stateId"]; ok {
			is.State = str(s)
		}
		if a, ok := in["assigneeId"]; ok {
			is.Assignee = str(a)
		}
		if p, ok := in["priority"].(float64); ok {
			is.Priority = int(p)
		}
		is.UpdatedAt = w.stamp()
		return map[string]any{"issueUpdate": map[string]any{"success": true}}, ""
	case "IssueAddLabel":
		is := w.find(str(v["id"]))
		is.Labels = append(is.Labels, str(v["labelId"]))
		is.UpdatedAt = w.stamp()
		return map[string]any{"issueAddLabel": map[string]any{"success": true}}, ""
	case "IssueRemoveLabel":
		is := w.find(str(v["id"]))
		for i, l := range is.Labels {
			if l == str(v["labelId"]) {
				is.Labels = append(is.Labels[:i], is.Labels[i+1:]...)
				break
			}
		}
		is.UpdatedAt = w.stamp()
		return map[string]any{"issueRemoveLabel": map[string]any{"success": true}}, ""
	case "IssueRelationCreate":
		in := v["input"].(map[string]any)
		id := fmt.Sprintf("r-%d", len(w.relations)+1)
		w.relations = append(w.relations, fakeRelation{ID: id, From: str(in["issueId"]), To: str(in["relatedIssueId"]), Type: str(in["type"])})
		return map[string]any{"issueRelationCreate": map[string]any{"success": true, "issueRelation": map[string]any{"id": id}}}, ""
	case "IssueRelationDelete":
		for i, r := range w.relations {
			if r.ID == str(v["id"]) {
				w.relations = append(w.relations[:i], w.relations[i+1:]...)
				break
			}
		}
		return map[string]any{"issueRelationDelete": map[string]any{"success": true}}, ""
	}
	w.t.Errorf("the fake does not serve operation %s", op)
	return nil, "unknown operation"
}

// leftOutByTeam applies the conditions a search sets on the team, as Linear does: any of those under "or".
func leftOutByTeam(filter any, team map[string]any) bool {
	f, _ := filter.(map[string]any)
	and, _ := f["and"].([]any)
	for _, c := range and {
		t, _ := c.(map[string]any)["team"].(map[string]any)
		or, _ := t["or"].([]any)
		if len(or) == 0 {
			continue
		}
		if !slices.ContainsFunc(or, func(o any) bool {
			if v, ok := o.(map[string]any)["visibility"].(map[string]any); ok {
				return v["eq"] == team["visibility"]
			}
			k, _ := o.(map[string]any)["key"].(map[string]any)
			return strings.EqualFold(str(k["eqIgnoreCase"]), str(team["key"]))
		}) {
			return true
		}
	}
	return false
}
