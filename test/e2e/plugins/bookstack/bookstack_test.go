//go:build e2e

// Package bookstack tests the bookstack plugin against a real BookStack on MariaDB. fixture/token.php mints the API token, and the test seeds the rest through the REST API: a shelf holding two books, a chapter, a Markdown runbook and an HTML overview that link to each other, a template and a draft that must not be catalogued (both flags set in the database, which the API cannot set), a book owned by a second person, a page and a book only editors may see, with one page in that book open to everyone, and that person's email address, a comment and a revision changelog as privacy traps. It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json and the runbook's stored text, then a second run changes nothing, the wiki going down fails a run without withdrawing anything, deleting a page withdraws it, so does closing one to all but some, and the tools and the trigger run over the plugin protocol with fixture/toolcall.
package bookstack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-bookstack")

var fx = harness.NewFixture("bookstack")

const (
	tokenID     = "e2etokenid000000000000000000000a"
	tokenSecret = "e2etokensecret00000000000000000b"
	// publicURL is the APP_URL compose.yml gives BookStack, which it writes into rendered links.
	publicURL = "http://wiki.e2e.test"
	// Privacy traps: none may reach the catalog.
	trapEmail     = "ada@private.e2e.test"
	trapComment   = "a comment that is never catalogued"
	trapLimited   = "a text only editors may read"
	trapChangelog = "revision note that is never catalogued"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// wikiAPI calls BookStack's REST API with the admin's token.
type wikiAPI struct {
	base string
}

func (a wikiAPI) call(t *testing.T, method, path string, body any, out any) {
	t.Helper()
	if code := a.try(t, method, path, body, out); code < 200 || code > 299 {
		t.Fatalf("%s %s answered %d", method, path, code)
	}
}

// try calls the API and returns the status, decoding a 2xx answer into out.
func (a wikiAPI) try(t *testing.T, method, path string, body any, out any) int {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Token "+tokenID+":"+tokenSecret)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		t.Logf("%s %s: %d %s", method, path, resp.StatusCode, raw)
		return resp.StatusCode
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s answered %s: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode
}

// create posts an item and returns its ID.
func (a wikiAPI) create(t *testing.T, path string, body map[string]any) int64 {
	t.Helper()
	var out struct {
		ID int64 `json:"id"`
	}
	a.call(t, http.MethodPost, path, body, &out)
	if out.ID == 0 {
		t.Fatalf("POST %s %v made nothing", path, body)
	}
	return out.ID
}

// sql runs a statement against BookStack's database, for the flags the API cannot set.
func sql(t *testing.T, statement string) {
	t.Helper()
	fx.Exec(t, "mariadb", nil, "mariadb", "-ubookstack", "-pbookstack", "bookstack", "-e", statement)
}

type seeded map[string]int64

func (s seeded) vars(host string) map[string]string {
	v := map[string]string{"ZONE": zone, "HOST": host, "BASE": "http://" + host}
	for k, id := range s {
		v[k] = strconv.FormatInt(id, 10)
	}
	return v
}

func tags(pairs ...string) []any {
	var out []any
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, map[string]any{"name": pairs[i], "value": pairs[i+1]})
	}
	return out
}

// fallback is who may view an item apart from the roles set on it: everyone or no one.
func fallback(view bool) map[string]any {
	return map[string]any{"inheriting": false, "view": view, "create": false, "update": false, "delete": false}
}

