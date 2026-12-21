//go:build e2e

// Package iglu runs the iglu plugin through Marmot against Snowplow's official Iglu Server, seeded over its API with public and private schemas, and against a static Iglu repository, and checks what lands against expected.json and expected_static.json; then that a second run changes nothing, that an unreachable server leaves the catalog alone, that an example email in a schema never reaches the catalog, and that a schema deleted from the server is removed with its vendor.
package iglu

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// superKey is the super API key fixture/iglu.hocon gives the server.
const superKey = "5fb3cf95-4a5f-4d0d-9b5c-1ad1f8d6e7a2"

var fx = harness.NewFixture("iglu")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// seed posts every schema in a fixture directory to the server, in file name order so versions arrive oldest first. A schema already there from an earlier run on a reused stack answers 409 and is left as it is.
func seed(t *testing.T, base, dir string, public bool) {
	t.Helper()
	files, err := filepath.Glob(fx.Path(dir + "/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no schemas in %s: %v", dir, err)
	}
	sort.Strings(files)
	url := base + "/api/schemas"
	if public {
		url += "?isPublic=true"
	}
	for _, f := range files {
		req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(fx.File(t, dir+"/"+filepath.Base(f))))
		req.Header.Set("apikey", superKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("seeding %s: %v", f, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusConflict {
			t.Fatalf("seeding %s: status %d: %s", f, resp.StatusCode, body)
		}
	}
}

func TestIglu(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "iglu", 8080)
	seed(t, base, "fixture/seed/public", true)
	seed(t, base, "fixture/seed/private", false)
	if harness.Breaking() {
		seed(t, base, "fixture/break", true)
	}

	zone, whZone := harness.UniqueName("e2e-iglu"), harness.UniqueName("e2e-iglu-wh")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "WH_ZONE": whZone})
	config := map[string]any{
		"url": base, "api_key": superKey,
		"warehouse": map[string]any{"technology": "snowflake", "database": "SNOWPLOW", "schema": "ATOMIC", "zone": whZone},
		"zone":      zone, "tags": []string{"e2e"},
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-iglu"), "iglu", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	requireNoExampleEmail(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the server unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	t.Run("StaticRepository", func(t *testing.T) { testStatic(t, c) })

	// Removal: the private schema is deleted from the server, so it and its vendor, which has no other schema, go.
	req, _ := http.NewRequest(http.MethodDelete, base+"/api/schemas/com.acme.internal/payroll_export/jsonschema/1-0-0", nil)
	req.Header.Set("apikey", superKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("deleting the private schema: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("deleting the private schema: status %d", resp.StatusCode)
	}
	gone := []string{
		"mrn://asset/vendor/iglu@" + zone + "/com.acme.internal",
		"mrn://asset/schema/iglu@" + zone + `/"com.acme.internal".payroll_export.jsonschema`,
	}
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after the schema was deleted deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}

// requireNoExampleEmail checks that the email in payroll_export's examples reached no asset: the plugin reads no examples.
func requireNoExampleEmail(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, m := range want.MRNs() {
		a := c.AssetByMRN(t, m)
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "jane.doe@example.com") {
			t.Errorf("asset %s holds the example email from the schema's examples", m)
		}
	}
}

// testStatic catalogues the static repository busybox serves, naming its schemas in schema_keys since it publishes no index, with Redshift lineage.
func testStatic(t *testing.T, c *harness.Client) {
	zone, rsZone := harness.UniqueName("e2e-iglu-static"), harness.UniqueName("e2e-iglu-rs")
	want := harness.LoadExpected(t, fx.Path("expected_static.json"), map[string]string{"ZONE": zone, "RS_ZONE": rsZone})
	config := map[string]any{
		"registry_type": "static", "url": "http://127.0.0.1:" + fx.Port(t, "iglu", 8000),
		"schema_keys": []string{"iglu:com.acme.web/page_view/jsonschema/1-0-0", "iglu:com.acme.web/page_view/jsonschema/2-0-0"},
		"warehouse":   map[string]any{"technology": "redshift", "database": "dev", "zone": rsZone},
		"zone":        zone, "tags": []string{"e2e"},
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-iglu-static"), "iglu", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	if first.AssetsCreated != *want.Run.AssetsCreated || first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d assets and %d edges, want %d and %d", first.AssetsCreated, first.LineageCreated, *want.Run.AssetsCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertCatalog(t, c, want)
}
