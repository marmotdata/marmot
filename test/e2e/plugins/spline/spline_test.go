//go:build e2e

// Package spline tests the spline plugin against a real Spline REST gateway and ArangoDB, seeded through Spline's producer API with the execution plans and events in fixture/.
package spline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone = harness.UniqueName("e2e-spline")
	// prefix makes the S3 bucket names unique to the run, because the plugin addresses buckets by zone-less MRNs.
	prefix = harness.UniqueName("e2e-spl")
)

var fx = harness.NewFixture("spline")

const producerType = "application/vnd.absa.spline.producer.v1.2+json"

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func post(t *testing.T, url string, body []byte) {
	t.Helper()
	resp, err := http.Post(url, producerType, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("POST %s: %d %s", url, resp.StatusCode, raw)
	}
}

// seed posts the fixture's plans and events. orders-etl ran an hour and half an hour ago; archive-job ran three hours ago, so the removal step can prune it with a two-hour retention.
func seed(t *testing.T, base string) {
	t.Helper()
	now := time.Now()
	plans := strings.ReplaceAll(string(fx.File(t, "fixture/plans.json")), "${P}", prefix)
	var list []json.RawMessage
	if err := json.Unmarshal([]byte(plans), &list); err != nil {
		t.Fatalf("fixture/plans.json: %v", err)
	}
	for _, plan := range list {
		post(t, base+"/producer/execution-plans", plan)
	}
	events := strings.NewReplacer(
		"${T1}", strconv.FormatInt(now.Add(-time.Hour).UnixMilli(), 10),
		"${T2}", strconv.FormatInt(now.Add(-30*time.Minute).UnixMilli(), 10),
		"${T3}", strconv.FormatInt(now.Add(-3*time.Hour).UnixMilli(), 10),
	).Replace(string(fx.File(t, "fixture/events.json")))
	post(t, base+"/producer/execution-events", []byte(events))
	waitEvents(t, base, 3)
}

// waitEvents waits, with a deadline, until Spline's consumer API lists exactly n execution events. Spline searches events through an ArangoSearch view, which commits asynchronously, so a run started straight after seeding can see only some of them.
func waitEvents(t *testing.T, base string, n int) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	last := -1
	for time.Now().Before(deadline) {
		now := time.Now()
		url := fmt.Sprintf("%s/consumer/execution-events?timestampStart=%d&timestampEnd=%d&pageNum=1&pageSize=100", base, now.AddDate(0, 0, -7).UnixMilli(), now.Add(time.Minute).UnixMilli())
		resp, err := http.Get(url)
		if err == nil {
			var page struct {
				TotalCount int `json:"totalCount"`
			}
			err = json.NewDecoder(resp.Body).Decode(&page)
			resp.Body.Close()
			if err == nil {
				last = page.TotalCount
				if last == n {
					return
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("Spline lists %d execution events after a minute, want %d", last, n)
}

type external struct {
	Buckets []string              `json:"buckets"`
	Edges   []harness.LineageEdge `json:"edges"`
}

// createBuckets adds the S3 buckets the plans read and write as assets, the way the s3 plugin would, so the plugin's edges to them are stored.
func createBuckets(t *testing.T, c *harness.Client, ext *external) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, b := range ext.Buckets {
		name := prefix + "-" + b
		mrn := "mrn://asset/bucket/s3/" + name
		var out struct {
			ID string `json:"id"`
		}
		c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": name, "mrn": mrn, "type": "Bucket", "providers": []string{"S3"}}, http.StatusCreated, &out)
		ids[mrn] = out.ID
		t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+out.ID, nil) })
	}
	return ids
}

type edgeKey struct{ source, target, typ string }

