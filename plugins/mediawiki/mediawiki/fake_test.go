package mediawiki

import (
	"encoding/json"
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

// The fake is a small in-memory wiki that answers the Action API requests the plugin makes, in the formatversion 2 shapes MediaWiki documents (https://www.mediawiki.org/wiki/API:Query, API:Allpages, API:Revisions, API:Categories, API:Links, API:Extlinks, API:Redirects, API:Info, API:Search, API:RecentChanges, API:Login, API:Edit). It returns generator batches of two pages and splits each page's links over two answers, so continuation and merging are exercised.

type fakePage struct {
	id         int64
	ns         int
	title      string
	text       string
	redirect   bool
	categories []string // full titles; a "~" prefix marks a hidden category
	links      []string // full titles
	extlinks   []string
	protection []protection
	user       string
	anon       bool
	extract    string
	model      string
	revs       []int64
}

type fakeRev struct {
	page int64
	text string
	ts   string
}

type fakeChange struct {
	rcid, page, rev int64
	ns              int
	title, user     string
	typ, comment    string
	ts              string
	anon            bool
}

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	calls      []url.Values
	extracts   bool
	pages      []*fakePage
	revs       map[int64]*fakeRev
	nextRev    int64
	changes    []fakeChange
	botPass    string
	oauthToken string
	rights     []string
	failWith   map[string]string // action or list → error code
	lagOnce    bool
	edits      []url.Values
	// generator, readers and hooks are what siteinfo says of the version, the groups that may read and the subscribers of the hooks.
	generator string
	readers   []string
	hooks     map[string][]string
	// limited are the titles that only a signed-in reader sees.
	limited map[string]bool
}

const fakeBotPassword = "abcdefabcdefabcdefabcdefabcdef01"

func newFake(t *testing.T) *fake {
	f := &fake{t: t, revs: map[int64]*fakeRev{}, nextRev: 100, botPass: fakeBotPassword, rights: []string{"read", "edit", "bot"}, failWith: map[string]string{}, generator: "MediaWiki 1.47.1", readers: []string{"*", "user"}, limited: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) endpoint() string { return f.srv.URL + "/w/api.php" }

func (f *fake) source() *Source { return &Source{noSleep: true} }

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.endpoint()}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func (f *fake) add(p *fakePage) *fakePage {
	if p.model == "" {
		p.model = "wikitext"
	}
	if p.user == "" && !p.anon {
		p.user = "Ada"
	}
	f.nextRev++
	f.revs[f.nextRev] = &fakeRev{page: p.id, text: p.text, ts: "2026-11-01T10:00:00Z"}
	p.revs = append(p.revs, f.nextRev)
	f.pages = append(f.pages, p)
	return p
}

func (f *fake) callsWith(key, value string) []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []url.Values
	for _, c := range f.calls {
		if c.Get(key) == value {
			out = append(out, c)
		}
	}
	return out
}

func (f *fake) byTitle(title string) *fakePage {
	title = normalizeTitle(title)
	for _, p := range f.pages {
		if p.title == title {
			return p
		}
	}
	return nil
}

func (f *fake) byID(id int64) *fakePage {
	for _, p := range f.pages {
		if p.id == id {
			return p
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func apiErr(code, info string) map[string]any {
	return map[string]any{"error": map[string]any{"code": code, "info": info}}
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/w/api.php" {
		http.NotFound(w, r)
		return
	}
	_ = r.ParseForm()
	q := r.Form
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, q)
	if q.Get("format") != "json" || q.Get("formatversion") != "2" || q.Get("maxlag") == "" {
		writeJSON(w, 400, apiErr("badformat", "format=json, formatversion=2 and maxlag are required"))
		return
	}
	if f.lagOnce {
		f.lagOnce = false
		w.Header().Set("Retry-After", "1")
		writeJSON(w, 200, apiErr("maxlag", "Waiting for a database server: 6 seconds lagged."))
		return
	}
	loggedIn := false
	if c, err := r.Cookie("fakesession"); err == nil && c.Value == "ok" {
		loggedIn = true
	}
	if f.oauthToken != "" && r.Header.Get("Authorization") == "Bearer "+f.oauthToken {
		loggedIn = true
	}
	if q.Get("assert") == "user" && !loggedIn {
		writeJSON(w, 200, apiErr("assertuserfailed", "You are no longer logged in."))
		return
	}
	key := q.Get("action")
	if l := q.Get("list"); l != "" {
		key = l
	}
	if code := f.failWith[key]; code != "" {
		writeJSON(w, 200, apiErr(code, "refused"))
		return
	}
	switch q.Get("action") {
	case "login":
		if r.Method != http.MethodPost || q.Get("lgtoken") != "logintoken+\\" {
			writeJSON(w, 200, map[string]any{"login": map[string]any{"result": "NeedToken"}})
			return
		}
		if q.Get("lgname") != "Bot@marmot" || q.Get("lgpassword") != f.botPass {
			writeJSON(w, 200, map[string]any{"login": map[string]any{"result": "Failed", "reason": "Incorrect username or password entered."}})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "fakesession", Value: "ok", Path: "/"})
		writeJSON(w, 200, map[string]any{"login": map[string]any{"result": "Success", "lgusername": "Bot"}})
	case "edit":
		f.edit(w, r, q, loggedIn)
	case "query":
		f.query(w, q, loggedIn)
	default:
		writeJSON(w, 200, apiErr("badvalue", "unknown action"))
	}
}

