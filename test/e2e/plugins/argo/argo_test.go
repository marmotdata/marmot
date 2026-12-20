//go:build e2e

// Package argo tests the argo plugin against a WireMock fake of the Argo Workflows and Argo CD REST APIs built from their published swagger (README.md): the fake serves fixture/mappings, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then that a second run changes nothing, that an unreachable server leaves the catalog alone and that a cron workflow the API stops listing loses its asset.
package argo

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// Zones are unique per test run, so runs against a reused Marmot never see each other's assets.
var (
	zone    = harness.UniqueName("e2e-argo")
	k8sZone = harness.UniqueName("e2e-argo-k8s")
	gitZone = harness.UniqueName("e2e-argo-git")
)

var fx = harness.NewFixture("argo")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// override posts each mapping in a fixture directory to WireMock's admin API; they carry a higher priority than fixture/mappings, so they replace the matching response.
func override(t *testing.T, base, dir string) {
	t.Helper()
	files, err := filepath.Glob(fx.Path(dir + "/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no mappings in %s: %v", dir, err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
		resp, err := http.Post(base+"/__admin/mappings", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("posting %s: %v", f, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("posting %s: status %d: %s", f, resp.StatusCode, body)
		}
	}
}

// catchAllID is the id of fixture/mappings/zz-catch-all.json, the 599 answer to anything the fake does not serve.
const catchAllID = "5990cafe-0000-4000-8000-000000000599"

// requireAllMatched fails the test when the plugin sent the fake any request that only the catch-all answered, such as one with the wrong token or query.
func requireAllMatched(t *testing.T, base string) {
	t.Helper()
	resp, err := http.Get(base + "/__admin/requests")
	if err != nil {
		t.Fatalf("reading the fake's request journal: %v", err)
	}
	defer resp.Body.Close()
	var journal struct {
		Requests []struct {
			Request struct {
				Method string `json:"method"`
				URL    string `json:"url"`
			} `json:"request"`
			StubMapping struct {
				ID string `json:"id"`
			} `json:"stubMapping"`
			WasMatched bool `json:"wasMatched"`
		} `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&journal); err != nil {
		t.Fatalf("decoding the fake's request journal: %v", err)
	}
	for _, r := range journal.Requests {
		if !r.WasMatched || r.StubMapping.ID == catchAllID {
			t.Errorf("the plugin called %s %s, which the fake does not serve (599)", r.Request.Method, r.Request.URL)
		}
	}
}

// seed creates the Kubernetes and GitHub assets those plugins would catalogue, so the plugin's edges to them are written and can be asserted. The CronJob, the GitLab repository and the hinted monitoring objects are left out on purpose.
func seed(t *testing.T, c *harness.Client) {
	t.Helper()
	for _, a := range []struct{ mrn, name, typ, provider string }{
		{"mrn://asset/namespace/kubernetes@" + k8sZone + "/shop", "shop", "Namespace", "Kubernetes"},
		{"mrn://asset/deployment/kubernetes@" + k8sZone + "/shop-shop-api", "shop/shop-api", "Deployment", "Kubernetes"},
		{"mrn://asset/service/kubernetes@" + k8sZone + "/shop-shop-api", "shop/shop-api", "Service", "Kubernetes"},
		{"mrn://asset/namespace/kubernetes@" + k8sZone + "/shop-jobs", "shop-jobs", "Namespace", "Kubernetes"},
		{"mrn://asset/statefulset/kubernetes@" + k8sZone + "/shop-jobs-redis", "shop-jobs/redis", "StatefulSet", "Kubernetes"},
		{"mrn://asset/repository/github@" + gitZone + "/acme.shop-deploy", "acme/shop-deploy", "Repository", "GitHub"},
	} {
		var out struct {
			ID string `json:"id"`
		}
		c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": a.name, "mrn": a.mrn, "type": a.typ, "providers": []string{a.provider}}, http.StatusCreated, &out)
		t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+out.ID, nil) })
	}
}

func TestArgo(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "argo", 8080)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "K8S_ZONE": k8sZone, "GIT_ZONE": gitZone})
	seed(t, c)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-argo"), "argo", map[string]any{
		"workflows_url": base, "workflows_token": "argo_e2e_workflows_token",
		"argocd_url": base + "/argo-cd", "argocd_token": "argo_e2e_argocd_token",
		"namespaces":    []string{"data"},
		"cluster_zones": map[string]string{"https://kubernetes.default.svc": k8sZone, "in-cluster": k8sZone},
		"git_zones":     map[string]string{"github.com": gitZone, "gitlab.com": gitZone},
		"zone":          zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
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

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with both servers unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: the API stops listing the hourly-report cron workflow; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/cronworkflow/argo-workflows@" + zone + "/data.hourly-report"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a cron workflow deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}
