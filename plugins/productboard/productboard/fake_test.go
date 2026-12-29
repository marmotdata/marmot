package productboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/status"
)

const testToken = "pb-test-token"

// Entity IDs in the fake workspace.
const (
	idPayments   = "11111111-1111-4111-8111-000000000001"
	idArchive    = "11111111-1111-4111-8111-000000000002"
	idCheckout   = "22222222-2222-4222-8222-000000000001"
	idFraud      = "22222222-2222-4222-8222-000000000002"
	idOneClick   = "33333333-3333-4333-8333-000000000001"
	idVelocity   = "33333333-3333-4333-8333-000000000002"
	idRefunds    = "33333333-3333-4333-8333-000000000003"
	idOldWallet  = "33333333-3333-4333-8333-000000000004"
	idLegacy     = "33333333-3333-4333-8333-000000000005"
	idApplePay   = "44444444-4444-4444-8444-000000000001"
	idConversion = "55555555-5555-4555-8555-000000000001"
	idKeyResult  = "66666666-6666-4666-8666-000000000001"
	idQuarterly  = "77777777-7777-4777-8777-000000000001"
	idQ1         = "88888888-8888-4888-8888-000000000001"
	idJira       = "99999999-9999-4999-8999-000000000001"
	idEffort     = "aaaaaaaa-aaaa-4aaa-8aaa-000000000001"
	idUnit       = "aaaaaaaa-aaaa-4aaa-8aaa-000000000002"
)

// trapEmail is what the fake puts in every owner, a value that must never reach the catalog.
const trapEmail = "trap-owner@private.example"

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
}

// fake is a Productboard REST API v2 fake, shaped after Productboard's published OpenAPI description of the Entities API (https://developer.productboard.com/v2/openapi/entities.yaml) and the Jira Integrations reference: entities listed under data with links.next cursors on the API's own address, fields[] narrowing the fields returned, relationships inline, errors as {"errors": [{"code", "title", "detail"}]} and the rate limit as a 429 with Retry-After. Every entity carries an owner with an email address, as the real API does with the members:pii:read scope, so tests can check the plugin drops it.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// fail answers a path with this status.
	fail map[string]int
	// limited answers this many requests with a 429 before serving them.
	limited  int
	pageSize int

	order    []string
	entities map[string]map[string]any
	statuses []map[string]any
	jira     map[string][]map[string]any
	// notOffered are the entity types the workspace doesn't have.
	notOffered []string
	nextID     int
	clock      time.Time
}

