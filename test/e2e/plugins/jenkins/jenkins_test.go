//go:build e2e

// Package jenkins tests the jenkins plugin against a real Jenkins LTS controller seeded from fixture/ref: four freestyle jobs linked by build triggers, a list view, the built-in node and an offline agent.
package jenkins

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone = harness.UniqueName("e2e-jenkins")
	fx   = harness.NewFixture("jenkins")
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// post sends a POST to Jenkins as the admin, with the crumb the session asks for.
func post(t *testing.T, base, path string) int {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, base+"/crumbIssuer/api/json", nil)
	req.SetBasicAuth("admin", "admin")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("asking Jenkins for a crumb: %v", err)
	}
	var crumb struct {
		Crumb string `json:"crumb"`
		Field string `json:"crumbRequestField"`
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err := json.Unmarshal(body, &crumb); err != nil {
		t.Fatalf("decoding the crumb: %v", err)
	}
	req, _ = http.NewRequest(http.MethodPost, base+path, nil)
	req.SetBasicAuth("admin", "admin")
	req.Header.Set(crumb.Field, crumb.Crumb)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestJenkins(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	base := "http://127.0.0.1:" + fx.Port(t, "jenkins", 8080)

	if harness.Breaking() {
		// Break: orders-etl is disabled, which expected.json says it is not.
		if s := post(t, base, "/job/orders-etl/disable"); s != http.StatusFound {
			t.Fatalf("disabling orders-etl: status %d", s)
		}
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-jenkins"), "jenkins", map[string]any{
		"url": base, "username": "admin", "api_token": "admin", "zone": zone,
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

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Jenkins unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting nightly-cleanup removes its Job and its edge from orders-etl.
	if s := post(t, base, "/job/nightly-cleanup/doDelete"); s != http.StatusFound {
		t.Fatalf("deleting nightly-cleanup: status %d", s)
	}
	gone := []string{"mrn://asset/job/jenkins@" + zone + "/nightly-cleanup"}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a job deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
