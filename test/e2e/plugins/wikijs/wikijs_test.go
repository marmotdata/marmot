//go:build e2e

// Package wikijs tests the wikijs plugin against a real Wiki.js 2 on PostgreSQL. The test finishes Wiki.js's setup by posting the administrator to /finalize, signs in with the GraphQL authentication.login mutation, turns API access on and creates two API keys: a full-access one for the tools and one for a group holding only read:pages, read:source, write:pages, manage:pages and write:groups, which the pipeline uses. It then seeds through the GraphQL API a visual-editor home page, a Markdown runbooks page written by a second user, a deploy page under it, and privacy traps: a page the staff group may not read, an unpublished salary draft, a comment, and the email addresses of both people. It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json and the home page's stored text, then a second run changes nothing, the wiki going down fails a run without withdrawing anything, deleting the deploy page withdraws it and its now empty folder, denying staff the home page withdraws that, and the tools and the trigger run over the plugin protocol with fixture/toolcall.
package wikijs

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-wikijs")

var fx = harness.NewFixture("wikijs")

const (
	adminEmail    = "admin@private.e2e.test"
	adminPassword = "e2e-admin-password-1"
	adaEmail      = "ada@private.e2e.test"
	adaPassword   = "e2e-ada-password-1"
	// Privacy traps: none may reach the catalog.
	trapDraft   = "salary bands for next year"
	trapPay     = "what everyone earns"
	trapComment = "a comment that is never catalogued"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// wiki calls the Wiki.js GraphQL API.
type wiki struct {
	base string
}

// gql runs one GraphQL request with a bearer token and fails the test on any error.
func (w wiki) gql(t *testing.T, token, query string, vars map[string]any, out any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, w.base+"/graphql", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("calling Wiki.js: %v", err)
	}
	defer resp.Body.Close()
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decoding a Wiki.js answer (%d): %v", resp.StatusCode, err)
	}
	if len(env.Errors) > 0 {
		t.Fatalf("Wiki.js refused %q: %+v", query, env.Errors)
	}
	if out != nil {
		if err := json.Unmarshal(env.Data, out); err != nil {
			t.Fatal(err)
		}
	}
}

// result checks a mutation's responseResult, found by walking the decoded answer.
func result(t *testing.T, what string, data map[string]any) {
	t.Helper()
	var walk func(v any) map[string]any
	walk = func(v any) map[string]any {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		if r, ok := m["responseResult"].(map[string]any); ok {
			return r
		}
		for _, c := range m {
			if r := walk(c); r != nil {
				return r
			}
		}
		return nil
	}
	r := walk(data)
	if r == nil || r["succeeded"] != true {
		t.Fatalf("%s: Wiki.js answered %+v", what, data)
	}
}

func (w wiki) mutate(t *testing.T, token, what, query string, vars map[string]any) map[string]any {
	t.Helper()
	var out map[string]any
	w.gql(t, token, query, vars, &out)
	result(t, what, out)
	return out
}

