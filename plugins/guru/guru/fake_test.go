package guru

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testUser  = "docs-bot@example.com"
	testToken = "guru-test-token-0a1b2c3d"

	col1 = "11111111-1111-1111-1111-111111111111"
	col2 = "22222222-2222-2222-2222-222222222222"
	home = "a0000000-0000-0000-0000-000000000000"
	f1   = "a1111111-0000-0000-0000-000000000000"
	f2   = "a2222222-0000-0000-0000-000000000000"
	f3   = "a3333333-0000-0000-0000-000000000000"
	c1   = "c1111111-0000-0000-0000-000000000000"
	c2   = "c2222222-0000-0000-0000-000000000000"
	c3   = "c3333333-0000-0000-0000-000000000000"
	c4   = "c4444444-0000-0000-0000-000000000000"
	c5   = "c5555555-0000-0000-0000-000000000000"
	c9   = "c9999999-0000-0000-0000-000000000000"
)

// Privacy traps the fake puts where Guru does: people's email addresses and profile pictures, a collection's token and a card's comment count. None may leave the plugin.
const (
	trapEmail      = "ada.private@example.org"
	trapGroupEmail = "verifier.private@example.org"
	trapToken      = "SECRET-COLLECTION-TOKEN"
	trapPicture    = "https://pics.private.example/ada.png"
)

type recorded struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   map[string]any
}

// fake is a Guru REST API v1 fake, shaped after Guru's published API reference (developer.getguru.com/reference): bare JSON arrays for lists paged with a Link header rel="next-page", basic auth, and Card, Folder, FolderItem and CollectionModel objects.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// found is what a search finds when it is not the usual cards.
	found []map[string]any
	// fail maps a path to the statuses it answers with, one per request, before answering normally.
	fail map[string][]int
	// cards holds the cards /cards/{id}/extended serves; writes change them.
	cards map[string]map[string]any
	// unverified is what /cards/verificationmgr serves.
	unverified []any
	// access holds the groups that may see each collection. A collection without an entry is open to everyone.
	access map[string][]any
	// nextLink replaces the Link header of the first folders page; tests use it to forge one.
	nextLink string
	// before runs under the lock before each request is answered; tests use it to change what the fake serves.
	before func(path string)
}

func user(first, last, email string) map[string]any {
	return map[string]any{"id": email, "firstName": first, "lastName": last, "email": email, "status": "ACTIVE", "profilePicUrl": trapPicture}
}

func collectionJSON(id, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "description": "How " + name + " works", "collectionType": "INTERNAL", "syncType": "MANUAL",
		"publicCardsEnabled": true, "deleted": false, "cards": 4, "defaultVerificationInterval": 90,
		"dateCreated": "2024-01-02T10:00:00.000+0000", "slug": strings.ToLower(name), "token": trapToken, "color": "#009688",
	}
}

func cardJSON(id, title, slug, content string) map[string]any {
	return map[string]any{
		"id": id, "preferredPhrase": title, "slug": slug, "content": content,
		"collection":           map[string]any{"id": col1, "name": "Engineering", "token": trapToken},
		"tags":                 []any{map[string]any{"id": "t1", "value": "runbook"}, map[string]any{"id": "t2", "value": "databases"}},
		"verificationState":    "TRUSTED",
		"verificationReason":   "EXPIRED",
		"verificationType":     "RELATIVE",
		"verificationInterval": 90,
		"lastVerified":         "2026-10-01T09:00:00.000+0000",
		"lastVerifiedBy":       user("Ada", "Lovelace", trapEmail),
		"nextVerificationDate": "2026-12-30T09:00:00.000+0000",
		"verifiers": []any{
			map[string]any{"type": "user", "id": "v1", "user": user("Grace", "Hopper", trapEmail)},
			map[string]any{"type": "user-group", "id": "v2", "userGroup": map[string]any{"id": "g1", "name": "Platform experts", "members": []any{map[string]any{"user": user("Alan", "Turing", trapGroupEmail)}}}},
		},
		"owner":        user("Ada", "Lovelace", trapEmail),
		"shareStatus":  "TEAM",
		"dateCreated":  "2025-05-01T08:00:00.000+0000",
		"lastModified": "2026-11-20T09:00:00.000+0000",
		"version":      7,
		"archived":     false,
		"commentCount": 3,
		"collaborators": []any{
			map[string]any{"type": "user", "user": user("Eve", "Secret", trapEmail)},
		},
	}
}