func (f *fake) edit(w http.ResponseWriter, r *http.Request, q url.Values, loggedIn bool) {
	if r.Method != http.MethodPost || q.Get("token") != "csrf+\\" || !loggedIn {
		writeJSON(w, 200, apiErr("badtoken", "Invalid CSRF token."))
		return
	}
	f.edits = append(f.edits, q)
	id, _ := strconv.ParseInt(q.Get("pageid"), 10, 64)
	p := f.byID(id)
	if p == nil {
		writeJSON(w, 200, apiErr("nosuchpageid", "There is no page with ID "+q.Get("pageid")))
		return
	}
	cur := p.revs[len(p.revs)-1]
	if q.Get("baserevid") != strconv.FormatInt(cur, 10) {
		writeJSON(w, 200, apiErr("editconflict", "Edit conflict."))
		return
	}
	if q.Get("text") == p.text {
		writeJSON(w, 200, map[string]any{"edit": map[string]any{"result": "Success", "pageid": p.id, "nochange": true}})
		return
	}
	p.text = q.Get("text")
	p.user = "Bot"
	f.nextRev++
	f.revs[f.nextRev] = &fakeRev{page: p.id, text: p.text, ts: "2026-11-02T10:00:00Z"}
	p.revs = append(p.revs, f.nextRev)
	writeJSON(w, 200, map[string]any{"edit": map[string]any{"result": "Success", "pageid": p.id, "title": p.title, "oldrevid": cur, "newrevid": f.nextRev}})
}

