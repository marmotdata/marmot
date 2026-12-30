package wikijs

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakePage is a page in the fake wiki. Its shape follows the Page type of the Wiki.js 2 GraphQL schema; the email fields are privacy traps the plugin must never ask for.
type fakePage struct {
	ID           int64
	Path         string
	Locale       string
	Title        string
	Description  string
	ContentType  string
	Editor       string
	Published    bool
	Private      bool
	CreatedAt    string
	UpdatedAt    string
	Author       string
	AuthorEmail  string
	Creator      string
	CreatorEmail string
	Tags         []string
	Content      string
	ScriptCSS    string
	PublishStart string
	Links        []string
}

const fakeKey = "fake-api-key"

type fakeGroup struct {
	id, users int
	perms     []string
	rules     []map[string]any
}

func rule(match, path string, deny bool, locales ...string) map[string]any {
	return map[string]any{"match": match, "path": path, "deny": deny, "roles": []string{"read:pages", "read:assets"}, "locales": nonNil(locales)}
}

func readers(id, users int, rules ...map[string]any) fakeGroup {
	return fakeGroup{id: id, users: users, perms: []string{"read:pages", "read:assets"}, rules: rules}
}

// wikiGroups are Wiki.js's own two groups, a staff group that sees the whole wiki and the group of Marmot's API key, which has nobody in it.
func wikiGroups(more ...fakeGroup) []fakeGroup {
	return append([]fakeGroup{
		{id: 1, users: 2, perms: []string{"manage:system"}}, {id: 2, users: 1},
		readers(3, 20, rule("START", "", false)), readers(4, 0, rule("START", "", false)),
	}, more...)
}

// fake is a Wiki.js 2 GraphQL endpoint holding a small wiki, answering the queries and mutations the plugin sends.
type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	pages   map[int64]*fakePage
	nextID  int64
	queries []string
	// titleForbidden makes site.config answer Forbidden, as for a key without manage:system.
	titleForbidden bool
	// failSingle makes every page read fail as Forbidden.
	failSingle bool
	// groups are the wiki's groups with how many people each has. groupsError answers for them when set.
	groups      []fakeGroup
	groupsError map[string]any
	updates     []map[string]any
	deleted     []int64
	clock       time.Time
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, pages: map[int64]*fakePage{}, nextID: 10, groups: wikiGroups(), clock: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	add := func(p *fakePage) { f.pages[p.ID] = p }
	add(&fakePage{ID: 1, Path: "home", Locale: "en", Title: "Home", Description: "Start here", ContentType: "html", Editor: "ckeditor", Published: true,
		CreatedAt: "2026-11-01T09:00:00.000Z", UpdatedAt: "2026-11-02T09:00:00.000Z", Author: "Ada Lovelace", AuthorEmail: "ada@private.example", Creator: "Grace Hopper", CreatorEmail: "grace@private.example",
		Content: `<h2>Welcome</h2><p>Read the <a href="/en/engineering/runbooks">runbooks</a> first.</p><script>alert(1)</script>`, Links: []string{"en/engineering/runbooks"}})
	add(&fakePage{ID: 2, Path: "engineering/runbooks", Locale: "en", Title: "Runbooks", Description: "All runbooks", ContentType: "markdown", Editor: "markdown", Published: true,
		CreatedAt: "2026-11-01T10:00:00.000Z", UpdatedAt: "2026-11-03T10:00:00.000Z", Author: "Ada Lovelace", AuthorEmail: "ada@private.example", Creator: "Ada Lovelace", CreatorEmail: "ada@private.example",
		Tags: []string{"runbook", "ops"}, Content: "# Runbooks\n\nSee [deploy](/en/engineering/runbooks/deploy).", ScriptCSS: ".x{color:red}", Links: []string{"en/engineering/runbooks/deploy", "en/drafts/salary"}})
	add(&fakePage{ID: 3, Path: "engineering/runbooks/deploy", Locale: "en", Title: "Deploy", ContentType: "markdown", Editor: "markdown", Published: true,
		CreatedAt: "2026-11-01T11:00:00.000Z", UpdatedAt: "2026-11-01T11:00:00.000Z", Author: "Ada Lovelace", Creator: "Ada Lovelace", Content: "Run make deploy."})
	add(&fakePage{ID: 4, Path: "drafts/salary", Locale: "en", Title: "Salary review", ContentType: "markdown", Editor: "markdown", Published: false,
		CreatedAt: "2026-11-01T12:00:00.000Z", UpdatedAt: "2026-11-01T12:00:00.000Z", Author: "Ada Lovelace", Creator: "Ada Lovelace", Content: "secret salary numbers"})
	add(&fakePage{ID: 5, Path: "private/notes", Locale: "en", Title: "Private notes", ContentType: "markdown", Editor: "markdown", Published: true, Private: true,
		CreatedAt: "2026-11-01T13:00:00.000Z", UpdatedAt: "2026-11-01T13:00:00.000Z", Author: "Ada Lovelace", Creator: "Ada Lovelace", Content: "private text"})
	add(&fakePage{ID: 6, Path: "accueil", Locale: "fr", Title: "Accueil", ContentType: "markdown", Editor: "markdown", Published: true,
		CreatedAt: "2026-11-01T14:00:00.000Z", UpdatedAt: "2026-11-01T14:00:00.000Z", Author: "Ada Lovelace", Creator: "Ada Lovelace", Content: "Bonjour."})
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL, "api_key": fakeKey}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) toolConfig() pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"paths": []any{"engineering", "drafts"}, "write_paths": []any{"engineering/runbooks"}}})
}