func folderJSON(id, title string, isHome bool) map[string]any {
	return map[string]any{
		"id": id, "title": title, "description": "", "slug": strings.ToLower(strings.ReplaceAll(title, " ", "-")), "home": isHome,
		"lastModified": "2026-06-01T08:00:00.000+0000", "numberOfFacts": 2,
		"collection":     map[string]any{"id": col1, "name": "Engineering"},
		"lastModifiedBy": user("Ada", "Lovelace", trapEmail),
	}
}

func item(kind string, v map[string]any) map[string]any {
	out := map[string]any{"type": kind, "itemId": "item-" + v["id"].(string)}
	for k, val := range v {
		out[k] = val
	}
	return out
}

func groupJSON(id string, members int) map[string]any {
	name := "E2E-GROUP " + id
	if id == "g-all" {
		name = "All Members"
	}
	return map[string]any{"id": id, "name": name, "modifiable": id != "g-all", "numberOfMembers": members, "members": []any{map[string]any{"user": user("Alan", "Turing", trapGroupEmail)}}}
}

func accessJSON(id string, members int) map[string]any {
	return map[string]any{"groupId": id, "groupName": "E2E-GROUP " + id, "role": "MEMBER", "group": groupJSON(id, members)}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string][]int{}, cards: map[string]map[string]any{}}
	c1Content := `<h2>Restore a database</h2><p>Follow the <strong>deploy</strong> card: <a href="https://app.getguru.com/card/slugc2/Deploy">Deploy</a>, then see <a href="/card/` + c5 + `">the checklist</a>.</p><ul><li>Stop writes</li><li>Restore</li></ul><script>alert(1)</script>`
	f.cards[c1] = cardJSON(c1, "Restore a database", "slugc1/Restore-a-database", c1Content)
	f.cards[c2] = cardJSON(c2, "Deploy", "slugc2/Deploy", "<p>Run <code>make deploy</code>.</p>")
	f.cards[c3] = cardJSON(c3, "Team charter", "slugc3/Team-charter", "<p>We own the platform.</p>")
	archived := cardJSON(c4, "Old runbook", "slugc4/Old", "<p>Gone</p>")
	archived["archived"] = true
	f.cards[c4] = archived
	c5card := cardJSON(c5, "Checklist", "slugc5/Checklist", "<p>Check everything.</p>")
	c5card["verificationState"] = "NEEDS_VERIFICATION"
	c5card["verificationReason"] = "EXPIRED"
	f.cards[c5] = c5card
	other := cardJSON(c9, "Sales pitch", "slugc9/Pitch", "<p>Other collection</p>")
	other["collection"] = map[string]any{"id": col2}
	f.cards[c9] = other

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/api/v1", noSleep: true}
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"username": testUser, "token": testToken}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func (f *fake) toolConfig() pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{
		"collections": []any{col1}, "verify_collections": []any{col1}, "edit_collections": []any{col1},
	}})
}

func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		q := ""
		if r.Query != "" {
			q = "?" + r.Query
		}
		out = append(out, r.Method+" "+r.Path+q)
	}
	return out
}