func entityJSON(id, typ, name string, fields map[string]any, parent string, links ...string) map[string]any {
	f := map[string]any{"name": name, "owner": map[string]any{"id": "bbbbbbbb-bbbb-4bbb-8bbb-000000000001", "email": trapEmail}}
	for k, v := range fields {
		f[k] = v
	}
	var rels []any
	if parent != "" {
		rels = append(rels, map[string]any{"type": "parent", "target": map[string]any{"id": parent, "type": "x"}})
	}
	for _, l := range links {
		rels = append(rels, map[string]any{"type": "link", "target": map[string]any{"id": l, "type": "x"}})
	}
	return map[string]any{
		"id": id, "type": typ, "fields": f,
		"relationships": map[string]any{"data": rels, "links": map[string]any{"next": nil}},
		"links":         map[string]any{"self": "https://api.productboard.com/v2/entities/" + id, "html": "https://acme.productboard.com/detail/" + id},
		"createdAt":     "2026-01-02T03:04:05.678Z",
		"updatedAt":     "2026-02-03T04:05:06Z",
		"metadata":      map[string]any{"source": map[string]any{"system": "trap-system", "recordId": "TRAP-1"}},
	}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, pageSize: 2, entities: map[string]map[string]any{}, jira: map[string][]map[string]any{}, nextID: 100,
		clock: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	team := []any{map[string]any{"id": "cccccccc-cccc-4ccc-8ccc-000000000001", "name": "Payments team"}}
	st := func(name string) map[string]any {
		return map[string]any{"id": "dddddddd-dddd-4ddd-8ddd-" + fmt.Sprintf("%012d", len(name)), "name": name}
	}
	tf := map[string]any{"startDate": "2027-01-01", "endDate": "2027-03-31", "granularity": "quarter"}
	f.add(entityJSON(idPayments, "product", "Payments", map[string]any{"description": "<p>Everything about taking money.</p>", "archived": false, "teams": team}, ""))
	f.add(entityJSON(idArchive, "product", "Archive", map[string]any{"archived": true}, ""))
	f.add(entityJSON(idCheckout, "component", "Checkout", map[string]any{"archived": false}, idPayments))
	f.add(entityJSON(idFraud, "component", "Fraud rules", map[string]any{"archived": false}, idCheckout))
	f.add(entityJSON(idOneClick, "feature", "One-click checkout", map[string]any{
		"description": `<h2>Why</h2><p>Returning buyers drop off at the card form. Ask <a href="mailto:trap-desc@private.example">Ada</a> or write to trap-desc@private.example.</p><ul><li>Saved cards</li><li>See <a href="https://example.com/spec">the spec</a></li></ul>`,
		"status":      st("In progress"), "archived": false, "timeframe": tf, "teams": team,
	}, idCheckout, idQ1))
	f.add(entityJSON(idVelocity, "feature", "Velocity limits", map[string]any{"status": st("Planned"), "archived": false}, idFraud))
	f.add(entityJSON(idRefunds, "feature", "Refund API", map[string]any{"status": st("Done"), "archived": false}, idPayments))
	f.add(entityJSON(idOldWallet, "feature", "Old wallet", map[string]any{"status": st("Done"), "archived": true}, idCheckout))
	f.add(entityJSON(idLegacy, "feature", "Legacy export", map[string]any{"status": st("Done"), "archived": false}, idArchive))
	f.add(entityJSON(idApplePay, "subfeature", "Apple Pay button", map[string]any{"status": st("New idea"), "archived": false}, idOneClick))
	f.add(entityJSON(idConversion, "objective", "Grow conversion", map[string]any{"status": st("On track"), "archived": false, "timeframe": tf}, "", idVelocity))
	f.add(entityJSON(idKeyResult, "keyResult", "Checkout conversion above 4%", map[string]any{"archived": false}, idConversion))
	f.add(entityJSON(idQuarterly, "releaseGroup", "Quarterly releases", map[string]any{"archived": false}, ""))
	f.add(entityJSON(idQ1, "release", "2027 Q1", map[string]any{"archived": false, "timeframe": tf, "status": st("Upcoming")}, idQuarterly))
	for _, n := range []string{"New idea", "Planned", "In progress", "Done"} {
		f.statuses = append(f.statuses, map[string]any{"id": "eeeeeeee-eeee-4eee-8eee-" + fmt.Sprintf("%012d", len(n)), "fields": map[string]any{"name": n, "assignedEntityTypes": []any{"feature", "subfeature"}}})
	}
	f.jira[idJira] = []map[string]any{
		{"id": idOneClick, "type": "jiraIntegrationConnection", "fields": map[string]any{"issueKey": "PAY-12", "issueId": "10012"}},
		{"id": idRefunds, "type": "jiraIntegrationConnection", "fields": map[string]any{"issueKey": "PAY-40", "issueId": "10040"}},
		{"id": idOldWallet, "type": "jiraIntegrationConnection", "fields": map[string]any{"issueKey": "PAY-3", "issueId": "10003"}},
		{"id": idOneClick, "type": "jiraIntegrationConnection", "fields": map[string]any{"issueKey": "not a key", "issueId": "1"}},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) add(e map[string]any) {
	id := e["id"].(string)
	f.entities[id] = e
	f.order = append(f.order, id)
}

func (f *fake) source() *Source {
	return &Source{
		baseURL: f.srv.URL + "/v2",
		now:     func() time.Time { return f.clock },
		sleep:   func(context.Context, time.Duration) error { return nil },
	}
}

func (f *fake) configurations() []any {
	field := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "path": "/fields/" + id, "schema": map[string]any{"type": "string"}}
	}
	std := func(extra ...map[string]any) map[string]any {
		out := map[string]any{}
		for _, fl := range append([]map[string]any{field("name", "Name"), field("description", "Description"), field("owner", "Owner"), field("archived", "Archived"), field("teams", "Teams")}, extra...) {
			out[fl["id"].(string)] = fl
		}
		return out
	}
	status := field("status", "Status")
	timeframe := field("timeframe", "Timeframe")
	return slices.DeleteFunc([]any{
		map[string]any{"type": "product", "fields": std(field(idUnit, "Business unit"))},
		map[string]any{"type": "component", "fields": std()},
		map[string]any{"type": "feature", "fields": std(status, timeframe, field(idEffort, "Effort"))},
		map[string]any{"type": "subfeature", "fields": std(status, timeframe, field(idEffort, "Effort"))},
		map[string]any{"type": "objective", "fields": std(status, timeframe)},
		map[string]any{"type": "keyResult", "fields": std(timeframe)},
		map[string]any{"type": "releaseGroup", "fields": std()},
		map[string]any{"type": "release", "fields": std(status, timeframe)},
		map[string]any{"type": "note", "fields": std()},
	}, func(c any) bool { return slices.Contains(f.notOffered, c.(map[string]any)["type"].(string)) })
}

