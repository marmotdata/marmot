package gitbook

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const testToken = "gb_api_0a1b2c3d4e5f60718293a4b5c6d7e8f9"

// Privacy traps the fake puts where GitBook does: a member's email and photo, a share-link token in a published address, a person mentioned in a page and a comment the plugin must never ask for.
const (
	trapEmail   = "ada@private.example"
	trapToken   = "SECRET-SHARE-TOKEN"
	trapComment = "Secret launch date is 3 March"
	trapUserID  = "trapUser42"
)

type recorded struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   map[string]any
}

// fake is a GitBook REST API fake, shaped after GitBook's published OpenAPI description (https://api.gitbook.com/openapi.json, version 0.0.1-beta): lists as {items, next: {page}}, errors as {error: {code, message}}, page documents as JSON documents of blocks, inlines and leaves.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// fail maps a path to the status it answers with, once per entry in the count.
	fail   map[string][]int
	routes map[string]any
	// crs holds change requests by ID; writes change them.
	crs    map[string]map[string]any
	nextCR int
	// before runs under the lock before each request is answered; tests use it to change what the fake serves.
	before func(path string)
}

func text(s string, marks ...string) map[string]any {
	ms := []any{}
	for _, m := range marks {
		ms = append(ms, map[string]any{"object": "mark", "type": m})
	}
	return map[string]any{"object": "text", "leaves": []any{map[string]any{"object": "leaf", "text": s, "marks": ms}}}
}

func block(kind string, nodes ...any) map[string]any {
	return map[string]any{"object": "block", "type": kind, "data": map[string]any{}, "nodes": nodes}
}

func pageLinkNode(label, page, space string) map[string]any {
	ref := map[string]any{"kind": "page", "page": page}
	if space != "" {
		ref["space"] = space
	}
	return map[string]any{"object": "inline", "type": "link", "data": map[string]any{"ref": ref}, "nodes": []any{text(label)}}
}

func doc(nodes ...any) map[string]any {
	return map[string]any{"object": "document", "data": map[string]any{}, "nodes": nodes}
}