func (f *fake) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization")}
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &rec.Body)
	}
	f.requests = append(f.requests, rec)
	if f.before != nil {
		f.before(r.URL.Path)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(testUser+":"+testToken))
	if rec.Auth != want {
		f.writeJSON(w, http.StatusUnauthorized, map[string]any{"description": "Bad credentials"})
		return
	}
	if codes := f.fail[r.URL.Path]; len(codes) > 0 {
		f.fail[r.URL.Path] = codes[1:]
		if codes[0] == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1")
		}
		f.writeJSON(w, codes[0], map[string]any{"description": "refused by the fake"})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && path == "/collections":
		f.writeJSON(w, 200, []any{collectionJSON(col1, "Engineering"), collectionJSON(col2, "Sales")})
	case r.Method == http.MethodGet && path == "/groups":
		f.writeJSON(w, 200, []any{groupJSON("g-all", 20), groupJSON("g-staff", 11), groupJSON("g-half", 10)})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/collections/") && strings.HasSuffix(path, "/groups"):
		access, ok := f.access[strings.TrimSuffix(strings.TrimPrefix(path, "/collections/"), "/groups")]
		if !ok {
			access = []any{accessJSON("g-half", 10), accessJSON("g-all", 20)}
		}
		f.writeJSON(w, 200, access)
	case r.Method == http.MethodGet && path == "/folders":
		if q.Get("collection") != col1 {
			f.writeJSON(w, 200, []any{})
			return
		}
		if q.Get("token") == "p2" {
			f.writeJSON(w, 200, []any{folderJSON(f2, "Onboarding", false)})
			return
		}
		link := f.nextLink
		if link == "" {
			link = "< " + f.srv.URL + "/api/v1/folders?collection=" + col1 + "&token=p2 >; rel=\"next-page\""
		}
		w.Header().Set("Link", link)
		f.writeJSON(w, 200, []any{folderJSON(home, "Engineering", true), folderJSON(f1, "Runbooks", false)})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/folders/") && strings.HasSuffix(path, "/items"):
		if q.Get("cardDetail") != "FULL" {
			f.writeJSON(w, 400, map[string]any{"description": "cardDetail"})
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/folders/"), "/items")
		var items []any
		switch id {
		case home:
			items = []any{item("folder", folderJSON(f1, "Runbooks", false)), item("card", f.cards[c3])}
		case f1:
			items = []any{item("folder", folderJSON(f3, "Databases", false)), item("card", f.cards[c1])}
		case f2:
			items = []any{item("card", f.cards[c1]), item("card", f.cards[c2])}
		case f3:
			items = []any{item("card", f.cards[c4])}
		}
		f.writeJSON(w, 200, items)
	case r.Method == http.MethodGet && path == "/search/query":
		if q.Get("q") == "boardCount = 0" {
			f.writeJSON(w, 200, []any{f.cards[c5], f.cards[c9]})
			return
		}
		if f.found != nil {
			most, _ := strconv.Atoi(q.Get("maxResults"))
			from, _ := strconv.Atoi(q.Get("token"))
			to := min(from+most, len(f.found))
			if link := f.nextLink; to < len(f.found) {
				if link == "" {
					link = fmt.Sprintf(`<%s/api/v1/search/query?maxResults=%d&token=%d>; rel="next-page"`, f.srv.URL, most, to)
				}
				w.Header().Set("Link", link)
			}
			f.writeJSON(w, 200, f.found[from:to])
			return
		}
		f.writeJSON(w, 200, []any{f.cards[c1], f.cards[c9], f.cards[c2]})
	case r.Method == http.MethodGet && path == "/cards/verificationmgr":
		f.writeJSON(w, 200, f.unverified)
	case strings.HasPrefix(path, "/cards/"):
		f.serveCard(w, r.Method, strings.TrimPrefix(path, "/cards/"), rec.Body)
	default:
		f.writeJSON(w, 404, map[string]any{"description": "no route " + r.Method + " " + path})
	}
}

func (f *fake) serveCard(w http.ResponseWriter, method, rest string, body map[string]any) {
	id, action, _ := strings.Cut(rest, "/")
	c := f.cards[id]
	if c == nil {
		f.writeJSON(w, 404, map[string]any{"description": "Card could not be found"})
		return
	}
	switch {
	case method == http.MethodGet && action == "extended":
		f.writeJSON(w, 200, c)
	case method == http.MethodPut && action == "verify":
		c["verificationState"] = "TRUSTED"
		c["lastVerified"] = "2026-12-21T10:00:00.000+0000"
		w.WriteHeader(http.StatusNoContent)
	case method == http.MethodPost && action == "unverify":
		c["verificationState"] = "NEEDS_VERIFICATION"
		c["verificationReason"] = "REQUESTED"
		f.writeJSON(w, 200, c)
	case method == http.MethodPut && action == "extended":
		c["content"] = body["content"]
		c["version"] = c["version"].(int) + 1
		c["lastModified"] = "2026-12-21T11:00:00.000+0000"
		f.writeJSON(w, 200, c)
	default:
		f.writeJSON(w, 404, map[string]any{"description": "no card route"})
	}
}
