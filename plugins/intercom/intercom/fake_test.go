package intercom

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const fakeToken = "test-intercom-token"

// call is one request the fake received.
type call struct {
	Method string
	Path   string
	Query  string
	Body   map[string]any
}

// fakeIntercom serves a small Intercom workspace in the shapes of Intercom's published OpenAPI description (version 2.14, 2.16 for the list of articles and 2.17 for their search): two pages of collections, nested collections, published and draft articles, teammates with email addresses the plugin must never read, and conversations for the tools and the trigger.
type fakeIntercom struct {
	t   *testing.T
	srv *httptest.Server

	mu    sync.Mutex
	calls []call
	// fail makes a path answer with a status.
	fail map[string]int
	// conversations by ID, as Intercom returns them.
	conversations map[string]map[string]any
	// articles by ID, for the article tools.
	articles map[string]map[string]any
	// audience and parents are what version 2.16 says of an article: who may see it, and its collections when not only the one in parent_id.
	audience map[string]any
	parents  map[string][]int
	// search is what the conversation search returns, page by page.
	search [][]map[string]any
	nextID int
}

func newFake(t *testing.T) *fakeIntercom {
	f := &fakeIntercom{t: t, fail: map[string]int{}, nextID: 900}
	f.conversations = map[string]map[string]any{
		"5001": conversationJSON("5001", "7", "priority", 1765000000, "Card declined twice", []string{"billing"}),
		"5002": conversationJSON("5002", "8", "not_priority", 1765000100, "Other team", nil),
	}
	f.articles = map[string]map[string]any{
		"301": {"id": "301", "type": "article", "title": "Draft refunds", "body": "<p>old body</p>", "state": "draft", "parent_id": 101, "parent_type": "collection", "updated_at": 1765000000, "author_id": 5},
		"302": {"id": "302", "type": "article", "title": "Refund policy", "body": "<p>published</p>", "state": "published", "parent_id": 101, "parent_type": "collection", "updated_at": 1765000000, "author_id": 5},
		"303": {"id": "303", "type": "article", "title": "Elsewhere", "body": "<p>x</p>", "state": "draft", "parent_id": 100, "parent_type": "collection", "updated_at": 1765000000, "author_id": 5},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func conversationJSON(id, team, priority string, created int64, title string, tags []string) map[string]any {
	tagList := []map[string]any{}
	for i, n := range tags {
		tagList = append(tagList, map[string]any{"type": "tag", "id": strconv.Itoa(80 + i), "name": n})
	}
	return map[string]any{
		"type": "conversation", "id": id, "title": title, "created_at": created, "updated_at": created + 60,
		"open": true, "state": "open", "priority": priority, "admin_assignee_id": 5, "team_assignee_id": team,
		"tags": map[string]any{"type": "tag.list", "tags": tagList},
		"source": map[string]any{
			"type": "conversation", "delivered_as": "customer_initiated", "subject": "", "body": "<p>My card was declined</p>",
			"author": map[string]any{"type": "user", "id": "u1", "name": "Grace Customer", "email": "grace@customer.test"},
		},
		"contacts": map[string]any{"type": "contact.list", "contacts": []map[string]any{{"type": "contact", "id": "c1", "external_id": "ext-1"}}},
		"conversation_parts": map[string]any{"type": "conversation_part.list", "total_count": 2, "conversation_parts": []map[string]any{
			{"type": "conversation_part", "id": "p1", "part_type": "comment", "body": "<p>Looking into it</p>", "created_at": created + 10,
				"author": map[string]any{"type": "admin", "id": "5", "name": "Ada Admin", "email": "ada@acme.test"}},
			{"type": "conversation_part", "id": "p2", "part_type": "comment", "body": "<p>secret</p>", "created_at": created + 20, "redacted": true,
				"author": map[string]any{"type": "user", "id": "u1", "name": "Grace Customer", "email": "grace@customer.test"}},
		}},
	}
}

func (f *fakeIntercom) source() *Source {
	return &Source{baseURL: f.srv.URL, sleep: func(context.Context, time.Duration) error { return nil }}
}

func (f *fakeIntercom) recorded() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

func (f *fakeIntercom) writes() []call {
	var out []call
	for _, c := range f.recorded() {
		if c.Method != http.MethodGet && c.Path != "/conversations/search" {
			out = append(out, c)
		}
	}
	return out
}

// articleAt is an article as a version of the API sends it.
func (f *fakeIntercom) articleAt(version string, a map[string]any) map[string]any {
	out := maps.Clone(a)
	if version != "2.16" && version != "2.17" {
		return out
	}
	id := a["id"].(string)
	ids := []any{}
	if parents, ok := f.parents[id]; ok {
		for _, p := range parents {
			ids = append(ids, p)
		}
	} else if a["parent_ids"] == nil && a["parent_id"] != nil {
		ids = append(ids, a["parent_id"])
	}
	if a["parent_ids"] == nil || f.parents[id] != nil {
		out["parent_ids"] = ids
	}
	delete(out, "parent_id")
	delete(out, "parent_type")
	out["help_center_audience"] = f.audience[id]
	return out
}

func (f *fakeIntercom) reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func notFound() map[string]any {
	return map[string]any{"type": "error.list", "errors": []map[string]any{{"code": "not_found", "message": "Resource Not Found"}}}
}

func (f *fakeIntercom) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.calls = append(f.calls, call{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: body})
	failStatus := f.fail[r.URL.Path]
	f.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer "+fakeToken {
		f.reply(w, 401, map[string]any{"type": "error.list", "errors": []map[string]any{{"code": "unauthorized", "message": "Access Token Invalid"}}})
		return
	}
	version := r.Header.Get("Intercom-Version")
	if version != apiVersion && (version != "2.16" || !strings.HasPrefix(r.URL.Path, "/articles") || r.URL.Path == "/articles/search") && (version != "2.17" || r.URL.Path != "/articles/search") {
		f.reply(w, 400, map[string]any{"type": "error.list", "errors": []map[string]any{{"code": "intercom_version_invalid", "message": "bad version"}}})
		return
	}
	if failStatus != 0 {
		f.reply(w, failStatus, map[string]any{"type": "error.list", "errors": []map[string]any{{"code": "forbidden", "message": "denied"}}})
		return
	}
	q := r.URL.Query()
	path := r.URL.Path
	switch {
	case path == "/me":
		f.reply(w, 200, map[string]any{"type": "admin", "id": "5", "name": "Ada Admin", "email": "ada@acme.test", "app": map[string]any{"type": "app", "id_code": "ws1abc", "name": "Acme"}})
	case path == "/help_center/help_centers":
		f.reply(w, 200, map[string]any{"type": "list", "data": []map[string]any{
			{"id": "11", "workspace_id": "ws1abc", "identifier": "acme", "display_name": "Acme Help", "url": "https://help.acme.test", "custom_domain": nil, "website_turned_on": true, "created_at": 1700000000, "updated_at": 1700000000},
		}})
	case path == "/help_center/collections":
		page := q.Get("page")
		if q.Get("per_page") != "50" {
			f.t.Errorf("collections asked per_page=%q", q.Get("per_page"))
		}
		data := []map[string]any{
			{"id": "102", "workspace_id": "ws1abc", "name": "Refund timing", "description": nil, "url": "https://help.acme.test/en/collections/102", "default_locale": "en", "parent_id": "101", "help_center_id": nil},
			{"id": "101", "workspace_id": "ws1abc", "name": "Refunds", "description": "Getting money back", "url": "https://help.acme.test/en/collections/101", "default_locale": "en", "parent_id": "100", "help_center_id": nil},
		}
		if page == "2" {
			data = []map[string]any{
				{"id": "100", "workspace_id": "ws1abc", "name": "Billing", "description": "Paying for Acme", "url": "https://help.acme.test/en/collections/100", "default_locale": "en", "parent_id": nil, "help_center_id": 11},
				{"id": "190", "workspace_id": "ws1abc", "name": "Orphan", "url": nil, "default_locale": "en", "parent_id": "999", "help_center_id": nil},
			}
		}
		f.reply(w, 200, map[string]any{"type": "list", "data": data, "pages": map[string]any{"type": "pages", "page": len(page), "per_page": 50, "total_pages": 2}})
	case path == "/articles" && r.Method == http.MethodGet:
		data := []map[string]any{
			{"id": "201", "type": "article", "workspace_id": "ws1abc", "title": "How refunds work", "description": "", "body": "<h2>Refunds</h2><p>We refund within <b>5 days</b>.</p><script>x()</script>", "author_id": 5, "state": "published", "created_at": 1700000100, "updated_at": 1700000200, "url": "https://help.acme.test/en/articles/201", "parent_id": 102, "parent_ids": []int{100, 101, 102}, "parent_type": "collection", "default_locale": "en", "tags": map[string]any{"type": "tag.list", "tags": []map[string]any{{"type": "tag", "id": "80", "name": "billing"}}}},
			{"id": "202", "type": "article", "workspace_id": "ws1abc", "title": "Pricing", "description": "Plans and prices", "body": "<p>Three plans.</p>", "author_id": 6, "state": "published", "created_at": 1700000100, "updated_at": 1700000200, "url": "https://help.acme.test/en/articles/202", "parent_id": 100, "parent_type": "collection", "default_locale": "en", "tags": map[string]any{"type": "tag.list", "tags": []any{}}},
			{"id": "203", "type": "article", "workspace_id": "ws1abc", "title": "Unfinished", "body": "<p>wip</p>", "author_id": 5, "state": "draft", "created_at": 1700000100, "updated_at": 1700000200, "url": nil, "parent_id": 101, "parent_type": "collection", "default_locale": "en"},
			{"id": "204", "type": "article", "workspace_id": "ws1abc", "title": "Loose article", "body": "<p>no collection</p>", "author_id": 5, "state": "published", "created_at": 1700000100, "updated_at": 1700000200, "url": nil, "parent_id": nil, "parent_type": nil, "default_locale": "en"},
			{"id": "205", "type": "article", "workspace_id": "ws1abc", "title": "In orphan", "body": "<p>x</p>", "author_id": 5, "state": "published", "created_at": 1700000100, "updated_at": 1700000200, "parent_id": 190, "parent_type": "collection", "default_locale": "en"},
		}
		for i := range data {
			data[i] = f.articleAt(version, data[i])
		}
		f.reply(w, 200, map[string]any{"type": "list", "pages": map[string]any{"type": "pages", "page": 1, "per_page": 50, "total_pages": 1}, "data": data})
	case path == "/admins":
		f.reply(w, 200, map[string]any{"type": "admin.list", "admins": []map[string]any{
			{"type": "admin", "id": "5", "name": "Ada Admin", "email": "ada@acme.test", "job_title": "Lead"},
			{"type": "admin", "id": "6", "name": "Bo Writer", "email": "bo@acme.test"},
		}})
	case path == "/teams":
		f.reply(w, 200, map[string]any{"type": "team.list", "teams": []map[string]any{
			{"type": "team", "id": "7", "name": "Support", "admin_ids": []int{6, 5}, "assignment_limit": 10, "distribution_method": "round_robin"},
			{"type": "team", "id": "8", "name": "Sales", "admin_ids": []int{}, "assignment_limit": nil, "distribution_method": nil},
		}})
	case path == "/tags":
		f.reply(w, 200, map[string]any{"type": "list", "data": []map[string]any{{"type": "tag", "id": "80", "name": "billing"}, {"type": "tag", "id": "81", "name": "vip"}}})
	case path == "/data_attributes":
		if q.Get("model") != "conversation" {
			f.t.Errorf("data attributes asked model=%q", q.Get("model"))
		}
		f.reply(w, 200, map[string]any{"type": "list", "data": []map[string]any{
			{"type": "data_attribute", "id": 1, "name": "order_id", "full_name": "custom_attributes.order_id", "label": "Order ID", "description": "The order the conversation is about", "data_type": "string", "custom": true, "archived": false, "model": "conversation"},
			{"type": "data_attribute", "id": 2, "name": "legacy", "full_name": "custom_attributes.legacy", "label": "Legacy", "description": "", "data_type": "boolean", "custom": true, "archived": true, "model": "conversation"},
		}})
	case path == "/ticket_types":
		f.reply(w, 200, map[string]any{"type": "list", "data": []map[string]any{
			{"type": "ticket_type", "id": "40", "category": "Back-office", "name": "Bug report", "description": "A bug found by support", "archived": false,
				"ticket_type_attributes": map[string]any{"type": "list", "ticket_type_attributes": []map[string]any{
					{"type": "ticket_type_attribute", "id": "2", "name": "Severity", "description": "How bad it is", "data_type": "list", "order": 2, "required_to_create": true},
					{"type": "ticket_type_attribute", "id": "1", "name": "_default_title_", "description": "", "data_type": "string", "order": 1, "required_to_create": false},
				}}},
			{"type": "ticket_type", "id": "41", "category": "Customer", "name": "Old type", "archived": true},
		}})
	case path == "/articles/search":
		var hits []map[string]any
		phrase := strings.ToLower(q.Get("phrase"))
		for _, id := range slices.Sorted(maps.Keys(f.articles)) {
			a := f.articles[id]
			if strings.Contains(strings.ToLower(a["title"].(string)), phrase) && (q.Get("state") == "all" || q.Get("state") == a["state"]) {
				hits = append(hits, f.articleAt(version, a))
			}
		}
		page, per := 1, 10
		if n, err := strconv.Atoi(q.Get("page")); err == nil {
			page = n
		}
		if n, err := strconv.Atoi(q.Get("per_page")); err == nil {
			per = n
		}
		var data any = []any{}
		if len(hits) > 0 {
			from := min((page-1)*per, len(hits))
			data = map[string]any{"articles": hits[from:min(from+per, len(hits))], "highlights": []any{}}
		}
		f.reply(w, 200, map[string]any{"type": "list", "total_count": len(hits), "data": data, "pages": map[string]any{"type": "pages", "page": page, "total_pages": max((len(hits)+per-1)/per, 1), "per_page": per}})
	case strings.HasPrefix(path, "/help_center/collections/"):
		id := strings.TrimPrefix(path, "/help_center/collections/")
		if id != "101" && id != "100" {
			f.reply(w, 404, notFound())
			return
		}
		f.reply(w, 200, map[string]any{"id": id, "name": "Refunds", "parent_id": "100"})
	case path == "/articles" && r.Method == http.MethodPost:
		f.mu.Lock()
		f.nextID++
		id := strconv.Itoa(f.nextID)
		a := map[string]any{"id": id, "type": "article", "title": body["title"], "body": body["body"], "state": body["state"], "parent_id": body["parent_id"], "parent_type": "collection", "updated_at": 1765000500}
		f.articles[id] = a
		f.mu.Unlock()
		f.reply(w, 200, f.articleAt(version, a))
	case strings.HasPrefix(path, "/articles/"):
		id := strings.TrimPrefix(path, "/articles/")
		f.mu.Lock()
		a, ok := f.articles[id]
		f.mu.Unlock()
		if !ok {
			f.reply(w, 404, notFound())
			return
		}
		switch r.Method {
		case http.MethodPut:
			f.mu.Lock()
			a["title"], a["body"] = body["title"], body["body"]
			a["updated_at"] = 1765000900
			f.mu.Unlock()
		case http.MethodDelete:
			f.mu.Lock()
			delete(f.articles, id)
			f.mu.Unlock()
			f.reply(w, 200, map[string]any{"id": id, "object": "article", "deleted": true})
			return
		}
		f.reply(w, 200, f.articleAt(version, a))
	case path == "/conversations/search":
		f.mu.Lock()
		pages := f.search
		f.mu.Unlock()
		idx := 0
		if pag, ok := body["pagination"].(map[string]any); ok {
			if s, ok := pag["starting_after"].(string); ok {
				idx, _ = strconv.Atoi(s)
			}
		}
		resp := map[string]any{"type": "conversation.list", "conversations": []any{}, "pages": map[string]any{"type": "pages", "per_page": 50}}
		if idx < len(pages) {
			resp["conversations"] = pages[idx]
			if idx+1 < len(pages) {
				resp["pages"] = map[string]any{"type": "pages", "next": map[string]any{"per_page": 50, "starting_after": strconv.Itoa(idx + 1)}}
			}
		}
		f.reply(w, 200, resp)
	case strings.HasPrefix(path, "/conversations/"):
		rest := strings.TrimPrefix(path, "/conversations/")
		id, action, _ := strings.Cut(rest, "/")
		f.mu.Lock()
		conv, ok := f.conversations[id]
		f.mu.Unlock()
		if !ok {
			f.reply(w, 404, notFound())
			return
		}
		switch action {
		case "":
		case "reply":
		case "parts":
			f.mu.Lock()
			conv["team_assignee_id"] = body["assignee_id"]
			conv["updated_at"] = conv["updated_at"].(int64) + 100
			f.mu.Unlock()
		default:
			f.reply(w, 404, notFound())
			return
		}
		f.reply(w, 200, conv)
	default:
		f.reply(w, 404, notFound())
	}
}

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"token": fakeToken}
}