func (f *fake) query(w http.ResponseWriter, q url.Values, loggedIn bool) {
	if !loggedIn && !slices.Contains(f.readers, "*") && q.Get("meta") != "tokens" {
		writeJSON(w, 200, apiErr("readapidenied", "You need read permission to use this module."))
		return
	}
	switch {
	case q.Get("siprop") == "general|usergroups":
		var groups []any
		for _, g := range []string{"*", "user", "bot", "sysop"} {
			rights := []string{"edit"}
			if slices.Contains(f.readers, g) {
				rights = append(rights, "read")
			}
			groups = append(groups, map[string]any{"name": g, "rights": rights})
		}
		writeJSON(w, 200, map[string]any{"query": map[string]any{"general": map[string]any{"generator": f.generator}, "usergroups": groups}})
	case q.Get("siprop") == "showhooks":
		hooks := []any{map[string]any{"name": "PageSaveComplete", "subscribers": []string{"EchoHooks::onPageSaveComplete"}}}
		for name, by := range f.hooks {
			hooks = append(hooks, map[string]any{"name": name, "subscribers": by})
		}
		writeJSON(w, 200, map[string]any{"query": map[string]any{"showhooks": hooks}})
	case q.Get("intestactions") == "read":
		var pages []any
		for i, t := range splitNonEmpty(q.Get("titles")) {
			pages = append(pages, map[string]any{"pageid": i + 1000, "title": t, "actions": map[string]any{"read": loggedIn || !f.limited[t]}})
		}
		writeJSON(w, 200, map[string]any{"query": map[string]any{"pages": pages}})
	case q.Get("meta") == "siteinfo":
		ns := map[string]any{}
		for _, n := range []namespace{{ID: -2, Name: "Media", Canonical: "Media"}, {ID: -1, Name: "Special", Canonical: "Special"}, {ID: 0, Name: "", Content: true}, {ID: 1, Name: "Talk", Canonical: "Talk"},
			{ID: 2, Name: "User", Canonical: "User"}, {ID: 3, Name: "User talk", Canonical: "User talk"}, {ID: 4, Name: "Acme Wiki", Canonical: "Project"}, {ID: 6, Name: "File", Canonical: "File"},
			{ID: 12, Name: "Help", Canonical: "Help"}, {ID: 14, Name: "Kategorie", Canonical: "Category"}} {
			ns[strconv.Itoa(n.ID)] = map[string]any{"id": n.ID, "name": n.Name, "canonical": n.Canonical, "content": n.Content, "case": "first-letter"}
		}
		ext := []any{map[string]any{"name": "Vector"}}
		if f.extracts {
			ext = append(ext, map[string]any{"name": "TextExtracts"})
		}
		writeJSON(w, 200, map[string]any{"batchcomplete": true, "query": map[string]any{
			"general": map[string]any{"sitename": "Acme Wiki", "generator": f.generator, "mainpage": "Main Page", "base": "//wiki.acme.test/wiki/Main_Page",
				"server": "//wiki.acme.test", "script": "/w/index.php", "articlepath": "/wiki/$1", "lang": "en", "wikiid": "acmewiki", "case": "first-letter"},
			"namespaces":       ns,
			"namespacealiases": []any{map[string]any{"id": 14, "alias": "Category_alias"}, map[string]any{"id": 6, "alias": "Image"}},
			"extensions":       ext,
		}})
	case q.Get("meta") == "tokens":
		if q.Get("type") == "login" {
			writeJSON(w, 200, map[string]any{"query": map[string]any{"tokens": map[string]any{"logintoken": "logintoken+\\"}}})
			return
		}
		tok := "+\\"
		if loggedIn {
			tok = "csrf+\\"
		}
		writeJSON(w, 200, map[string]any{"query": map[string]any{"tokens": map[string]any{"csrftoken": tok}}})
	case q.Get("meta") == "userinfo":
		writeJSON(w, 200, map[string]any{"query": map[string]any{"userinfo": map[string]any{"id": 9, "name": "Bot", "rights": f.rights}}})
	case q.Get("generator") == "allpages":
		f.allPages(w, q)
	case q.Get("list") == "search":
		f.search(w, q)
	case q.Get("list") == "recentchanges":
		f.recentChanges(w, q)
	case q.Get("titles") != "" || q.Get("pageids") != "" || q.Get("revids") != "":
		f.pagesBy(w, q)
	default:
		writeJSON(w, 200, apiErr("badvalue", "unsupported query"))
	}
}

// render shows a page with the props asked for.
func (f *fake) render(p *fakePage, q url.Values, linksPart int) map[string]any {
	props := strings.Split(q.Get("prop"), "|")
	out := map[string]any{"pageid": p.id, "ns": p.ns, "title": p.title}
	if p.redirect {
		out["redirect"] = true
	}
	has := func(name string) bool { return slices.Contains(props, name) }
	if has("info") {
		out["contentmodel"] = p.model
		out["pagelanguage"] = "en"
		out["lastrevid"] = p.revs[len(p.revs)-1]
		out["touched"] = "2026-12-01T00:00:00Z"
		out["protection"] = p.protection
		if p.protection == nil {
			out["protection"] = []any{}
		}
		if strings.Contains(q.Get("inprop"), "url") {
			out["fullurl"] = "http://wiki.acme.test/wiki/" + strings.ReplaceAll(p.title, " ", "_")
		}
	}
	if has("categories") {
		var cats []any
		filter := q.Get("clcategories")
		for _, c := range p.categories {
			hidden := strings.HasPrefix(c, "~")
			c = strings.TrimPrefix(c, "~")
			if filter != "" && !slices.Contains(strings.Split(filter, "|"), c) {
				continue
			}
			cats = append(cats, map[string]any{"ns": 14, "title": c, "hidden": hidden})
		}
		if len(cats) > 0 {
			out["categories"] = cats
		}
	}
	if has("links") && linksPart >= 0 {
		var links []any
		for i, l := range p.links {
			// The first answer holds the first link, the continued one the rest.
			if linksPart < 2 && (linksPart == 0) != (i == 0) {
				continue
			}
			ns := 0
			if prefix, _, ok := strings.Cut(l, ":"); ok {
				switch prefix {
				case "User":
					ns = 2
				case "Help":
					ns = 12
				}
			}
			links = append(links, map[string]any{"ns": ns, "title": l})
		}
		if len(links) > 0 {
			out["links"] = links
		}
	}
	if linksPart == 1 {
		return out
	}
	if has("extlinks") && len(p.extlinks) > 0 {
		var ext []any
		for _, e := range p.extlinks {
			ext = append(ext, map[string]any{"url": e})
		}
		out["extlinks"] = ext
	}
	if has("redirects") {
		var rd []any
		for _, o := range f.pages {
			if o.redirect && len(o.links) > 0 && o.links[0] == p.title {
				rd = append(rd, map[string]any{"pageid": o.id, "ns": o.ns, "title": o.title})
			}
		}
		if len(rd) > 0 {
			out["redirects"] = rd
		}
	}
	if has("revisions") {
		rev := map[string]any{"revid": p.revs[len(p.revs)-1], "parentid": 0, "timestamp": f.revs[p.revs[len(p.revs)-1]].ts}
		if p.anon {
			rev["anon"] = true
			rev["user"] = "203.0.113.5"
		} else {
			rev["user"] = p.user
		}
		if strings.Contains(q.Get("rvprop"), "content") {
			rev["slots"] = map[string]any{"main": map[string]any{"contentmodel": p.model, "content": p.text}}
		}
		out["revisions"] = []any{rev}
	}
	if has("extracts") && f.extracts {
		out["extract"] = p.extract
	}
	return out
}