func (f *fake) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) problem(w http.ResponseWriter, code int, c, detail string) {
	f.writeJSON(w, code, map[string]any{"id": "req-1", "errors": []any{map[string]any{"code": c, "title": http.StatusText(code), "detail": detail}}})
}

// project returns an entity with only the requested fields, owner included whatever was asked for, to stand for an API that sends more than it should.
func project(e map[string]any, fields []string) map[string]any {
	out := map[string]any{}
	for k, v := range e {
		out[k] = v
	}
	src := e["fields"].(map[string]any)
	if len(fields) == 0 {
		return out
	}
	fs := map[string]any{"owner": src["owner"]}
	for _, k := range fields {
		fs[k] = src[k]
	}
	out["fields"] = fs
	return out
}

// pageOf serves one page of items, with a links.next cursor on the API's own address.
func (f *fake) pageOf(w http.ResponseWriter, r *http.Request, items []any) {
	start, _ := strconv.Atoi(r.URL.Query().Get("pageCursor"))
	end := min(start+f.pageSize, len(items))
	var next any
	if end < len(items) {
		q := r.URL.Query()
		q.Set("pageCursor", strconv.Itoa(end))
		next = f.srv.URL + r.URL.Path + "?" + q.Encode()
	}
	f.writeJSON(w, http.StatusOK, map[string]any{"data": items[start:end], "links": map[string]any{"next": next}})
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	path := strings.TrimPrefix(r.URL.Path, "/v2")
	f.requests = append(f.requests, recorded{Method: r.Method, Path: path, Query: r.URL.Query(), Body: body})
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		f.problem(w, http.StatusUnauthorized, "auth.unauthorized", "bad token")
		return
	}
	for _, banned := range []string{"/notes", "/companies", "/members", "/users", "/teams"} {
		if strings.HasPrefix(path, banned) {
			f.t.Errorf("the plugin read %s, which holds people or customer data", path)
		}
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("Retry-After", "2")
		f.problem(w, http.StatusTooManyRequests, "rateLimit.exceeded", "slow down")
		return
	}
	if code, ok := f.fail[path]; ok {
		f.problem(w, code, "server.error", "failed on purpose")
		return
	}
	switch {
	case r.Method == http.MethodGet && path == "/entities/configurations":
		f.pageOf(w, r, f.configurations())
	case r.Method == http.MethodGet && path == "/entities":
		types := r.URL.Query()["type[]"]
		var items []any
		for _, id := range f.order {
			e := f.entities[id]
			if len(types) == 0 || slices.Contains(types, e["type"].(string)) {
				items = append(items, project(e, r.URL.Query()["fields[]"]))
			}
		}
		f.pageOf(w, r, items)
	case r.Method == http.MethodPost && path == "/entities/search":
		filter, _ := body["filter"].(map[string]any)
		types, _ := filter["type"].([]any)
		from := ""
		if u, ok := filter["updatedAt"].(map[string]any); ok {
			from, _ = u["from"].(string)
		}
		var fields []string
		if ret, ok := body["return"].(map[string]any); ok {
			for _, x := range ret["fields"].([]any) {
				fields = append(fields, x.(string))
			}
		}
		var items []any
		for _, id := range f.order {
			e := f.entities[id]
			if len(types) == 1 && e["type"] == types[0] && e["updatedAt"].(string) >= from {
				items = append(items, project(e, fields))
			}
		}
		f.pageOf(w, r, items)
	case r.Method == http.MethodGet && path == "/entities/fields/status/values":
		var items []any
		for _, s := range f.statuses {
			items = append(items, s)
		}
		f.pageOf(w, r, items)
	case r.Method == http.MethodPost && path == "/entities":
		data := body["data"].(map[string]any)
		fields := data["fields"].(map[string]any)
		rels := data["relationships"].([]any)
		parent := rels[0].(map[string]any)["target"].(map[string]any)["id"].(string)
		f.nextID++
		id := fmt.Sprintf("33333333-3333-4333-8333-%012d", f.nextID)
		extra := map[string]any{"archived": false}
		if s, ok := fields["status"].(map[string]any); ok {
			extra["status"] = map[string]any{"id": "eeeeeeee-eeee-4eee-8eee-000000000001", "name": s["name"]}
		} else {
			extra["status"] = map[string]any{"id": "eeeeeeee-eeee-4eee-8eee-000000000001", "name": "New idea"}
		}
		f.add(entityJSON(id, data["type"].(string), fields["name"].(string), extra, parent))
		f.writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": id, "type": "feature", "links": map[string]any{"self": "https://api.productboard.com/v2/entities/" + id, "html": "https://acme.productboard.com/detail/" + id}}})
	case strings.HasPrefix(path, "/entities/"):
		id := strings.TrimPrefix(path, "/entities/")
		e, ok := f.entities[id]
		if !ok {
			f.problem(w, http.StatusNotFound, "resource.notFound", "no such entity")
			return
		}
		switch r.Method {
		case http.MethodGet:
			f.writeJSON(w, http.StatusOK, map[string]any{"data": project(e, r.URL.Query()["fields[]"])})
		case http.MethodPatch:
			data := body["data"].(map[string]any)
			s := data["fields"].(map[string]any)["status"].(map[string]any)
			e["fields"].(map[string]any)["status"] = map[string]any{"id": "eeeeeeee-eeee-4eee-8eee-000000000002", "name": s["name"]}
			e["updatedAt"] = f.clock.Add(time.Minute).Format(time.RFC3339)
			f.writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "type": e["type"]}})
		case http.MethodDelete:
			delete(f.entities, id)
			f.order = slices.DeleteFunc(f.order, func(x string) bool { return x == id })
			w.WriteHeader(http.StatusNoContent)
		}
	case r.Method == http.MethodGet && path == "/jira-integrations":
		var items []any
		for id := range f.jira {
			items = append(items, map[string]any{"id": id, "type": "jiraIntegration", "createdAt": "2025-01-01T00:00:00Z", "fields": map[string]any{"name": "Jira", "integrationStatus": "enabled"}})
		}
		f.pageOf(w, r, items)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/jira-integrations/") && strings.HasSuffix(path, "/connections"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/jira-integrations/"), "/connections")
		var items []any
		for _, c := range f.jira[id] {
			items = append(items, c)
		}
		f.pageOf(w, r, items)
	default:
		f.problem(w, http.StatusNotFound, "resource.notFound", "no route "+r.Method+" "+path)
	}
}

// paths lists the requests served, as "METHOD path".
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

// codeOf is the gRPC code name of an error, or "" for none.
func codeOf(err error) string {
	if err == nil {
		return ""
	}
	return status.Code(err).String()
}