// assertExternal checks that the edges among the pipelines and the buckets are exactly external_lineage.json, column lineage included.
func assertExternal(t *testing.T, c *harness.Client, ext *external, ids map[string]string) {
	t.Helper()
	got := map[edgeKey]harness.LineageEdge{}
	for _, id := range ids {
		for _, e := range c.Lineage(t, id, 1).Edges {
			if _, ok := ids[e.Source]; !ok {
				continue
			}
			if _, ok := ids[e.Target]; !ok {
				continue
			}
			got[edgeKey{e.Source, e.Target, e.Type}] = e
		}
	}
	want := map[edgeKey]harness.LineageEdge{}
	for _, e := range ext.Edges {
		want[edgeKey{e.Source, e.Target, e.Type}] = e
	}
	norm := func(in []harness.ColumnEdge) string {
		out := append([]harness.ColumnEdge{}, in...)
		sort.Slice(out, func(i, j int) bool { return out[i].ToColumn < out[j].ToColumn })
		b, _ := json.Marshal(out)
		return string(b)
	}
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			t.Errorf("missing lineage edge %s -[%s]-> %s", k.source, k.typ, k.target)
			continue
		}
		if norm(g.ColumnLineage) != norm(w.ColumnLineage) {
			t.Errorf("column lineage %s -[%s]-> %s differs\n got: %s\nwant: %s", k.source, k.typ, k.target, norm(g.ColumnLineage), norm(w.ColumnLineage))
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected lineage edge %s -[%s]-> %s", k.source, k.typ, k.target)
		}
	}
}

func TestSpline(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "spline", 8080)
	seed(t, base)
	if harness.Breaking() {
		// Break: a third orders-etl run lands, so its execution count and latest run change.
		post(t, base+"/producer/execution-events", []byte(fmt.Sprintf(`[{"planId": "6f1c3b8e-1a2b-4c3d-8e9f-000000000001", "timestamp": %d, "durationNs": 9000000000, "extra": {"appId": "app-20261208-0009"}}]`, time.Now().Add(-5*time.Minute).UnixMilli())))
		waitEvents(t, base, 4)
	}
	vars := map[string]string{"ZONE": zone, "P": prefix}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)
	var ext external
	if err := json.Unmarshal([]byte(os.Expand(string(fx.File(t, "external_lineage.json")), func(k string) string { return vars[k] })), &ext); err != nil {
		t.Fatalf("external_lineage.json: %v", err)
	}
	ids := createBuckets(t, c, &ext)
	// The run records every edge the plans describe, bucket to bucket included, so AssertRunAssets compares them all; AssertCatalog reads lineage from the expected assets only, so its expectation keeps the edges that touch one (P2-11). assertExternal checks the rest, column lineage included.
	runWant := &harness.Expected{Plugin: want.Plugin, Trace: want.Trace, Assets: want.Assets, Lineage: want.Lineage, Run: want.Run}
	mine := map[string]bool{}
	for _, a := range want.Assets {
		mine[a.MRN] = true
	}
	for _, e := range ext.Edges {
		l := harness.ExpectedLineage{Source: e.Source, Target: e.Target, Type: e.Type, ColumnLineage: e.ColumnLineage}
		runWant.Lineage = append(runWant.Lineage, l)
		if mine[e.Source] || mine[e.Target] {
			want.Lineage = append(want.Lineage, l)
		}
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-spline"), "spline", map[string]any{"host": base, "ui_host": "http://spline-ui.example.com", "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, runWant)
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
	for _, a := range want.Assets {
		ids[a.MRN] = c.Resolve(t, a.MRN)
	}
	assertExternal(t, c, &ext, ids)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, runWant)
	harness.AssertRunAssets(t, c, again, runWant)
	harness.AssertCatalog(t, c, want)
	assertExternal(t, c, &ext, ids)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: Spline's retention tool prunes archive-job's only run, so its Pipeline asset and the edges touching it go.
	fx.Exec(t, "admin", nil, "java", "-jar", "/admin.jar", "db-prune", "--non-interactive", "--retain-for", "2h", "arangodb://arangodb/spline")
	waitEvents(t, base, 2)
	gone := "mrn://asset/pipeline/spline@" + zone + "/archive-job"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after pruning archive-job deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	for _, e := range c.Lineage(t, ids["mrn://asset/bucket/s3/"+prefix+"-archive"], 1).Edges {
		if e.Source == gone || e.Target == gone {
			t.Errorf("edge %s -[%s]-> %s still touches the removed pipeline", e.Source, e.Type, e.Target)
		}
	}
}
