//go:build e2e

// Package couchbase tests the couchbase plugin: it initialises a Couchbase Server node, seeds a bucket, scope, collections, indexes and documents from fixture/, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that dropping a collection removes its asset.
package couchbase

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-couchbase")

var fx = harness.NewFixture("couchbase")

const (
	user     = "Administrator"
	password = "password"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func get(t *testing.T, rawURL string, out any) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.SetBasicAuth(user, password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK && out != nil {
		_ = json.Unmarshal(raw, out)
	}
	return resp.StatusCode
}

// query runs one SQL++ statement through the query service and returns its results, or the error text.
func query(t *testing.T, statement string) ([]json.RawMessage, string) {
	t.Helper()
	form := url.Values{"statement": {statement}}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8093/query/service", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(user, password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err.Error()
	}
	defer resp.Body.Close()
	var out struct {
		Status  string            `json:"status"`
		Results []json.RawMessage `json:"results"`
		Errors  []json.RawMessage `json:"errors"`
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	if out.Status != "success" {
		return nil, string(raw)
	}
	return out.Results, ""
}

// apply runs each statement in a fixture file, retrying a statement while the query service does not yet see a new collection; that waits on the fixture, never on an assertion.
func apply(t *testing.T, file string) {
	t.Helper()
	sc := bufio.NewScanner(bytes.NewReader(fx.File(t, file)))
	for sc.Scan() {
		stmt := strings.TrimSpace(sc.Text())
		if stmt == "" {
			continue
		}
		deadline := time.Now().Add(2 * time.Minute)
		for {
			_, errText := query(t, stmt)
			if errText == "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %s", stmt, errText)
			}
			time.Sleep(time.Second)
		}
	}
}

// settle waits until every index is online and the bucket's item count is the one wanted, because Couchbase builds indexes and updates bucket stats asynchronously.
func settle(t *testing.T, items int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	last := ""
	for time.Now().Before(deadline) {
		pending, errText := query(t, "SELECT RAW COUNT(*) FROM system:indexes WHERE state != 'online'")
		var bucket struct {
			BasicStats struct {
				ItemCount int64 `json:"itemCount"`
			} `json:"basicStats"`
		}
		get(t, "http://127.0.0.1:8091/pools/default/buckets/shop", &bucket)
		if errText == "" && len(pending) == 1 && string(pending[0]) == "0" && bucket.BasicStats.ItemCount == items {
			return
		}
		last = errText
		time.Sleep(time.Second)
	}
	t.Fatalf("couchbase did not settle at %d items with all indexes online within 2m: %s", items, last)
}

func TestCouchbase(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	fx.Exec(t, "couchbase", fx.File(t, "fixture/init.sh"), "bash", "-s")
	apply(t, "fixture/seed.n1ql")
	items := int64(5)
	if harness.Breaking() {
		apply(t, "fixture/break.n1ql")
		items++
	}
	settle(t, items)

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	p := c.CreatePipeline(t, harness.UniqueName("e2e-couchbase"), "couchbase", map[string]any{
		"connection_string": "couchbase://127.0.0.1", "username": user, "password": password, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields, columns and lineage.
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

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.Repoint(c, p, func(config map[string]any) { config["connection_string"] = "couchbase://127.0.0.2" }))

	// Removal: drop sales.customers; its asset and edge go, and the bucket counts one collection and two items fewer.
	apply(t, "fixture/remove.n1ql")
	settle(t, items-2)
	gone := "mrn://asset/collection/couchbase@" + zone + "/shop.sales.customers"
	after := want.Without(gone)
	bucket := "mrn://asset/bucket/couchbase@" + zone + "/shop"
	for i := range after.Assets {
		if after.Assets[i].MRN == bucket {
			md := map[string]any{}
			for k, v := range after.Assets[i].Metadata {
				md[k] = v
			}
			md["collection_count"], md["item_count"] = 2, items-2
			after.Assets[i].Metadata = md
		}
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a collection deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, after, gone)
}
