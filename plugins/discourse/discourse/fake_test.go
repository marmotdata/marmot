package discourse

import (
	"cmp"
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

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake is a small in-memory forum answering the requests the plugin makes, in the shapes Discourse's OpenAPI description documents (https://docs.discourse.org/openapi.json): /site.json, /tags.json, /tag_groups.json, /groups.json, /groups/{name}/members.json, /search.json, /site/banner.json, /c/{slug}/{id}/l/latest.json, /t/{id}.json, POST /posts.json, PUT /t/{id}/status.json and PUT /t/-/{id}.json. Every answer also carries fields the plugin must never pass on, such as email addresses and private message text.

const (
	fakeKey  = "testkey"
	fakeUser = "marmot"
	// Text that must never reach the catalog.
	trapEmail = "ada@private.example"
	trapPM    = "salary review secret"
	trapReply = "a reply that is never catalogued"
)

type fakeTopic struct {
	id        int64
	title     string
	category  int64
	archetype string
	visible   bool
	closed    bool
	archived  bool
	pinned    bool
	wiki      bool
	tags      []string
	cooked    string
	createdAt string
	author    string
}

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	calls       []string
	categories  []map[string]any
	topics      []*fakeTopic
	banner      int64
	rateLimit   int
	posts       []map[string]any
	statuses    []string
	tagSets     map[int64][]string
	nextID      int64
	tagsByGroup bool
	noTagGroup  bool
	// onlyServices puts every tag in the tag group Services, which servicesFor may see, everyone when unset.
	onlyServices bool
	servicesFor  string
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, tagSets: map[int64][]string{}, nextID: 100}
	f.categories = []map[string]any{
		{"id": 1, "name": "Engineering", "slug": "engineering", "description_text": "How we build things.", "read_restricted": false, "topic_count": 4, "topic_url": "/t/about-the-engineering-category/1", "email_in": "eng@private.example"},
		{"id": 2, "name": "Runbooks", "slug": "runbooks", "parent_category_id": 1, "description_text": nil, "read_restricted": false, "topic_count": 2, "topic_url": "/t/about-the-runbooks-category/2"},
		{"id": 3, "name": "Staff", "slug": "staff", "description_text": "Staff only.", "read_restricted": true, "topic_count": 1, "topic_url": "/t/about-the-staff-category/3"},
	}
	f.topics = []*fakeTopic{
		{id: 1, title: "About the Engineering category", category: 1, archetype: "regular", visible: true, pinned: true, cooked: "<p>How we build things.</p>"},
		{id: 10, title: "Orders service", category: 1, archetype: "regular", visible: true, wiki: true, tags: []string{"orders"},
			cooked: `<h2>Orders</h2><p>The <strong>orders</strong> service. See <a href="/t/deploying-orders/11">deploying</a>, <a href="http://forum.test/t/12">the welcome</a>, <a href="https://elsewhere.test/t/x/13">elsewhere</a> and <a class="mention" href="/u/ada">@ada</a>.</p><ul><li>one</li><li>two</li></ul><pre><code class="lang-sql">select 1;</code></pre>`},
		{id: 11, title: "Deploying orders", category: 2, archetype: "regular", visible: true, tags: []string{"orders", "deploy"}, cooked: "<p>Run the deploy.</p>"},
		{id: 12, title: "Welcome", category: 1, archetype: "regular", visible: true, pinned: true, tags: []string{"layoffs"}, cooked: "<p>Read this first.</p>"},
		{id: 13, title: "Status banner", category: 1, archetype: "banner", visible: true, cooked: "<p>Maintenance on Friday.</p>"},
		{id: 14, title: "Just chatting", category: 1, archetype: "regular", visible: true, cooked: "<p>Nothing to keep.</p>"},
		{id: 15, title: "Staff wiki", category: 3, archetype: "regular", visible: true, wiki: true, cooked: "<p>Staff notes.</p>"},
		{id: 16, title: "Unlisted wiki", category: 1, archetype: "regular", visible: false, wiki: true, cooked: "<p>Hidden.</p>"},
		{id: 17, title: "Private chat", category: 0, archetype: "private_message", visible: true, wiki: true, cooked: "<p>" + trapPM + "</p>"},
		{id: 18, title: "Untagged runbook", category: 2, archetype: "regular", visible: true, cooked: "<p>No tags here.</p>"},
	}
	f.banner = 13
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) url() string { return f.srv.URL }