func (f *fake) host() string { return strings.TrimPrefix(f.srv.URL, "http://") }

// touch moves the fake clock on and stamps a page as changed.
func (f *fake) touch(p *fakePage) {
	f.clock = f.clock.Add(time.Millisecond)
	if now := time.Now().UTC(); now.After(f.clock) {
		f.clock = now
	}
	p.UpdatedAt = f.clock.Format("2006-01-02T15:04:05.000Z")
}

var (
	aliasPattern  = regexp.MustCompile(`p(\d+): single\(id: (\d+)\) \{((?:[^{}]|\{[^{}]*\})*)\}`)
	groupPattern  = regexp.MustCompile(`g(\d+): single\(id: (\d+)\)`)
	limitPattern  = regexp.MustCompile(`list\(limit:`)
	fieldsPattern = regexp.MustCompile(`singleByPath\(path: \$path, locale: \$locale\) \{ (.*) \} \} \}`)
)

type gqlReq struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
		http.NotFound(w, r)
		return
	}
	var req gqlReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	f.queries = append(f.queries, req.Query)
	authed := r.Header.Get("Authorization") == "Bearer "+fakeKey
	q := req.Query
	write := func(data any, errs ...map[string]any) {
		out := map[string]any{"data": data}
		if len(errs) > 0 {
			out["errors"] = errs
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	wikiErr := func(msg string, code int) map[string]any {
		return map[string]any{"message": msg, "extensions": map[string]any{"code": "INTERNAL_SERVER_ERROR", "exception": map[string]any{"code": code, "stacktrace": []string{"trap stack"}}}}
	}
	switch {
	case strings.Contains(q, "users { profile"):
		if !authed {
			write(map[string]any{"users": map[string]any{"profile": nil}}, wikiErr("You must be authenticated to access this resource.", 1019))
			return
		}
		write(map[string]any{"users": map[string]any{"profile": map[string]any{"id": 1}}})
	case strings.Contains(q, "groups {") && f.groupsError != nil:
		write(map[string]any{"groups": nil}, f.groupsError)
	case strings.Contains(q, "groups { list {"):
		var out []map[string]any
		for _, g := range f.groups {
			out = append(out, map[string]any{"id": g.id, "userCount": g.users})
		}
		write(map[string]any{"groups": map[string]any{"list": out}})
	case strings.Contains(q, "groups {"):
		res := map[string]any{}
		for _, m := range groupPattern.FindAllStringSubmatch(q, -1) {
			for _, g := range f.groups {
				if fmt.Sprint(g.id) == m[2] {
					res["g"+m[1]] = map[string]any{"id": g.id, "permissions": nonNil(g.perms), "pageRules": nonNilMaps(g.rules)}
				}
			}
		}
		write(map[string]any{"groups": res})
	case strings.Contains(q, "site { config"):
		if f.titleForbidden || !authed {
			write(map[string]any{"site": map[string]any{"config": nil}}, map[string]any{"message": "Forbidden"})
			return
		}
		write(map[string]any{"site": map[string]any{"config": map[string]any{"title": "Acme Wiki"}}})
	case strings.Contains(q, "list(orderBy: ID)"):
		write(map[string]any{"pages": map[string]any{"list": f.list(false)}})
	case limitPattern.MatchString(q):
		write(map[string]any{"pages": map[string]any{"list": f.list(true)}})
	case strings.Contains(q, "links(locale"):
		locale, _ := req.Variables["locale"].(string)
		var out []map[string]any
		for _, p := range f.sorted() {
			if p.Locale == locale {
				out = append(out, map[string]any{"id": p.ID, "links": nonNil(p.Links)})
			}
		}
		write(map[string]any{"pages": map[string]any{"links": out}})
	case strings.Contains(q, ": single(id:"):
		res := map[string]any{}
		var errs []map[string]any
		for _, m := range aliasPattern.FindAllStringSubmatch(q, -1) {
			var id int64
			_, _ = fmt.Sscan(m[2], &id)
			p := f.pages[id]
			switch {
			case f.failSingle || !authed:
				res["p"+m[1]] = nil
				errs = append(errs, wikiErr("You are not authorized to view this page.", 6013))
			case p == nil:
				res["p"+m[1]] = nil
				errs = append(errs, wikiErr("This page does not exist.", 6003))
			default:
				res["p"+m[1]] = f.render(p, m[3])
			}
		}
		write(map[string]any{"pages": res}, errs...)
	case strings.Contains(q, "singleByPath"):
		path, _ := req.Variables["path"].(string)
		locale, _ := req.Variables["locale"].(string)
		fields := fieldsPattern.FindStringSubmatch(q)
		for _, p := range f.pages {
			if p.Path == path && p.Locale == locale {
				write(map[string]any{"pages": map[string]any{"singleByPath": f.render(p, fields[1])}})
				return
			}
		}
		write(map[string]any{"pages": map[string]any{"singleByPath": nil}}, wikiErr("This page does not exist.", 6003))
	case strings.Contains(q, "single(id: $id)"):
		id := int64(req.Variables["id"].(float64))
		p := f.pages[id]
		if p == nil {
			write(map[string]any{"pages": map[string]any{"single": nil}}, wikiErr("This page does not exist.", 6003))
			return
		}
		write(map[string]any{"pages": map[string]any{"single": f.render(p, q)}})
	case strings.Contains(q, "search(query"):
		word, _ := req.Variables["query"].(string)
		var out []map[string]any
		for _, p := range f.sorted() {
			if p.Published && (strings.Contains(strings.ToLower(p.Title), strings.ToLower(word)) || strings.Contains(p.Path, strings.ToLower(word))) {
				out = append(out, map[string]any{"id": fmt.Sprint(p.ID), "title": p.Title, "description": p.Description, "path": p.Path, "locale": p.Locale})
			}
		}
		write(map[string]any{"pages": map[string]any{"search": map[string]any{"results": nonNilMaps(out)}}})
	case strings.Contains(q, "update(id:"):
		v := req.Variables
		f.updates = append(f.updates, v)
		p := f.pages[int64(v["id"].(float64))]
		p.Content, p.Title, p.Description = v["content"].(string), v["title"].(string), v["description"].(string)
		f.touch(p)
		write(map[string]any{"pages": map[string]any{"update": map[string]any{"responseResult": map[string]any{"succeeded": true, "errorCode": 0, "message": "ok"}, "page": map[string]any{"id": p.ID, "updatedAt": p.UpdatedAt}}}})
	case strings.Contains(q, "create(content:"):
		v := req.Variables
		for _, p := range f.pages {
			if p.Path == v["path"] && p.Locale == v["locale"] {
				write(map[string]any{"pages": map[string]any{"create": map[string]any{"responseResult": map[string]any{"succeeded": false, "errorCode": 6002, "message": "Cannot create this page because an entry already exists at the same path."}}}})
				return
			}
		}
		f.nextID++
		var tags []string
		for _, t := range v["tags"].([]any) {
			tags = append(tags, t.(string))
		}
		p := &fakePage{ID: f.nextID, Path: v["path"].(string), Locale: v["locale"].(string), Title: v["title"].(string), Description: v["description"].(string),
			ContentType: "markdown", Editor: "markdown", Published: true, Tags: tags, Content: v["content"].(string), Author: "API", Creator: "API"}
		f.touch(p)
		p.CreatedAt = p.UpdatedAt
		f.pages[p.ID] = p
		write(map[string]any{"pages": map[string]any{"create": map[string]any{"responseResult": map[string]any{"succeeded": true, "errorCode": 0, "message": "ok"}, "page": map[string]any{"id": p.ID, "updatedAt": p.UpdatedAt}}}})
	case strings.Contains(q, "delete(id:"):
		id := int64(req.Variables["id"].(float64))
		f.deleted = append(f.deleted, id)
		delete(f.pages, id)
		write(map[string]any{"pages": map[string]any{"delete": map[string]any{"responseResult": map[string]any{"succeeded": true, "errorCode": 0, "message": "ok"}}}})
	default:
		f.t.Errorf("the fake got a query it does not know: %s", q)
		write(nil, map[string]any{"message": "unknown query"})
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMaps(s []map[string]any) []map[string]any {
	if s == nil {
		return []map[string]any{}
	}
	return s
}

func (f *fake) sorted() []*fakePage {
	var out []*fakePage
	for _, p := range f.pages {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (f *fake) list(byUpdated bool) []map[string]any {
	pages := f.sorted()
	if byUpdated {
		sort.SliceStable(pages, func(i, j int) bool { return pages[i].UpdatedAt > pages[j].UpdatedAt })
	}
	var out []map[string]any
	for _, p := range pages {
		out = append(out, map[string]any{"id": p.ID, "path": p.Path, "locale": p.Locale, "title": p.Title, "isPublished": p.Published, "isPrivate": p.Private,
			"createdAt": p.CreatedAt, "updatedAt": p.UpdatedAt, "tags": nonNil(p.Tags)})
	}
	return out
}

// render answers a page with the fields a query asks for, as Wiki.js does.
func (f *fake) render(p *fakePage, fields string) map[string]any {
	tags := []map[string]any{}
	for _, t := range p.Tags {
		tags = append(tags, map[string]any{"tag": t})
	}
	all := map[string]any{
		"id": p.ID, "path": p.Path, "locale": p.Locale, "title": p.Title, "description": p.Description, "contentType": p.ContentType, "editor": p.Editor,
		"isPublished": p.Published, "isPrivate": p.Private, "createdAt": p.CreatedAt, "updatedAt": p.UpdatedAt, "authorName": p.Author, "creatorName": p.Creator,
		"authorEmail": p.AuthorEmail, "creatorEmail": p.CreatorEmail, "content": p.Content, "scriptCss": p.ScriptCSS, "scriptJs": "",
		"publishStartDate": p.PublishStart, "publishEndDate": "", "tags": tags,
	}
	out := map[string]any{}
	for k, v := range all {
		if regexp.MustCompile(`\b` + k + `\b`).MatchString(fields) {
			out[k] = v
		}
	}
	return out
}