func seed(t *testing.T, a wikiAPI) seeded {
	s := seeded{}
	s["ADA"] = a.create(t, "/api/users", map[string]any{"name": "Ada Lovelace", "email": trapEmail, "password": "correct-horse-battery-staple-1", "roles": []int{2}})
	s["HANDBOOK"] = a.create(t, "/api/books", map[string]any{"name": "Engineering Handbook", "description": "How the engineering team builds and runs things.", "tags": tags("team", "platform")})
	s["OFFICE"] = a.create(t, "/api/books", map[string]any{"name": "Office", "description": "Practical facts about the office."})
	s["RUNBOOKS"] = a.create(t, "/api/chapters", map[string]any{"book_id": s["HANDBOOK"], "name": "Runbooks", "description": "Step-by-step guides for operations.", "priority": 1, "tags": tags("area", "operations")})
	s["OVERVIEW"] = a.create(t, "/api/pages", map[string]any{"book_id": s["HANDBOOK"], "name": "Service overview", "priority": 2,
		"html": `<p>The orders service takes payments and hands them to billing.</p><p class="callout warning">Never deploy on Fridays.</p><p>To ship, follow <a href="` + publicURL + `/books/engineering-handbook/page/deploying-the-orders-service">the deploy runbook</a>.</p>`})
	s["DEPLOY"] = a.create(t, "/api/pages", map[string]any{"chapter_id": s["RUNBOOKS"], "name": "Deploying the orders service", "priority": 1, "tags": tags("service", "orders", "runbook", ""),
		"markdown": fmt.Sprintf("How to deploy the **orders** service.\n\nIf the deploy script fails, read [the service overview](/link/%d).\n\n## Rollback\n\nRun the script with `--rollback`.", s["OVERVIEW"])})
	s["TEMPLATE"] = a.create(t, "/api/pages", map[string]any{"book_id": s["HANDBOOK"], "name": "Runbook template", "priority": 3, "markdown": "Template body."})
	s["DRAFT"] = a.create(t, "/api/pages", map[string]any{"book_id": s["HANDBOOK"], "name": "Unfinished notes", "priority": 4, "markdown": "Half-written notes."})
	s["WIFI"] = a.create(t, "/api/pages", map[string]any{"book_id": s["OFFICE"], "name": "Guest wifi", "priority": 1, "markdown": "The guest network is **marmot-guest**."})
	s["ROTA"] = a.create(t, "/api/pages", map[string]any{"book_id": s["HANDBOOK"], "name": "Editors rota", "priority": 5, "markdown": trapLimited})
	s["PEOPLE"] = a.create(t, "/api/books", map[string]any{"name": "People", "description": trapLimited})
	s["SALARIES"] = a.create(t, "/api/pages", map[string]any{"book_id": s["PEOPLE"], "name": "Salaries", "priority": 1, "markdown": trapLimited})
	s["PAYDAY"] = a.create(t, "/api/pages", map[string]any{"book_id": s["PEOPLE"], "name": "Payday", "priority": 2, "markdown": "Payday is the last Friday of the month."})
	s["COMPANY"] = a.create(t, "/api/shelves", map[string]any{"name": "Company", "description": "Everything the company writes down.", "books": []int64{s["HANDBOOK"], s["OFFICE"]}, "tags": tags("scope", "company")})

	a.call(t, http.MethodPut, fmt.Sprintf("/api/content-permissions/book/%d", s["HANDBOOK"]), map[string]any{"owner_id": s["ADA"]}, nil)
	editors := map[string]any{"role_permissions": []any{map[string]any{"role_id": 2, "view": true, "create": true, "update": true, "delete": false}}, "fallback_permissions": fallback(false)}
	a.call(t, http.MethodPut, fmt.Sprintf("/api/content-permissions/page/%d", s["ROTA"]), editors, nil)
	a.call(t, http.MethodPut, fmt.Sprintf("/api/content-permissions/book/%d", s["PEOPLE"]), editors, nil)
	a.call(t, http.MethodPut, fmt.Sprintf("/api/content-permissions/page/%d", s["PAYDAY"]), map[string]any{"fallback_permissions": fallback(true)}, nil)
	sql(t, fmt.Sprintf("UPDATE entity_page_data SET template = 1 WHERE page_id = %d; UPDATE entity_page_data SET draft = 1 WHERE page_id = %d", s["TEMPLATE"], s["DRAFT"]))
	a.call(t, http.MethodPost, "/api/comments", map[string]any{"page_id": s["DEPLOY"], "html": "<p>" + trapComment + ", from " + trapEmail + "</p>"}, nil)
	var deploy struct {
		Markdown string `json:"markdown"`
	}
	a.call(t, http.MethodGet, fmt.Sprintf("/api/pages/%d", s["DEPLOY"]), nil, &deploy)
	a.call(t, http.MethodPut, fmt.Sprintf("/api/pages/%d", s["DEPLOY"]), map[string]any{"markdown": deploy.Markdown, "changelog": trapChangelog}, nil)
	return s
}

func TestBookStack(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	fx.Exec(t, "bookstack", nil, "php", "/fixture/token.php", tokenID, tokenSecret)

	host := "127.0.0.1:" + fx.Port(t, "bookstack", 80)
	a := wikiAPI{base: "http://" + host}
	s := seed(t, a)
	vars := s.vars(host)
	if harness.Breaking() {
		// Break: the overview becomes a template before the first run, so its asset, its documentation and its edges are missing.
		sql(t, fmt.Sprintf("UPDATE entity_page_data SET template = 1 WHERE page_id = %d", s["OVERVIEW"]))
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-bookstack"), "bookstack", map[string]any{
		"url": a.base, "token_id": tokenID, "token_secret": tokenSecret, "zone": zone,
	})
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

	// Documentation: the four pages carry their text, the runbook's as the Markdown it was written in.
	if run.DocumentationAdded != 4 {
		t.Errorf("first run added documentation to %d assets, want 4", run.DocumentationAdded)
	}
	mrn := func(kind, key string) string {
		return "mrn://asset/" + kind + "/bookstack@" + zone + `/"` + host + `".` + vars[key]
	}
	assertText(t, c, mrn("page", "DEPLOY"), "How to deploy the **orders** service.", "## Rollback", fmt.Sprintf("[the service overview](/link/%d)", s["OVERVIEW"]))
	assertText(t, c, mrn("page", "OVERVIEW"), "The orders service takes payments and hands them to billing.", "> Never deploy on Fridays.")

	// Privacy: no trap appears in any asset or document.
	for _, as := range want.Assets {
		raw := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, as.MRN), nil).Body)
		raw += string(c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(as.MRN), nil).Body)
		for _, trap := range []string{trapEmail, trapComment, trapChangelog, trapLimited, "admin@admin.com"} {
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

	// Removal: deleting the wifi page sends it to the recycle bin, and the run withdraws its asset and its edge.
	a.call(t, http.MethodDelete, fmt.Sprintf("/api/pages/%d", s["WIFI"]), nil, nil)
	gone := []string{mrn("page", "WIFI")}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a page deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	// Limiting: the payday page takes the limits of its book again, so only editors may see it and the run withdraws it.
	a.call(t, http.MethodPut, fmt.Sprintf("/api/content-permissions/page/%d", s["PAYDAY"]), map[string]any{"fallback_permissions": map[string]any{"inheriting": true}}, nil)
	gone = append(gone, mrn("page", "PAYDAY"))
	fourth := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 1 {
		t.Errorf("run after limiting a page deleted %d assets, want 1", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	testTools(t, a, s)
}

func assertText(t *testing.T, c *harness.Client, mrn string, parts ...string) {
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
	for _, part := range parts {
		if !strings.Contains(docs[0].Content, part) {
			t.Errorf("%s's document is %q, want it to hold %q", mrn, docs[0].Content, part)
		}
	}
}
