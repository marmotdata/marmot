package bookstack

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake is a small in-memory BookStack answering the requests the plugin makes, in the shapes BookStack's API docs (/api/docs) and its API controllers give: /api/system, /api/books and /api/books/{id} with its contents tree, /api/shelves and /api/shelves/{id}, /api/chapters/{id}, /api/pages with filters, /api/pages/{id} (GET, PUT, DELETE), POST /api/pages, /api/search and /api/search/book/{id}. Every answer also carries fields the plugin must never pass on: people's email addresses, page comments and a revision changelog.

const (
	fakeTokenID     = "tokenid"
	fakeTokenSecret = "tokensecret"
	fakePublic      = "http://wiki.public.test"
	// Text that must never reach the catalog.
	trapEmail     = "ada@private.example"
	trapComment   = "a comment that is never catalogued"
	trapChangelog = "revision note that is never catalogued"
)

type fakePage struct {
	id, book, chapter int64
	name, slug        string
	priority          int64
	draft, template   bool
	markdown, html    string
	editor            string
	tags              []map[string]any
	revisions         int64
	createdAt         string
	updatedAt         string
}

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	calls     []string
	rateLimit int
	failPage  int64
	noSystem  bool
	// hideContents answers as for a user who may see books but nothing in them.
	hideContents bool
	// hideBooks answers as for a user who may see shelves but no book.
	hideBooks bool
	// set holds the permissions set on items, by "kind/id"; an item without any inherits. refuse holds the statuses to answer with instead, by the start of the path.
	set    map[string]permissions
	refuse map[string]int
	// unlisted is how many items the search counts and does not list.
	unlisted int
	// roles are the wiki's roles beside Admin and Public, by ID, with what each may do.
	roles map[int][]string
	// people are how many are in each of those roles.
	people  map[int]int
	pages   []*fakePage
	deleted []int64
	created []map[string]any
	updates []map[string]any
	nextID  int64
}

var (
	ada   = map[string]any{"id": 2, "name": "Ada Lovelace", "slug": "ada-lovelace", "email": trapEmail}
	admin = map[string]any{"id": 1, "name": "Admin", "slug": "admin", "email": "admin@private.example"}
)

// viewAll is what BookStack gives a role that may view everything, among its other rights.
var viewAll = []string{"book-view-all", "bookshelf-view-all", "chapter-view-all", "page-create-own", "page-view-all"}

// permissions is what is set on one item: whether each role may view it, and what holds for the others, or nil to inherit.
type permissions struct {
	roles    map[int]bool
	fallback *bool
}

func (p permissions) answer() map[string]any {
	roles := []any{}
	for id, view := range p.roles {
		roles = append(roles, map[string]any{"role_id": id, "view": view, "create": false, "update": view, "delete": false, "role": map[string]any{"id": id, "display_name": "Role"}})
	}
	fallback := map[string]any{"inheriting": true, "view": nil, "create": nil, "update": nil, "delete": nil}
	if p.fallback != nil {
		fallback = map[string]any{"inheriting": false, "view": *p.fallback, "create": false, "update": false, "delete": false}
	}
	return map[string]any{"owner": ada, "role_permissions": roles, "fallback_permissions": fallback}
}

const fakeTime = "2026-01-02T03:04:05.000000Z"

