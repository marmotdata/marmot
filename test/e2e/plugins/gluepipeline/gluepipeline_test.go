//go:build e2e

// Package gluepipeline seeds a Moto server with the Glue workflow, triggers, jobs and crawler in fixture/seed.py, catalogues the jobs, crawler and database with a glue pipeline in the same zone and the bucket with a zoneless s3 pipeline, runs the gluepipeline plugin through Marmot and checks its assets against expected.json and its edges to the other assets against fixture/cross_lineage.json, then checks a second run changes nothing and that deleting a trigger removes its task and edges.
package gluepipeline

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("gluepipeline")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func seed(t *testing.T, prefix string) string {
	t.Helper()
	fx.Up(t)
	endpoint := "http://127.0.0.1:" + fx.Port(t, "moto", 5000)
	resp, err := http.Post(endpoint+"/moto-api/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("resetting moto: %v", err)
	}
	resp.Body.Close()
	py(t, "fixture/seed.py", prefix)
	return endpoint
}

func py(t *testing.T, file, prefix string) {
	t.Helper()
	fx.Exec(t, "moto", fx.File(t, file), "python", "-", prefix)
}

// crossEdges reads fixture/cross_lineage.json, the edges from or to assets other plugins own.
func crossEdges(t *testing.T, vars map[string]string) []harness.ExpectedLineage {
	t.Helper()
	raw := os.Expand(string(fx.File(t, "fixture/cross_lineage.json")), func(k string) string { return vars[k] })
	var edges []harness.ExpectedLineage
	if err := json.Unmarshal([]byte(raw), &edges); err != nil {
		t.Fatalf("decoding cross_lineage.json: %v", err)
	}
	return edges
}

// assertEdges checks that each edge is in the lineage of its source asset.
func assertEdges(t *testing.T, c *harness.Client, edges []harness.ExpectedLineage) {
	t.Helper()
	for _, e := range edges {
		id := c.Resolve(t, e.Source)
		if id == "" {
			t.Errorf("edge source %s is not in Marmot", e.Source)
			continue
		}
		found := false
		for _, g := range c.Lineage(t, id, 1).Edges {
			if g.Source == e.Source && g.Target == e.Target && g.Type == e.Type {
				found = true
			}
		}
		if !found {
			t.Errorf("missing lineage edge %s -[%s]-> %s", e.Source, e.Type, e.Target)
		}
	}
}

func run(t *testing.T, c *harness.Client, plugin string, config map[string]any) *harness.JobRun {
	t.Helper()
	p := c.CreatePipeline(t, harness.UniqueName("e2e-gluepipeline-"+plugin), plugin, config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	r := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, r)
	return r
}

func TestGluePipeline(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	prefix := fmt.Sprintf("e2e%d", time.Now().UnixNano()%1_000_000_000)
	endpoint := seed(t, prefix)
	if harness.Breaking() {
		py(t, "fixture/break.py", prefix)
	}
	creds := map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}
	zone := harness.UniqueName("e2e-gluepipeline")

	// The jobs, crawler and database the workflow points at come from the glue plugin in the same zone; the crawler's bucket from a zoneless s3 pipeline, because gluepipeline names buckets without a zone.
	run(t, c, "glue", map[string]any{"credentials": creds, "zone": zone})
	run(t, c, "s3", map[string]any{"credentials": creds})

	vars := map[string]string{"ZONE": zone, "P": prefix}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)
	cross := crossEdges(t, vars)
	// The harness counts every edge that touches an expected asset (P2-11), so the cross-plugin edges are part of the expectation as well as checked by assertEdges.
	want.Lineage = append(want.Lineage, cross...)
	// AssertCatalog reads lineage from the expected assets only, so it gets the edges that touch one; the two that join other plugins' assets (bucket FEEDS crawler, crawler PRODUCES database) are checked by AssertRunAssets and assertEdges.
	catalog := &harness.Expected{Plugin: want.Plugin, Trace: want.Trace, Assets: want.Assets, Run: want.Run}
	mine := map[string]bool{}
	for _, a := range want.Assets {
		mine[a.MRN] = true
	}
	for _, l := range want.Lineage {
		if mine[l.Source] || mine[l.Target] {
			catalog.Lineage = append(catalog.Lineage, l)
		}
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-gluepipeline"), "gluepipeline", map[string]any{
		"credentials":      creds,
		"tags":             []string{"e2e"},
		"tags_to_metadata": true,
		"zone":             zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, catalog)
	assertEdges(t, c, cross)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, catalog)
	assertEdges(t, c, cross)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, catalog, harness.CloseSource(c, p))

	// Removal: delete the trigger that runs the crawler; its task and every edge touching it go, and the workflow now counts two triggers.
	py(t, "fixture/remove.py", prefix)
	gone := "mrn://asset/task/glue@" + zone + "/e2e-nightly.e2e-after-transform"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a trigger deleted %d assets, want 1", third.AssetsDeleted)
	}
	after := catalog.Without(gone)
	for i, a := range after.Assets {
		if a.Type == "Pipeline" {
			md := map[string]any{}
			for k, v := range a.Metadata {
				md[k] = v
			}
			md["node_count"], md["trigger_count"] = 2, 2
			after.Assets[i].Metadata = md
		}
	}
	harness.AssertCatalog(t, c, after, gone)
	var kept []harness.ExpectedLineage
	for _, e := range cross {
		if e.Source != gone && e.Target != gone {
			kept = append(kept, e)
		}
	}
	assertEdges(t, c, kept)
}