// finishSetup posts the administrator to /finalize, the endpoint Wiki.js's setup wizard submits, and waits for Wiki.js to restart out of setup mode.
func (w wiki) finishSetup(t *testing.T) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"adminEmail": adminEmail, "adminPassword": adminPassword, "adminPasswordConfirm": adminPassword, "siteUrl": "http://wiki.e2e.test", "telemetry": false})
	resp, err := http.Post(w.base+"/finalize", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("finishing setup: %v", err)
	}
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if !out.OK {
		t.Fatalf("finishing setup: %s", out.Error)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		r, err := http.Post(w.base+"/graphql", "application/json", strings.NewReader(`{"query":"{ pages { list { id } } }"}`))
		if err == nil {
			ok := r.StatusCode == http.StatusOK
			r.Body.Close()
			if ok {
				return
			}
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatal("Wiki.js did not leave setup mode")
}

func (w wiki) login(t *testing.T, email, password string) string {
	t.Helper()
	var out struct {
		Authentication struct {
			Login struct {
				JWT            string `json:"jwt"`
				ResponseResult struct {
					Succeeded bool   `json:"succeeded"`
					Message   string `json:"message"`
				} `json:"responseResult"`
			} `json:"login"`
		} `json:"authentication"`
	}
	w.gql(t, "", `mutation($u: String!, $p: String!) { authentication { login(username: $u, password: $p, strategy: "local") { jwt responseResult { succeeded message } } } }`, map[string]any{"u": email, "p": password}, &out)
	if out.Authentication.Login.JWT == "" {
		t.Fatalf("signing in as %s: %s", email, out.Authentication.Login.ResponseResult.Message)
	}
	return out.Authentication.Login.JWT
}

func (w wiki) apiKey(t *testing.T, admin, name string, group int) string {
	t.Helper()
	vars := map[string]any{"name": name, "full": group == 0}
	q := `mutation($name: String!, $full: Boolean!) { authentication { createApiKey(name: $name, expiration: "1y", fullAccess: $full) { key responseResult { succeeded message } } } }`
	if group != 0 {
		vars["group"] = group
		q = `mutation($name: String!, $full: Boolean!, $group: Int) { authentication { createApiKey(name: $name, expiration: "1y", fullAccess: $full, group: $group) { key responseResult { succeeded message } } } }`
	}
	out := w.mutate(t, admin, "creating API key "+name, q, vars)
	key, _ := out["authentication"].(map[string]any)["createApiKey"].(map[string]any)["key"].(string)
	if key == "" {
		t.Fatalf("creating API key %s gave no key", name)
	}
	return key
}

const createPage = `mutation($content: String!, $description: String!, $editor: String!, $published: Boolean!, $path: String!, $tags: [String]!, $title: String!) {
  pages { create(content: $content, description: $description, editor: $editor, isPublished: $published, isPrivate: false, locale: "en", path: $path, tags: $tags, title: $title) { responseResult { succeeded errorCode message } page { id } } } }`

func (w wiki) page(t *testing.T, token, path, title, description, editor, content string, published bool, tags ...string) string {
	t.Helper()
	if tags == nil {
		tags = []string{}
	}
	out := w.mutate(t, token, "creating "+path, createPage, map[string]any{"content": content, "description": description, "editor": editor, "published": published, "path": path, "tags": tags, "title": title})
	id := out["pages"].(map[string]any)["create"].(map[string]any)["page"].(map[string]any)["id"].(float64)
	return strconv.FormatInt(int64(id), 10)
}

func (w wiki) group(t *testing.T, admin, name string) int {
	t.Helper()
	var out struct {
		Groups struct {
			Create struct {
				Group struct {
					ID int `json:"id"`
				} `json:"group"`
			} `json:"create"`
		} `json:"groups"`
	}
	w.gql(t, admin, `mutation($name: String!) { groups { create(name: $name) { responseResult { succeeded message } group { id } } } }`, map[string]any{"name": name}, &out)
	return out.Groups.Create.Group.ID
}

// grant gives a group permissions and a page rule for each path, which denies them where the path is true.
func (w wiki) grant(t *testing.T, admin string, id int, name string, perms []string, paths map[string]bool) {
	t.Helper()
	rules := []any{}
	for path, deny := range paths {
		rules = append(rules, map[string]any{"id": "rule-" + path, "deny": deny, "match": "START", "roles": perms, "path": path, "locales": []any{}})
	}
	w.mutate(t, admin, "granting "+name, `mutation($id: Int!, $name: String!, $perms: [String]!, $rules: [PageRuleInput]!) { groups { update(id: $id, name: $name, redirectOnLogin: "/", permissions: $perms, pageRules: $rules) { responseResult { succeeded message } } } }`,
		map[string]any{"id": id, "name": name, "perms": perms, "rules": rules})
}

type seeded struct {
	ids     map[string]string
	readKey string
	fullKey string
	admin   string
	staff   int
}

// homeHTML is the home page as a visual-editor page stores it.
const homeHTML = `<h2>Welcome</h2><p>Start with the <a href="/en/engineering/runbooks">runbooks</a>.</p><ul><li>Ask in chat</li><li>Read the <strong>docs</strong></li></ul>`

func seed(t *testing.T, w wiki) seeded {
	t.Helper()
	w.finishSetup(t)
	admin := w.login(t, adminEmail, adminPassword)
	w.mutate(t, admin, "turning API access on", `mutation { authentication { setApiState(enabled: true) { responseResult { succeeded message } } } }`, nil)

	// The pipeline's key belongs to a group with only the permissions the plugin's README names, on every path. Guests may read nothing, and staff everything but what is under people.
	gid := w.group(t, admin, "Marmot")
	w.grant(t, admin, gid, "Marmot", []string{"read:pages", "read:source", "write:pages", "manage:pages", "write:groups"}, map[string]bool{"": false})
	w.grant(t, admin, 2, "Guests", []string{}, nil)
	staff := w.group(t, admin, "Staff")
	w.grant(t, admin, staff, "Staff", []string{"read:pages"}, map[string]bool{"": false, "people": true})
	w.mutate(t, admin, "creating Bob", `mutation($groups: [Int]!, $pw: String!) { users { create(email: "bob@private.e2e.test", name: "Bob Staff", passwordRaw: $pw, providerKey: "local", groups: $groups, mustChangePassword: false, sendWelcomeEmail: false) { responseResult { succeeded message } } } }`,
		map[string]any{"groups": []int{staff}, "pw": adaPassword})
	s := seeded{ids: map[string]string{}, admin: admin, staff: staff, readKey: w.apiKey(t, admin, "marmot-pipeline", gid), fullKey: w.apiKey(t, admin, "marmot-tools", 0)}

	// Ada is a second editor, in the Administrators group, whose email address is a privacy trap.
	w.mutate(t, admin, "creating Ada", `mutation($email: String!, $pw: String!) { users { create(email: $email, name: "Ada Lovelace", passwordRaw: $pw, providerKey: "local", groups: [1], mustChangePassword: false, sendWelcomeEmail: false) { responseResult { succeeded message } } } }`,
		map[string]any{"email": adaEmail, "pw": adaPassword})
	ada := w.login(t, adaEmail, adaPassword)

	// Pages are created leaves first, so no page's last change time moves when a page it links to appears later.
	s.ids["DEPLOY"] = w.page(t, admin, "engineering/runbooks/deploy", "Deploy", "How to ship", "markdown", "Run `make deploy` from a clean checkout.", true)
	s.ids["DRAFT"] = w.page(t, admin, "drafts/salary-review", "Salary review", "Unpublished draft", "markdown", "The "+trapDraft+" live here.", false)
	s.ids["PAY"] = w.page(t, admin, "people/pay-bands", "Pay bands", "For administrators", "markdown", "This says "+trapPay+".", true)
	s.ids["RUNBOOKS"] = w.page(t, ada, "engineering/runbooks", "Runbooks", "Every runbook we keep", "markdown",
		"# Runbooks\n\nShip with the [deploy runbook](/en/engineering/runbooks/deploy). Pay is in the [draft](/en/drafts/salary-review).", true, "Runbook", "ops")
	s.ids["HOME"] = w.page(t, admin, "home", "Home", "Start here", "ckeditor", homeHTML, true)
	w.mutate(t, admin, "commenting on the runbooks", `mutation($id: Int!, $c: String!) { comments { create(pageId: $id, content: $c) { responseResult { succeeded message } } } }`,
		map[string]any{"id": mustInt(t, s.ids["RUNBOOKS"]), "c": "This is " + trapComment + "."})
	return s
}

func mustInt(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (w wiki) deletePage(t *testing.T, token, id string) {
	t.Helper()
	w.mutate(t, token, "deleting page "+id, `mutation($id: Int!) { pages { delete(id: $id) { responseResult { succeeded errorCode message } } } }`, map[string]any{"id": mustInt(t, id)})
}

func TestWikiJS(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	host := "127.0.0.1:" + fx.Port(t, "wikijs", 3000)
	w := wiki{base: "http://" + host}
	s := seed(t, w)
	vars := map[string]string{"ZONE": zone, "HOST": host, "BASE": w.base}
	for k, v := range s.ids {
		vars[k] = v
	}
	if harness.Breaking() {
		// Break: the deploy page is deleted before the first run, so its asset, its folder and their edges are missing.
		w.deletePage(t, s.admin, s.ids["DEPLOY"])
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-wikijs"), "wikijs", map[string]any{"url": w.base, "api_key": s.readKey, "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	// Documentation: the three published pages carry their text, and the home page's HTML is stored as Markdown.
	if run.DocumentationAdded != 3 {
		t.Errorf("first run added documentation to %d assets, want 3", run.DocumentationAdded)
	}
	page := func(id string) string { return "mrn://asset/page/wikijs@" + zone + `/"` + host + `".` + id }
	assertText(t, c, page(s.ids["HOME"]), "## Welcome\n\nStart with the [runbooks](/en/engineering/runbooks).\n\n- Ask in chat\n- Read the **docs**")

	// Privacy: no trap appears in any asset or document.
	for _, as := range want.Assets {
		raw := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, as.MRN), nil).Body)
		raw += string(c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(as.MRN), nil).Body)
		for _, trap := range []string{adminEmail, adaEmail, trapDraft, trapPay, trapComment, "Salary review", "Pay bands"} {
			if strings.Contains(raw, trap) {
				t.Errorf("%s holds %q, which the plugin must never catalogue", as.MRN, trap)
			}
		}
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	if again.DocumentationAdded != 0 {
		t.Errorf("second run added documentation to %d assets, want 0", again.DocumentationAdded)
	}
	harness.AssertCatalog(t, c, want)

	// Source down: with the wiki unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting the deploy page removes its asset and the runbooks folder, which holds no other page, with their edges.
	w.deletePage(t, s.admin, s.ids["DEPLOY"])
	gone := []string{page(s.ids["DEPLOY"]), "mrn://asset/folder/wikijs@" + zone + `/"` + host + `".en.engineering.runbooks`}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a page deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	// Limiting: staff may no longer read the home page, so the run withdraws it.
	w.grant(t, s.admin, s.staff, "Staff", []string{"read:pages"}, map[string]bool{"": false, "people": true, "home": true})
	gone = append(gone, page(s.ids["HOME"]))
	fourth := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 1 {
		t.Errorf("run after limiting a page deleted %d assets, want 1", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	testTools(t, w, s)
}

func assertText(t *testing.T, c *harness.Client, mrn, want string) {
	t.Helper()
	var docs []struct {
		Source  string `json:"source"`
		Content string `json:"content"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(mrn), nil, http.StatusOK, &docs)
	if len(docs) != 1 {
		t.Fatalf("%s has %d documents, want 1: %+v", mrn, len(docs), docs)
	}
	if !strings.HasPrefix(docs[0].Source, "run:") {
		t.Errorf("%s's document has source %q, want a pipeline run's source", mrn, docs[0].Source)
	}
	if docs[0].Content != want {
		t.Errorf("%s's document is %q, want %q", mrn, docs[0].Content, want)
	}
}