func newFake(t *testing.T) *fake {
	f := &fake{t: t, nextID: 100, set: map[string]permissions{}, refuse: map[string]int{}, roles: map[int][]string{2: viewAll, 4: viewAll}, people: map[int]int{2: 5, 4: 5}}
	f.pages = []*fakePage{
		// In chapter 2 of book 1: links to page 11 by permalink, to page 12 by its public address, to a page outside the run and elsewhere.
		{id: 10, book: 1, chapter: 2, name: "Deploying orders", slug: "deploying-orders", priority: 1, editor: "markdown",
			markdown: "# Deploy\n\nRun the script. See [loose](/link/11).",
			html:     `<h1 id="bkmrk-deploy">Deploy</h1><p id="bkmrk-run">Run the script. See <a href="` + fakePublic + `/link/11">loose</a>, <a href="` + fakePublic + `/books/handbook/page/wysiwyg-page">wysiwyg</a>, <a href="` + fakePublic + `/link/99">gone</a> and <a href="https://elsewhere.test/link/12">elsewhere</a>.</p>`,
			tags:     []map[string]any{{"name": "kind", "value": "runbook", "order": 0}}},
		{id: 11, book: 1, name: "Loose page", slug: "loose-page", priority: 3, editor: "wysiwyg2024", html: `<p>Outside any chapter.</p><p class="callout info">Mind the gap.</p>`},
		{id: 12, book: 1, name: "WYSIWYG page", slug: "wysiwyg-page", priority: 4, editor: "wysiwyg2024", html: `<h2>Overview</h2><p>Some <strong>bold</strong> text.</p><pre><code class="language-sql">select 1;</code></pre>`},
		{id: 13, book: 1, name: "My draft", slug: "", priority: 5, draft: true, editor: "markdown", markdown: "draft text", html: "<p>draft text</p>"},
		{id: 14, book: 1, name: "Page template", slug: "page-template", priority: 6, template: true, editor: "markdown", markdown: "template", html: "<p>template</p>"},
		{id: 20, book: 3, name: "Other book page", slug: "other-page", priority: 1, editor: "markdown", markdown: "Other.", html: "<p>Other.</p>"},
	}
	for _, p := range f.pages {
		p.revisions = 1
		p.createdAt, p.updatedAt = fakeTime, fakeTime
		if p.markdown != "" && p.html == "" {
			p.html = "<p>" + p.markdown + "</p>"
		}
	}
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
	c := pluginsdk.RawConfig{"url": f.url(), "token_id": fakeTokenID, "token_secret": fakeTokenSecret}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) toolConfig() pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"books": []any{"handbook"}}})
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

func (f *fake) page(id int64) *fakePage {
	for _, p := range f.pages {
		if p.id == id {
			return p
		}
	}
	return nil
}

func (f *fake) write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) fail(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	f.write(w, map[string]any{"error": map[string]any{"code": code, "message": msg}})
}

var fakeBooks = []map[string]any{
	{"id": 1, "name": "Handbook", "slug": "handbook", "description": "How we work.", "tags": []any{map[string]any{"name": "team", "value": "orders", "order": 0}, map[string]any{"name": "core", "value": "", "order": 1}}, "owner": ada},
	{"id": 3, "name": "Other", "slug": "other", "description": "", "tags": []any{}, "owner": admin},
}

func bookSlug(id int64) string {
	for _, b := range fakeBooks {
		if int64(b["id"].(int)) == id {
			return b["slug"].(string)
		}
	}
	return ""
}

func (f *fake) pageItem(p *fakePage) map[string]any {
	item := map[string]any{"id": p.id, "name": p.name, "slug": p.slug, "book_id": p.book, "draft": p.draft, "template": p.template, "priority": p.priority,
		"created_at": p.createdAt, "updated_at": p.updatedAt, "url": fakePublic + "/books/" + bookSlug(p.book) + "/page/" + p.slug, "book_slug": bookSlug(p.book),
		"owned_by": 1, "created_by": 1, "updated_by": 2, "revision_count": p.revisions, "editor": p.editor}
	if p.chapter != 0 {
		item["chapter_id"] = p.chapter
	} else {
		item["chapter_id"] = nil
	}
	return item
}

func (f *fake) pageRead(p *fakePage) map[string]any {
	r := f.pageItem(p)
	tags := []any{}
	for _, t := range p.tags {
		tags = append(tags, t)
	}
	r["type"] = "page"
	r["created_by"], r["updated_by"], r["owned_by"] = admin, ada, ada
	r["html"], r["raw_html"], r["markdown"], r["tags"] = p.html, p.html, p.markdown, tags
	r["comments"] = map[string]any{"active": []any{map[string]any{"html": "<p>" + trapComment + "</p>", "created_by": ada}}, "archived": []any{}}
	r["current_revision"] = map[string]any{"changelog": trapChangelog}
	return r
}

