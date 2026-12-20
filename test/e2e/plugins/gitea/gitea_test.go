//go:build e2e

// Package gitea tests the gitea plugin against a real Gitea seeded through its API: an organisation with a busy repository (topics, Python code, a workflow, a branch with an open pull request, a labelled issue, a team that writes to it and a linked package), a quiet one, an archived one and a private one. The plugin signs in as a member of a read-only team with a read-scoped token, as its README documents.
package gitea

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-gitea")

var fx = harness.NewFixture("gitea")

const (
	admin, adminPassword   = "e2e-admin", "e2e-Admin-Pass-1"
	reader, readerPassword = "reader", "e2e-Reader-Pass-1"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// api calls Gitea's API as user and decodes the reply into out when it is not nil.
func api(t *testing.T, base, user, password, method, path string, body any, out any) {
	t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, base+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(user, password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decoding %s: %v", method, path, raw, err)
		}
	}
}

func file(t *testing.T, name string) string {
	return base64.StdEncoding.EncodeToString(fx.File(t, "fixture/files/"+name))
}

// seed creates the fixture through Gitea's API and returns a read-scoped token of a member of a read-only team.
func seed(t *testing.T, base string) string {
	t.Helper()
	as := func(method, path string, body, out any) { api(t, base, admin, adminPassword, method, path, body, out) }

	fx.Exec(t, "gitea", nil, "gitea", "admin", "user", "create", "--admin", "--username", admin, "--password", adminPassword,
		"--email", "admin@example.com", "--must-change-password=false")
	as(http.MethodPost, "/api/v1/admin/users", map[string]any{"username": reader, "email": "reader@example.com", "password": readerPassword, "must_change_password": false}, nil)

	as(http.MethodPost, "/api/v1/orgs", map[string]any{"username": "analytics", "full_name": "Analytics", "description": "Data team", "website": "https://analytics.example.com", "visibility": "public"}, nil)
	newRepo := func(name, description string, private bool) {
		as(http.MethodPost, "/api/v1/orgs/analytics/repos", map[string]any{"name": name, "description": description, "private": private, "auto_init": true, "readme": "Default", "default_branch": "main"}, nil)
	}
	newRepo("pipelines", "Batch pipelines", false)
	newRepo("warehouse-models", "dbt models", false)
	newRepo("legacy-reports", "Old reports", false)
	newRepo("secrets", "Credentials store", true)
	as(http.MethodPatch, "/api/v1/repos/analytics/legacy-reports", map[string]any{"archived": true}, nil)

	// pipelines: topics, code and a workflow on main, then a branch that changes the code.
	as(http.MethodPut, "/api/v1/repos/analytics/pipelines/topics", map[string]any{"topics": []string{"etl", "orders"}}, nil)
	as(http.MethodPost, "/api/v1/repos/analytics/pipelines/contents", map[string]any{"branch": "main", "message": "Add the orders loader", "files": []map[string]any{
		{"operation": "create", "path": "orders.py", "content": file(t, "orders.py")},
		{"operation": "create", "path": ".gitea/workflows/ci.yml", "content": file(t, ".gitea/workflows/ci.yml")},
	}}, nil)
	var current struct {
		SHA string `json:"sha"`
	}
	as(http.MethodGet, "/api/v1/repos/analytics/pipelines/contents/orders.py?ref=main", nil, &current)
	as(http.MethodPost, "/api/v1/repos/analytics/pipelines/contents", map[string]any{"branch": "main", "new_branch": "feature/dedupe", "message": "Drop duplicate orders", "files": []map[string]any{
		{"operation": "update", "path": "orders.py", "content": file(t, "orders_dedupe.py"), "sha": current.SHA},
	}}, nil)

	var dq struct {
		ID int64 `json:"id"`
	}
	as(http.MethodPost, "/api/v1/repos/analytics/pipelines/labels", map[string]any{"name": "data-quality", "color": "#d93f0b"}, &dq)
	as(http.MethodPost, "/api/v1/repos/analytics/pipelines/pulls", map[string]any{"title": "Dedupe orders", "body": "Keeps one row per order_id.", "head": "feature/dedupe", "base": "main", "labels": []int64{dq.ID}}, nil)
	as(http.MethodPost, "/api/v1/repos/analytics/pipelines/issues", map[string]any{"title": "Orders double counted", "body": "Daily totals are about twice the shop's figures.", "labels": []int64{dq.ID}}, nil)

	// warehouse-models: a closed issue, which discovery leaves out.
	var closed struct {
		Number int64 `json:"number"`
	}
	as(http.MethodPost, "/api/v1/repos/analytics/warehouse-models/issues", map[string]any{"title": "Rename stg_orders"}, &closed)
	as(http.MethodPatch, fmt.Sprintf("/api/v1/repos/analytics/warehouse-models/issues/%d", closed.Number), map[string]any{"state": "closed"}, nil)

	// Teams: data-eng writes to pipelines, so it owns it; readers reads everything and holds the plugin's user.
	var dataEng, readers struct {
		ID int64 `json:"id"`
	}
	as(http.MethodPost, "/api/v1/orgs/analytics/teams", map[string]any{"name": "data-eng", "permission": "write", "includes_all_repositories": false,
		"units": []string{"repo.code", "repo.issues", "repo.pulls", "repo.actions"}}, &dataEng)
	as(http.MethodPut, fmt.Sprintf("/api/v1/teams/%d/repos/analytics/pipelines", dataEng.ID), nil, nil)
	as(http.MethodPost, "/api/v1/orgs/analytics/teams", map[string]any{"name": "readers", "permission": "read", "includes_all_repositories": true,
		"units": []string{"repo.code", "repo.issues", "repo.pulls", "repo.actions", "repo.packages", "repo.releases", "repo.wiki"}}, &readers)
	as(http.MethodPut, fmt.Sprintf("/api/v1/teams/%d/members/%s", readers.ID, reader), nil, nil)

	// A generic package linked to pipelines.
	as(http.MethodPut, "/api/packages/analytics/generic/orders-export/1.0.0/orders.csv", []byte("order_id,total\n1,9.99\n"), nil)
	as(http.MethodPost, "/api/v1/packages/analytics/generic/orders-export/-/link/pipelines", nil, nil)

	// Gitea counts languages after the push, in the background.
	deadline := time.Now().Add(time.Minute)
	for {
		var languages map[string]int64
		as(http.MethodGet, "/api/v1/repos/analytics/pipelines/languages", nil, &languages)
		if len(languages) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Gitea did not count the languages of pipelines within a minute")
		}
		time.Sleep(time.Second)
	}

	var token struct {
		SHA1 string `json:"sha1"`
	}
	api(t, base, reader, readerPassword, http.MethodPost, "/api/v1/users/"+reader+"/tokens", map[string]any{"name": "marmot",
		"scopes": []string{"read:repository", "read:organization", "read:issue", "read:user", "read:package"}}, &token)
	if token.SHA1 == "" {
		t.Fatal("Gitea returned no token")
	}
	return token.SHA1
}

func TestGitea(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "gitea", 3000)
	token := seed(t, base)
	if harness.Breaking() {
		// Break: the open issue is closed, so its asset and its edge go.
		api(t, base, admin, adminPassword, http.MethodPatch, "/api/v1/repos/analytics/pipelines/issues/2", map[string]any{"state": "closed"}, nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-gitea"), "gitea", map[string]any{
		"url": base, "owner": "analytics", "token": token, "zone": zone, "include_packages": true,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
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

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting warehouse-models removes the repository and its branch with their edges.
	api(t, base, admin, adminPassword, http.MethodDelete, "/api/v1/repos/analytics/warehouse-models", nil, nil)
	gone := []string{
		"mrn://asset/repository/gitea@" + zone + "/analytics.warehouse-models",
		"mrn://asset/branch/gitea@" + zone + "/analytics.warehouse-models.main",
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a repository deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