func (f *fake) allPages(w http.ResponseWriter, q url.Values) {
	ns, _ := strconv.Atoi(q.Get("gapnamespace"))
	var list []*fakePage
	for _, p := range f.pages {
		if p.ns == ns && !(q.Get("gapfilterredir") == "nonredirects" && p.redirect) {
			list = append(list, p)
		}
	}
	start, _ := strconv.Atoi(q.Get("gapcontinue"))
	end := min(start+2, len(list))
	batch := list[start:end]
	linksPart := 0
	if q.Get("plcontinue") != "" {
		linksPart = 1
	}
	var pages []any
	for _, p := range batch {
		pages = append(pages, f.render(p, q, linksPart))
	}
	ans := map[string]any{"query": map[string]any{"pages": pages}}
	cont := map[string]any{}
	if linksPart == 0 && strings.Contains(q.Get("prop"), "links") {
		cont["plcontinue"] = "more"
		cont["gapcontinue"] = strconv.Itoa(start)
		cont["continue"] = "gapcontinue||"
	} else if end < len(list) {
		cont["gapcontinue"] = strconv.Itoa(end)
		cont["continue"] = "gapcontinue||"
	}
	if len(cont) > 0 {
		ans["continue"] = cont
	} else {
		ans["batchcomplete"] = true
	}
	writeJSON(w, 200, ans)
}

func (f *fake) pagesBy(w http.ResponseWriter, q url.Values) {
	var pages []any
	for _, t := range splitNonEmpty(q.Get("titles")) {
		p := f.byTitle(t)
		if p == nil {
			ns := 0
			if strings.HasPrefix(t, "Kategorie:") {
				ns = 14
			}
			pages = append(pages, map[string]any{"ns": ns, "title": normalizeTitle(t), "missing": true})
			continue
		}
		pages = append(pages, f.render(p, q, 2))
	}
	for _, s := range splitNonEmpty(q.Get("pageids")) {
		id, _ := strconv.ParseInt(s, 10, 64)
		if p := f.byID(id); p != nil {
			pages = append(pages, f.render(p, q, 2))
		}
	}
	for _, s := range splitNonEmpty(q.Get("revids")) {
		id, _ := strconv.ParseInt(s, 10, 64)
		if r, ok := f.revs[id]; ok {
			p := f.byID(r.page)
			pages = append(pages, map[string]any{"pageid": p.id, "ns": p.ns, "title": p.title, "revisions": []any{
				map[string]any{"revid": id, "slots": map[string]any{"main": map[string]any{"contentmodel": "wikitext", "content": r.text}}},
			}})
		}
	}
	writeJSON(w, 200, map[string]any{"batchcomplete": true, "query": map[string]any{"pages": pages}})
}