func (f *fake) book(id int64) map[string]any {
	for _, b := range fakeBooks {
		if int64(b["id"].(int)) != id {
			continue
		}
		contents := []any{}
		if id == 1 {
			var chapterPages []any
			for _, p := range f.pages {
				if p.book == 1 && p.chapter == 2 {
					chapterPages = append(chapterPages, f.pageItem(p))
				}
			}
			contents = append(contents, map[string]any{"id": 2, "type": "chapter", "name": "Runbooks", "slug": "runbooks", "book_id": 1, "priority": 2, "pages": chapterPages, "url": fakePublic + "/books/handbook/chapter/runbooks"})
		}
		for _, p := range f.pages {
			if p.book == id && p.chapter == 0 {
				item := f.pageItem(p)
				item["type"] = "page"
				contents = append(contents, item)
			}
		}
		if f.hideContents {
			contents = []any{}
		}
		return map[string]any{"id": id, "type": "book", "name": b["name"], "slug": b["slug"], "description": b["description"], "description_html": "<p>" + b["description"].(string) + "</p>",
			"tags": b["tags"], "created_at": fakeTime, "updated_at": fakeTime, "created_by": admin, "updated_by": admin, "owned_by": b["owner"], "contents": contents,
			"shelves": []any{map[string]any{"id": 5, "name": "Engineering", "slug": "engineering"}}}
	}
	return nil
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Token "+fakeTokenID+":"+fakeTokenSecret {
		f.fail(w, http.StatusUnauthorized, "The secret provided for the given used API token is incorrect")
		return
	}
	if f.rateLimit > 0 {
		f.rateLimit--
		w.Header().Set("Retry-After", "7")
		f.fail(w, http.StatusTooManyRequests, "Too Many Attempts.")
		return
	}
	p := r.URL.Path
	q := r.URL.Query()
	idOf := func(prefix string) int64 {
		id, _ := strconv.ParseInt(strings.TrimPrefix(p, prefix), 10, 64)
		return id
	}
	for prefix, code := range f.refuse {
		if strings.HasPrefix(p, prefix) {
			f.fail(w, code, "refused")
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/content-permissions/"):
		f.write(w, f.set[strings.TrimPrefix(p, "/api/content-permissions/")].answer())
	case r.Method == http.MethodGet && p == "/api/search":
		if q.Get("query") != "{is_restricted}" {
			f.fail(w, http.StatusBadRequest, "the fake knows no such search")
			return
		}
		data := []any{}
		for _, k := range slices.Sorted(maps.Keys(f.set)) {
			if kind, id, _ := strings.Cut(k, "/"); f.set[k].fallback != nil || len(f.set[k].roles) > 0 {
				n, _ := strconv.Atoi(id)
				data = append(data, map[string]any{"id": n, "type": kind, "name": k, "preview_html": map[string]any{"name": k, "content": trapComment}})
			}
		}
		total, count, page := len(data)+f.unlisted, 0, 0
		count, _ = strconv.Atoi(q.Get("count"))
		page, _ = strconv.Atoi(q.Get("page"))
		from := min((page-1)*count, len(data))
		f.write(w, map[string]any{"data": data[from:min(from+count, len(data))], "total": total})
	case r.Method == http.MethodGet && p == "/api/roles":
		data := []any{map[string]any{"id": 1, "display_name": "Admin", "system_name": "admin"}, map[string]any{"id": 3, "display_name": "Public", "system_name": "public"}}
		for id := range f.roles {
			data = append(data, map[string]any{"id": id, "display_name": "Role", "system_name": "", "users_count": f.people[id]})
		}
		f.listing(w, q, data)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/roles/"):
		id := idOf("/api/roles/")
		f.write(w, map[string]any{"id": id, "display_name": "Role", "permissions": f.roles[int(id)], "users": []any{ada}})
	case r.Method == http.MethodGet && p == "/api/system":
		if f.noSystem {
			f.fail(w, http.StatusNotFound, "not found")
			return
		}
		f.write(w, map[string]any{"version": "v26.12.1", "instance_id": "x", "app_name": "BookStack", "base_url": fakePublic})
	case r.Method == http.MethodGet && p == "/api/books":
		data := []any{}
		for _, b := range fakeBooks {
			if f.hideBooks {
				break
			}
			if s := q.Get("filter[slug]"); s != "" && s != b["slug"] {
				continue
			}
			data = append(data, map[string]any{"id": b["id"], "name": b["name"], "slug": b["slug"], "description": b["description"], "created_by": 1, "owned_by": 1})
		}
		f.listing(w, q, data)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/books/"):
		b := f.book(idOf("/api/books/"))
		if b == nil {
			f.fail(w, http.StatusNotFound, "Book not found")
			return
		}
		f.write(w, b)
	case r.Method == http.MethodGet && p == "/api/shelves":
		f.listing(w, q, []any{map[string]any{"id": 5, "name": "Engineering", "slug": "engineering"}, map[string]any{"id": 6, "name": "Archive", "slug": "archive"}})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/shelves/"):
		id := idOf("/api/shelves/")
		books := []any{map[string]any{"id": 1, "name": "Handbook", "slug": "handbook"}, map[string]any{"id": 3, "name": "Other", "slug": "other"}}
		name, slug := "Engineering", "engineering"
		if id == 6 {
			books, name, slug = []any{map[string]any{"id": 3, "name": "Other", "slug": "other"}}, "Archive", "archive"
		}
		f.write(w, map[string]any{"id": id, "name": name, "slug": slug, "description": "Shelf " + name + ".", "tags": []any{}, "books": books,
			"created_at": fakeTime, "updated_at": fakeTime, "created_by": ada, "updated_by": ada, "owned_by": ada})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/chapters/"):
		f.write(w, map[string]any{"id": 2, "type": "chapter", "book_id": 1, "name": "Runbooks", "slug": "runbooks", "description": "Step by step.", "priority": 2,
			"tags": []any{map[string]any{"name": "ops", "value": "", "order": 0}}, "created_at": fakeTime, "updated_at": fakeTime, "created_by": admin, "updated_by": admin, "owned_by": admin, "book_slug": "handbook", "pages": []any{}})
	case r.Method == http.MethodGet && p == "/api/pages":
		data := []any{}
		book, _ := strconv.ParseInt(q.Get("filter[book_id]"), 10, 64)
		from, _ := time.Parse(time.DateTime, q.Get("filter[updated_at:gte]"))
		sorted := slices.Clone(f.pages)
		slices.SortStableFunc(sorted, func(a, b *fakePage) int { return strings.Compare(a.updatedAt, b.updatedAt) })
		for _, pg := range sorted {
			u, _ := time.Parse(time.RFC3339Nano, pg.updatedAt)
			if (book != 0 && pg.book != book) || u.Before(from) {
				continue
			}
			data = append(data, f.pageItem(pg))
		}
		f.listing(w, q, data)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/pages/"):
		id := idOf("/api/pages/")
		pg := f.page(id)
		if pg == nil || id == f.failPage {
			f.fail(w, http.StatusNotFound, "Page not found")
			return
		}
		f.write(w, f.pageRead(pg))
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/api/pages/"):
		pg := f.page(idOf("/api/pages/"))
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.updates = append(f.updates, body)
		if md, ok := body["markdown"].(string); ok {
			pg.markdown, pg.html, pg.editor = md, "<p>"+md+"</p>", "markdown"
		}
		if h, ok := body["html"].(string); ok {
			pg.html, pg.markdown, pg.editor = h, "", "wysiwyg2024"
		}
		if n, ok := body["name"].(string); ok {
			pg.name = n
		}
		pg.revisions++
		pg.updatedAt = "2026-02-02T03:04:05.000000Z"
		f.write(w, f.pageRead(pg))
	case r.Method == http.MethodPost && p == "/api/pages":
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.created = append(f.created, body)
		f.nextID++
		pg := &fakePage{id: f.nextID, book: 1, name: body["name"].(string), slug: "created", markdown: body["markdown"].(string), editor: "markdown", revisions: 1, createdAt: fakeTime, updatedAt: fakeTime}
		if ch, ok := body["chapter_id"].(float64); ok {
			pg.chapter = int64(ch)
		}
		pg.html = "<p>" + pg.markdown + "</p>"
		f.pages = append(f.pages, pg)
		f.write(w, f.pageRead(pg))
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/pages/"):
		id := idOf("/api/pages/")
		f.deleted = append(f.deleted, id)
		f.pages = slices.DeleteFunc(f.pages, func(pg *fakePage) bool { return pg.id == id })
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/search/book/"):
		id := idOf("/api/search/book/")
		data := []any{}
		for _, pg := range f.pages {
			if pg.book == id {
				hit := map[string]any{"id": pg.id, "type": "page", "name": pg.name, "slug": pg.slug, "book_id": pg.book, "draft": pg.draft, "tags": pg.tags,
					"book":         map[string]any{"id": pg.book, "name": "Handbook", "slug": bookSlug(pg.book)},
					"preview_html": map[string]any{"name": pg.name, "content": "<strong>" + pg.name + "</strong> preview"}, "created_by": ada}
				if pg.chapter != 0 {
					hit["chapter_id"], hit["chapter"] = pg.chapter, map[string]any{"id": pg.chapter, "name": "Runbooks", "slug": "runbooks"}
				}
				data = append(data, hit)
			}
		}
		f.write(w, map[string]any{"data": data, "total": len(data)})
	default:
		f.fail(w, http.StatusNotFound, "no route "+r.Method+" "+p)
	}
}

// listing answers a list endpoint, honouring count and offset.
func (f *fake) listing(w http.ResponseWriter, q url.Values, data []any) {
	off, _ := strconv.Atoi(q.Get("offset"))
	count, _ := strconv.Atoi(q.Get("count"))
	if count == 0 {
		count = 100
	}
	end := min(off+count, len(data))
	f.write(w, map[string]any{"data": data[min(off, len(data)):end], "total": len(data)})
}