func pageDoc(id, title, path, description string, document map[string]any) map[string]any {
	return map[string]any{
		"id": id, "title": title, "type": "document", "kind": "sheet", "path": path, "slug": path, "description": description,
		"createdAt": "2026-01-02T10:00:00.000Z", "updatedAt": "2026-11-20T09:00:00.000Z",
		"urls":     map[string]any{"app": "https://app.gitbook.com/o/org1/s/sp1/" + path},
		"document": document,
	}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string][]int{}, crs: map[string]map[string]any{}, nextCR: 7}
	gitbookUser := map[string]any{"object": "user", "id": trapUserID, "displayName": "Ada Lovelace", "email": trapEmail, "photoURL": "https://photos.example/" + trapEmail}
	space := func(id, title, parent, visibility, published string, git map[string]any) map[string]any {
		s := map[string]any{
			"object": "space", "id": id, "title": title, "emoji": "1f4d8", "organization": "org1", "visibility": visibility,
			"revision": "rev-" + id + "-1", "createdAt": "2025-05-01T08:00:00.000Z", "updatedAt": "2026-12-01T08:00:00.000Z",
			"comments": 3, "changeRequests": 4, "changeRequestsOpen": 1, "changeRequestsDraft": 0, "language": "en", "editMode": "live", "defaultLevel": "inherit",
			"urls": map[string]any{"location": "https://api.gitbook.com/v1/spaces/" + id, "app": "https://app.gitbook.com/o/org1/s/" + id + "/", "published": published},
		}
		if parent != "" {
			s["parent"] = parent
		}
		if git != nil {
			s["gitSync"] = git
		}
		return s
	}
	welcome := doc(
		block("heading-1", text("Welcome")),
		block("paragraph", text("Read the "), text("setup guide", "bold"), text(" first, then "), pageLinkNode("deploy", "p3", ""), text(".")),
		block("paragraph", text("Ask "), map[string]any{"object": "inline", "type": "mention", "data": map[string]any{"ref": map[string]any{"kind": "user", "user": trapUserID}}}, text(" for access.")),
		map[string]any{"object": "block", "type": "list-unordered", "data": map[string]any{}, "nodes": []any{
			block("list-item", block("paragraph", text("Laptop"))),
			block("list-item", block("paragraph", text("Badge"))),
		}},
		map[string]any{"object": "block", "type": "code", "data": map[string]any{"syntax": "bash"}, "nodes": []any{
			block("code-line", text("make setup")),
		}},
	)
	f.routes = map[string]any{
		"/orgs": map[string]any{"items": []any{
			map[string]any{"object": "organization", "id": "org1", "title": "Acme", "type": "business", "createdAt": "2024-03-01T09:00:00.000Z", "emailDomains": []any{"private.example"}, "urls": map[string]any{"app": "https://app.gitbook.com/o/org1/"}},
		}},
		"/orgs/org1/collections": map[string]any{"items": []any{
			map[string]any{"object": "collection", "id": "col1", "title": "Engineering", "description": "How we build things", "organization": "org1", "defaultLevel": "read", "urls": map[string]any{"app": "https://app.gitbook.com/o/org1/c/col1/"}},
			map[string]any{"object": "collection", "id": "col2", "title": "Runbooks", "organization": "org1", "parent": "col1", "defaultLevel": "inherit", "urls": map[string]any{"app": "https://app.gitbook.com/o/org1/c/col2/"}},
		}},
		// The spaces list comes in two pages, to exercise next.page.
		"/orgs/org1/spaces": map[string]any{"items": []any{
			space("sp1", "Handbook", "col1", "public", "https://acme.gitbook.io/handbook?ref="+trapToken, map[string]any{"repoName": "acme/handbook", "installationProvider": "github", "installationStatus": "active", "installationId": "inst1", "url": "https://github.com/acme/handbook/tree/main/docs"}),
		}, "next": map[string]any{"page": "p2"}},
		"/orgs/org1/spaces?page=p2": map[string]any{"items": []any{
			space("sp2", "On-call", "col2", "share-link", "https://acme.gitbook.io/oncall/"+trapToken, nil),
			func() map[string]any {
				s := space("sp3", "Old", "", "private", "", nil)
				s["deletedAt"] = "2026-01-01T00:00:00.000Z"
				return s
			}(),
		}},
		"/orgs/org1/members": map[string]any{"items": []any{
			map[string]any{"object": "member", "id": trapUserID, "role": "admin", "user": gitbookUser, "joinedAt": "2024-01-01T00:00:00.000Z", "sso": false, "spaces": 3, "teams": 1, "sites": 1},
			map[string]any{"object": "member", "id": "u2", "role": "editor", "user": map[string]any{"object": "user", "id": "u2", "displayName": "Grace Hopper", "email": "grace@private.example"}, "joinedAt": "2024-01-01T00:00:00.000Z"},
			map[string]any{"object": "member", "id": "bot", "role": "editor", "serviceAccount": true, "user": map[string]any{"object": "user", "id": "bot", "displayName": "CI bot"}},
		}},
		"/orgs/org1/sites": map[string]any{"items": []any{
			map[string]any{"object": "site", "id": "site1", "title": "Acme docs", "type": "premium", "visibility": "public", "published": true, "createdAt": "2025-06-01T00:00:00.000Z", "urls": map[string]any{"app": "https://app.gitbook.com/o/org1/sites/site1", "published": "https://docs.acme.example/?token=" + trapToken}},
			map[string]any{"object": "site", "id": "site2", "title": "Partner portal", "type": "ultimate", "visibility": "share-link", "published": true, "createdAt": "2025-07-01T00:00:00.000Z", "urls": map[string]any{"app": "https://app.gitbook.com/o/org1/sites/site2", "published": "https://partners.acme.example/" + trapToken}},
		}},
		"/orgs/org1/sites/site1/site-spaces": map[string]any{"items": []any{map[string]any{"object": "site-space", "id": "ss1", "space": map[string]any{"id": "sp1"}, "title": "Handbook", "path": "", "draft": false}}},
		"/orgs/org1/sites/site2/site-spaces": map[string]any{"items": []any{map[string]any{"object": "site-space", "id": "ss2", "space": map[string]any{"id": "sp2"}, "title": "On-call", "path": "oncall", "draft": false}}},
		"/spaces/sp1/content": map[string]any{"object": "revision", "id": "rev-sp1-1", "pages": []any{
			map[string]any{"id": "p1", "title": "Welcome", "type": "document", "path": "welcome", "description": "Start here", "pages": []any{
				map[string]any{"id": "p2", "title": "Setup", "type": "document", "path": "welcome/setup"},
			}},
			map[string]any{"id": "g1", "title": "Guides", "type": "group", "path": "guides", "pages": []any{
				map[string]any{"id": "p3", "title": "Deploy", "type": "document", "path": "guides/deploy"},
			}},
			map[string]any{"id": "l1", "title": "Status page", "type": "link", "href": "https://status.acme.example"},
		}},
		"/spaces/sp2/content": map[string]any{"object": "revision", "id": "rev-sp2-1", "pages": []any{
			map[string]any{"id": "p4", "title": "Escalation", "type": "document", "path": "escalation"},
		}},
		"/spaces/sp1/content/page/p1": pageDoc("p1", "Welcome", "welcome", "Start here", welcome),
		"/spaces/sp1/content/page/p2": pageDoc("p2", "Setup", "welcome/setup", "", doc(block("paragraph", text("Install the toolchain.")))),
		"/spaces/sp1/content/page/p3": pageDoc("p3", "Deploy", "guides/deploy", "", doc(map[string]any{
			"object": "block", "type": "table", "isVoid": true,
			"data": map[string]any{
				"view":       map[string]any{"type": "grid", "columns": []any{"c1", "c2", "c3"}, "hideHeader": false},
				"definition": map[string]any{"c1": map[string]any{"id": "c1", "title": "Step", "type": "text"}, "c2": map[string]any{"id": "c2", "title": "Owner", "type": "users"}, "c3": map[string]any{"id": "c3", "title": "Done", "type": "checkbox"}},
				"records": map[string]any{
					"r2": map[string]any{"orderIndex": "b", "values": map[string]any{"c1": "f2", "c2": []any{trapUserID}, "c3": false}},
					"r1": map[string]any{"orderIndex": "a", "values": map[string]any{"c1": "f1", "c2": []any{trapUserID}, "c3": true}},
				},
			},
			"fragments": []any{
				map[string]any{"object": "fragment", "fragment": "f1", "nodes": []any{block("paragraph", text("Build | test"))}},
				map[string]any{"object": "fragment", "fragment": "f2", "nodes": []any{block("paragraph", text("Ship"))}},
			},
		})),
		"/spaces/sp2/content/page/p4": pageDoc("p4", "Escalation", "escalation", "", doc(block("paragraph", text("Page the on-call, then follow "), pageLinkNode("setup", "p2", "sp1"), text(".")))),
		"/spaces/sp1/comments":        map[string]any{"items": []any{map[string]any{"id": "c1", "body": trapComment}}},
		// Tool targets.
		"/spaces/sp1": space("sp1", "Handbook", "col1", "public", "", nil),
		"/spaces/sp1/search": map[string]any{"items": []any{
			map[string]any{"id": "p2", "title": "Setup", "description": "", "path": "welcome/setup", "score": 1, "rank": 1, "ancestors": []any{}, "urls": map[string]any{"app": "https://app.gitbook.com/o/org1/s/sp1/welcome/setup"},
				"sections": []any{map[string]any{"id": "s1", "title": "Toolchain", "path": "welcome/setup#toolchain", "score": 1, "body": "Install the toolchain.", "urls": map[string]any{"app": "https://app.gitbook.com/x"}}}},
		}},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization")}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &rec.Body)
	}
	f.requests = append(f.requests, rec)
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	if f.before != nil {
		f.before(path)
	}
	if rec.Auth != "Bearer "+testToken {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"code": 401, "message": "Invalid token"}})
		return
	}
	if codes := f.fail[path]; len(codes) > 0 {
		f.fail[path] = codes[1:]
		writeJSON(w, codes[0], map[string]any{"error": map[string]any{"code": codes[0], "message": "failing on purpose"}})
		return
	}
	// Change requests.
	if strings.HasPrefix(path, "/spaces/sp1/change-requests") {
		f.changeRequests(w, r.Method, strings.TrimPrefix(path, "/spaces/sp1/change-requests"), rec.Body)
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": map[string]any{"code": 405, "message": "no"}})
		return
	}
	key := path
	if p := r.URL.Query().Get("page"); p != "" {
		key += "?page=" + p
	}
	body, ok := f.routes[key]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "Not found: " + key}})
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func (f *fake) changeRequests(w http.ResponseWriter, method, rest string, body map[string]any) {
	switch {
	case rest == "" && method == http.MethodPost:
		f.nextCR++
		id := "cr" + strconv.Itoa(f.nextCR)
		cr := map[string]any{"object": "change-request", "id": id, "number": f.nextCR, "status": "draft", "subject": body["subject"], "space": "sp1", "updatedAt": "2026-12-21T10:00:00.000Z",
			"createdBy": map[string]any{"id": trapUserID, "displayName": "Ada", "email": trapEmail}, "urls": map[string]any{"app": "https://app.gitbook.com/o/org1/s/sp1/~/changes/" + id + "/"}}
		f.crs[id] = cr
		writeJSON(w, http.StatusCreated, cr)
	case strings.HasSuffix(rest, "/content") && method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/content")
		if _, ok := f.crs[id]; !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "no change request"}})
			return
		}
		f.crs[id]["content"] = body
		writeJSON(w, http.StatusOK, f.crs[id])
	default:
		id := strings.TrimPrefix(rest, "/")
		cr, ok := f.crs[id]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": 404, "message": "no change request"}})
			return
		}
		if method == http.MethodPatch {
			cr["status"] = body["status"]
			cr["updatedAt"] = "2026-12-21T11:00:00.000Z"
		}
		writeJSON(w, http.StatusOK, cr)
	}
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/v1", noSleep: true}
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"token": testToken, "zone": "prod", "tags": []any{"gitbook"}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) callsTo(path string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if strings.TrimPrefix(r.Path, "/v1") == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Method+" "+strings.TrimPrefix(r.Path, "/v1"))
	}
	return out
}