func splitNonEmpty(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "|") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (f *fake) search(w http.ResponseWriter, q url.Values) {
	nss := splitNonEmpty(q.Get("srnamespace"))
	var hits []any
	for _, p := range f.pages {
		if p.redirect || !slices.Contains(nss, strconv.Itoa(p.ns)) || !strings.Contains(strings.ToLower(p.text), strings.ToLower(q.Get("srsearch"))) {
			continue
		}
		hits = append(hits, map[string]any{"ns": p.ns, "title": p.title, "pageid": p.id, "snippet": `a <span class="searchmatch">` + q.Get("srsearch") + `</span> &amp; more`})
	}
	writeJSON(w, 200, map[string]any{"batchcomplete": true, "query": map[string]any{"search": hits}})
}

func (f *fake) recentChanges(w http.ResponseWriter, q url.Values) {
	var out []any
	list := slices.Clone(f.changes)
	if q.Get("rcdir") == "older" {
		slices.Reverse(list)
	}
	nss := splitNonEmpty(q.Get("rcnamespace"))
	for _, c := range list {
		if start := q.Get("rcstart"); start != "" && q.Get("rcdir") == "newer" && c.ts < start {
			continue
		}
		if len(nss) > 0 && !slices.Contains(nss, strconv.Itoa(c.ns)) {
			continue
		}
		item := map[string]any{"type": c.typ, "ns": c.ns, "title": c.title, "pageid": c.page, "revid": c.rev, "rcid": c.rcid, "timestamp": c.ts, "user": c.user, "comment": c.comment}
		if c.anon {
			item["anon"] = true
		}
		out = append(out, item)
		if q.Get("rclimit") == "1" {
			break
		}
	}
	writeJSON(w, 200, map[string]any{"batchcomplete": true, "query": map[string]any{"recentchanges": out}})
}

// seedWiki fills a fake with a small wiki: a main page, a protected runbook with a redirect to it, a pipeline page linking through that redirect to it, to a help page, to a user page and to code on GitHub and GitLab, a help page last edited anonymously, a user page and a talk page, and categories two levels deep with a hidden one.
func seedWiki(f *fake) {
	f.add(&fakePage{id: 1, ns: 0, title: "Main Page", text: "Welcome to the '''Acme Wiki'''. Start at [[Orders]].", links: []string{"Orders"}, extract: "Welcome to the Acme Wiki. Start at Orders.\n\nMore."})
	f.add(&fakePage{id: 2, ns: 0, title: "Runbooks", text: "Top runbooks.\n\n[[Kategorie:Operations]]", categories: []string{"Kategorie:Operations"}, protection: []protection{{Type: "move", Level: "sysop"}, {Type: "edit", Level: "sysop"}}, extract: "Top runbooks."})
	f.add(&fakePage{id: 3, ns: 0, title: "Ops runbooks", text: "#REDIRECT [[Runbooks]]", redirect: true, links: []string{"Runbooks"}})
	f.add(&fakePage{id: 4, ns: 0, title: "Orders", text: "The '''orders''' pipeline.\n\nSee [[Ops runbooks]] and [[Help:Style|style]].\n\n[[Kategorie:Pipelines]]\n[[Category:Maintenance]]",
		categories: []string{"Kategorie:Pipelines", "~Kategorie:Maintenance"}, links: []string{"Ops runbooks", "Help:Style", "User:Ada", "Missing page"},
		extlinks: []string{"https://github.com/acme/orders/tree/main/src", "https://gitlab.com/acme/data/loader/-/blob/main/x.py", "https://example.com/acme/orders", "https://github.com/acme/orders.git"}, extract: "The orders pipeline."})
	f.add(&fakePage{id: 5, ns: 12, title: "Help:Style", text: "How we write.\n\nMore.", anon: true, extract: ""})
	f.add(&fakePage{id: 6, ns: 2, title: "User:Ada", text: "Ada's page [[Kategorie:Pipelines]]", categories: []string{"Kategorie:Pipelines"}})
	f.add(&fakePage{id: 7, ns: 1, title: "Talk:Orders", text: "Discuss."})
	f.add(&fakePage{id: 8, ns: 14, title: "Kategorie:Pipelines", text: "Pipelines that move data.\n\n[[Kategorie:Data platform]]", categories: []string{"Kategorie:Data platform"}})
	f.add(&fakePage{id: 9, ns: 14, title: "Kategorie:Data platform", text: "Everything data."})
	f.add(&fakePage{id: 10, ns: 14, title: "Kategorie:Maintenance", text: "__HIDDENCAT__"})
}