func (f *fake) host() string {
	u, _ := url.Parse(f.srv.URL)
	return u.Host
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.url(), "api_key": fakeKey, "api_username": fakeUser}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) callsTo(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fake) topic(id int64) *fakeTopic {
	for _, t := range f.topics {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (f *fake) write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) summary(t *fakeTopic) map[string]any {
	tags := []any{}
	for _, name := range t.tags {
		tags = append(tags, map[string]any{"id": len(name), "name": name, "slug": name})
	}
	var cat any = t.category
	if t.category == 0 {
		cat = nil
	}
	created := t.createdAt
	if created == "" {
		created = "2026-01-02T03:04:05.000Z"
	}
	return map[string]any{
		"id": t.id, "title": t.title, "fancy_title": t.title, "slug": strings.ReplaceAll(strings.ToLower(t.title), " ", "-"),
		"category_id": cat, "archetype": t.archetype, "pinned": t.pinned, "pinned_globally": false, "visible": t.visible,
		"closed": t.closed, "archived": t.archived, "created_at": created, "tags": tags, "views": 42, "posts_count": 3,
		"last_poster_username": "ada",
		"posters":              []any{map[string]any{"user_id": authorID(t.author), "description": "Original Poster", "extras": "latest"}},
	}
}

func authorID(name string) int64 {
	if name == fakeUser {
		return 1
	}
	return 2
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if r.Header.Get("Api-Key") != fakeKey || r.Header.Get("Api-Username") != fakeUser {
		w.WriteHeader(http.StatusForbidden)
		f.write(w, map[string]any{"errors": []string{"You are not permitted to view the requested resource."}})
		return
	}
	if f.rateLimit > 0 {
		f.rateLimit--
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		f.write(w, map[string]any{"errors": []string{"slow down"}, "extras": map[string]any{"wait_seconds": 7}})
		return
	}
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/site.json":
		f.write(w, map[string]any{"categories": f.categories, "users_count": 9, "notification_types": map[string]any{"mentioned": 1}})
	case r.Method == http.MethodGet && p == "/tags.json":
		if f.tagsByGroup {
			f.write(w, map[string]any{"tags": []any{}, "extras": map[string]any{"tag_groups": []any{map[string]any{"id": 6, "name": "Staff labels", "tags": []any{map[string]any{"id": 4, "name": "layoffs"}}}}}})
			return
		}
		f.write(w, map[string]any{"tags": []any{
			map[string]any{"id": 1, "text": "orders", "name": "orders", "description": "Things about orders", "count": 2, "pm_only": false},
			map[string]any{"id": 2, "text": "deploy", "name": "deploy", "count": 1, "pm_only": false},
			map[string]any{"id": 4, "text": "layoffs", "name": "layoffs", "count": 1, "pm_only": false},
			map[string]any{"id": 3, "text": "payroll", "name": "payroll", "count": 0, "pm_count": 4, "pm_only": true},
		}})
	case r.Method == http.MethodGet && p == "/tag_groups.json":
		if f.noTagGroup {
			w.WriteHeader(http.StatusForbidden)
			f.write(w, map[string]any{"errors": []string{"not staff"}})
			return
		}
		services := []any{map[string]any{"id": 1, "name": "orders", "slug": "orders"}, map[string]any{"id": 9, "name": "billing", "slug": "billing"}}
		if f.onlyServices {
			services = append(services, map[string]any{"id": 2, "name": "deploy", "slug": "deploy"})
		}
		f.write(w, map[string]any{"tag_groups": []any{map[string]any{"id": 5, "name": "Services", "tags": services, "parent_tag": []any{}, "one_per_topic": true, "permissions": map[string]any{cmp.Or(f.servicesFor, "0"): 1}}, map[string]any{"id": 6, "name": "Staff labels", "tags": []any{map[string]any{"id": 1, "name": "orders", "slug": "orders"}, map[string]any{"id": 4, "name": "layoffs", "slug": "layoffs"}}, "parent_tag": []any{}, "permissions": map[string]any{"3": 1}}}})
	case r.Method == http.MethodGet && p == "/groups.json":
		page := r.URL.Query().Get("page")
		groups := []any{}
		if page == "0" || page == "" {
			groups = []any{
				map[string]any{"id": 1, "automatic": true, "name": "admins", "visibility_level": 1, "can_see_members": true},
				map[string]any{"id": 40, "automatic": false, "name": "oncall", "full_name": "On call", "visibility_level": 0, "bio_cooked": "<p>The on-call rota.</p>", "incoming_email": "oncall@private.example", "members_visibility_level": 0, "can_see_members": true, "user_count": 3},
				map[string]any{"id": 41, "automatic": false, "name": "secret-club", "full_name": nil, "visibility_level": 2, "can_see_members": false},
			}
		}
		f.write(w, map[string]any{"groups": groups, "total_rows_groups": 3, "load_more_groups": "/groups?page=1"})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/groups/") && strings.HasSuffix(p, "/members.json"):
		all := []map[string]any{
			{"id": 2, "username": "ada", "name": "Ada Lovelace", "email": trapEmail, "last_seen_at": "2026-01-01T00:00:00Z", "timezone": "Europe/London"},
			{"id": 3, "username": "bob", "name": "", "last_seen_at": "2026-01-01T00:00:00Z"},
			{"id": 4, "username": "cy", "name": "Cy Young"},
		}
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		end := min(off+limit, len(all))
		f.write(w, map[string]any{"members": all[min(off, len(all)):end], "owners": []any{}, "meta": map[string]any{"total": len(all), "limit": limit, "offset": off}})
	case r.Method == http.MethodGet && p == "/site/banner.json":
		if f.banner == 0 {
			f.write(w, map[string]any{})
			return
		}
		f.write(w, map[string]any{"key": f.banner, "html": "<p>x</p>"})
	case r.Method == http.MethodGet && p == "/search.json":
		f.search(w, r.URL.Query().Get("q"), r.URL.Query().Get("page"))
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/c/") && strings.HasSuffix(p, "/l/latest.json"):
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(p, "/c/"), "/l/latest.json"), "/")
		id, _ := strconv.ParseInt(parts[len(parts)-1], 10, 64)
		topics := []any{}
		if r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "0" {
			for i := len(f.topics) - 1; i >= 0; i-- {
				t := f.topics[i]
				if t.category == id && t.archetype != "private_message" {
					topics = append(topics, f.summary(t))
				}
			}
		}
		more := ""
		if len(topics) > 0 && r.URL.Query().Get("order") == "" {
			more = p + "?page=1"
		}
		f.write(w, map[string]any{
			"users":      []any{map[string]any{"id": 1, "username": fakeUser}, map[string]any{"id": 2, "username": "ada"}},
			"topic_list": map[string]any{"topics": topics, "more_topics_url": more, "per_page": 30},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/t/") && strings.HasSuffix(p, ".json"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/t/"), ".json"), 10, 64)
		t := f.topic(id)
		if t == nil {
			w.WriteHeader(http.StatusNotFound)
			f.write(w, map[string]any{"errors": []string{"not found"}})
			return
		}
		m := f.summary(t)
		if tags, ok := f.tagSets[id]; ok {
			list := []any{}
			for _, name := range tags {
				list = append(list, map[string]any{"name": name})
			}
			m["tags"] = list
		}
		if t.pinned {
			m["pinned_at"] = "2026-01-02T03:04:05.000Z"
		} else {
			m["pinned_at"] = nil
		}
		m["highest_post_number"] = 2
		m["details"] = map[string]any{"created_by": map[string]any{"username": "ada", "name": "Ada Lovelace"}}
		m["post_stream"] = map[string]any{"posts": []any{
			map[string]any{"id": id * 10, "post_number": 1, "cooked": t.cooked, "wiki": t.wiki, "username": "ada", "name": "Ada Lovelace"},
			map[string]any{"id": id*10 + 1, "post_number": 2, "cooked": "<p>" + trapReply + "</p>", "wiki": false, "username": "bob"},
		}}
		f.write(w, m)
	case r.Method == http.MethodPost && p == "/posts.json":
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.posts = append(f.posts, body)
		f.nextID++
		if tid, ok := body["topic_id"].(float64); ok {
			f.write(w, map[string]any{"id": f.nextID, "topic_id": int64(tid), "post_number": 3, "topic_slug": "x"})
			return
		}
		cat, _ := body["category"].(float64)
		t := &fakeTopic{id: f.nextID, title: body["title"].(string), category: int64(cat), archetype: "regular", visible: true, cooked: "<p>made</p>", author: fakeUser}
		f.topics = append(f.topics, t)
		f.write(w, map[string]any{"id": f.nextID * 10, "topic_id": t.id, "post_number": 1, "topic_slug": "made"})
	case r.Method == http.MethodPut && strings.HasSuffix(p, "/status.json"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/t/"), "/status.json"), 10, 64)
		var body map[string]string
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		t := f.topic(id)
		on := body["enabled"] == "true"
		switch body["status"] {
		case "closed":
			t.closed = on
		case "visible":
			t.visible = on
		}
		f.statuses = append(f.statuses, fmt.Sprintf("%d:%s=%s", id, body["status"], body["enabled"]))
		f.write(w, map[string]any{"success": "OK"})
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/t/-/"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/t/-/"), ".json"), 10, 64)
		var body struct {
			Tags []string `json:"tags"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.topic(id).tags = body.Tags
		f.write(w, map[string]any{"basic_topic": map[string]any{"id": id}})
	default:
		w.WriteHeader(http.StatusNotFound)
		f.write(w, map[string]any{"errors": []string{"no route " + p}})
	}
}

// search answers the wiki and pinned searches the plugin makes, a word search over titles, and an operator search that would reach private messages if the plugin passed it on.
func (f *fake) search(w http.ResponseWriter, q, page string) {
	var hits []*fakeTopic
	switch {
	case page != "" && page != "1":
	case q == "in:wiki in:first":
		for _, t := range f.topics {
			if t.wiki {
				hits = append(hits, t)
			}
		}
	case q == "in:pinned":
		for _, t := range f.topics {
			if t.pinned {
				hits = append(hits, t)
			}
		}
	case strings.Contains(q, "in:personal") || strings.Contains(q, "in:messages"):
		hits = []*fakeTopic{f.topic(17)}
	default:
		for _, t := range f.topics {
			for word := range strings.FieldsSeq(strings.ToLower(q)) {
				if strings.Contains(strings.ToLower(t.title), word) && !slices.Contains(hits, t) {
					hits = append(hits, t)
				}
			}
		}
	}
	posts, topics := []any{}, []any{}
	for _, t := range hits {
		posts = append(posts, map[string]any{"id": t.id * 10, "topic_id": t.id, "post_number": 1, "blurb": "Blurb of " + t.title, "username": "ada", "name": "Ada Lovelace"})
		topics = append(topics, f.summary(t))
	}
	f.write(w, map[string]any{"posts": posts, "topics": topics, "users": []any{}, "categories": []any{}, "tags": []any{}, "groups": []any{},
		"grouped_search_result": map[string]any{"more_full_page_results": nil, "term": q}})
}
