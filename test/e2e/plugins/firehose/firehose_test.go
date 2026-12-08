//go:build e2e

// Package firehose seeds a Moto server with the delivery streams in fixture/seed.py and the Kinesis stream, buckets and Glue table they are wired to, catalogues those with zoneless s3, kinesis and glue pipelines, runs the firehose plugin through Marmot and checks its assets against expected.json and its cross-plugin edges against fixture/cross_lineage.json, then checks a second run changes nothing and that deleting a stream removes its asset and edges.
package firehose

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("firehose")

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
	p := c.CreatePipeline(t, harness.UniqueName("e2e-firehose-"+plugin), plugin, config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	r := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, r)
	return r
}

func TestFirehose(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	prefix := fmt.Sprintf("e2e%d", time.Now().UnixNano()%1_000_000_000)
	endpoint := seed(t, prefix)
	if harness.Breaking() {
		py(t, "fixture/break.py", prefix)
	}
	creds := map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}

	// The systems the streams read and write, catalogued without a zone because the firehose plugin names them without one.
	for _, plugin := range []string{"s3", "kinesis", "glue"} {
		run(t, c, plugin, map[string]any{"credentials": creds})
	}

	zone := harness.UniqueName("e2e-firehose")
	vars := map[string]string{"ZONE": zone, "P": prefix}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)
	cross := crossEdges(t, vars)
	// The harness counts every edge that touches an expected asset (P2-11), so the cross-plugin edges are part of the expectation as well as checked by assertEdges.
	want.Lineage = append(want.Lineage, cross...)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-firehose"), "firehose", map[string]any{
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
	harness.AssertCatalog(t, c, want)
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
	harness.AssertCatalog(t, c, want)
	assertEdges(t, c, cross)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the direct-put S3 stream; its asset and its edge to the bucket go, the other streams' edges stay.
	py(t, "fixture/remove.py", prefix)
	gone := "mrn://asset/deliverystream/firehose@" + zone + "/" + prefix + "-events-raw"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a stream deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	var kept []harness.ExpectedLineage
	for _, e := range cross {
		if e.Source == gone {
			if id := c.Resolve(t, e.Target); id != "" {
				for _, g := range c.Lineage(t, id, 1).Edges {
					if g.Source == gone {
						t.Errorf("edge %s -[%s]-> %s survived the stream's removal", g.Source, g.Type, g.Target)
					}
				}
			}
			continue
		}
		kept = append(kept, e)
	}
	assertEdges(t, c, kept)
}
