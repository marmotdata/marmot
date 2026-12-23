//go:build e2e

// Package mongodb tests the mongodb plugin: it seeds databases, collections and a view from fixture/seed.js into a real MongoDB, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that dropping a collection removes its asset. Two more tests check documented behaviour: the documented defaults and schema sampling.
package mongodb

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-mongo")

var fx = harness.NewFixture("mongodb")

var seedOnce sync.Once

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func mongosh(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "mongo", fx.File(t, file), "mongosh", "--quiet", "--norc")
}

// setup starts MongoDB, seeds it once per test binary and returns the published port.
func setup(t *testing.T) (*harness.Client, int) {
	t.Helper()
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	seedOnce.Do(func() {
		mongosh(t, "fixture/seed.js")
		if harness.Breaking() {
			mongosh(t, "fixture/break.js")
		}
	})
	port, err := strconv.Atoi(fx.Port(t, "mongo", 27017))
	if err != nil {
		t.Fatalf("published port: %v", err)
	}
	return c, port
}

func expected(t *testing.T, port int, z string) *harness.Expected {
	t.Helper()
	return harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"PORT": strconv.Itoa(port), "ZONE": z})
}

// TestMongoDBDefaults leaves every setting with a documented default out of the config (tls aside, which must be off for this plaintext server) and expects the same catalog as TestMongoDB, because the config spec documents include_databases, include_collections, include_views and exclude_system_dbs as default true.
func TestMongoDBDefaults(t *testing.T) {
	c, port := setup(t)
	z := harness.UniqueName("e2e-mongo-defaults")
	want := expected(t, port, z)
	p := c.CreatePipeline(t, harness.UniqueName("e2e-mongodb-defaults"), "mongodb", map[string]any{
		"host": "127.0.0.1", "port": port, "tls": false, "zone": z,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
}

// TestMongoDBSchemaSampled checks the documented schema inference and index recording (plugins/mongodb/README.md): shop.customers gets the columns of its three documents and inventory.stock records its _id and unique sku indexes. Written from the fixture before the first run.
func TestMongoDBSchemaSampled(t *testing.T) {
	c, port := setup(t)
	z := harness.UniqueName("e2e-mongo-schema")
	p := c.CreatePipeline(t, harness.UniqueName("e2e-mongodb-schema"), "mongodb", map[string]any{
		"host": "127.0.0.1", "port": port, "tls": false, "zone": z,
		"include_databases": true, "include_collections": true, "sample_schema": true, "exclude_system_dbs": true,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)

	want := map[string]map[string]string{
		"mrn://asset/collection/mongodb@" + z + "/shop.customers": {
			"columns": `[{"column_name":"_id","data_type":"int","is_nullable":false,"is_primary_key":true},{"column_name":"name","data_type":"string","is_nullable":false}]`,
			"indexes": `[{"name":"_id_","fields":"_id:1","unique":true}]`,
		},
		"mrn://asset/collection/mongodb@" + z + "/inventory.stock": {
			"columns": `[{"column_name":"_id","data_type":"int","is_nullable":false,"is_primary_key":true},{"column_name":"qty","data_type":"int","is_nullable":false},{"column_name":"sku","data_type":"string","is_nullable":false}]`,
			"indexes": `[{"name":"_id_","fields":"_id:1","unique":true},{"name":"sku_1","fields":"sku:1","unique":true}]`,
		},
	}
	for m, keys := range want {
		a := c.AssetByMRN(t, m)
		if a == nil {
			t.Errorf("asset %s is not in Marmot", m)
			continue
		}
		for key, w := range keys {
			if !jsonEqual(a.Schema[key], w) {
				t.Errorf("%s: schema.%s = %s, want %s", m, key, a.Schema[key], w)
			}
		}
	}
}

// jsonEqual reports whether two JSON texts hold the same value.
func jsonEqual(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// TestMongoDBViewPipeline checks the view's pipeline metadata against expected.json: the aggregation pipeline from listCollections as relaxed extended JSON.
func TestMongoDBViewPipeline(t *testing.T) {
	c, port := setup(t)
	z := harness.UniqueName("e2e-mongo-view")
	want := expected(t, port, z)
	p := c.CreatePipeline(t, harness.UniqueName("e2e-mongodb-view"), "mongodb", map[string]any{
		"host": "127.0.0.1", "port": port, "tls": false, "zone": z,
		"include_databases": true, "include_collections": true, "include_views": true, "exclude_system_dbs": true,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	for _, w := range want.Assets {
		if w.Type != "View" {
			continue
		}
		a := c.AssetByMRN(t, w.MRN)
		if a == nil {
			t.Fatalf("asset %s is not in Marmot", w.MRN)
		}
		if a.Metadata["pipeline"] != w.Metadata["pipeline"] {
			t.Errorf("%s: metadata.pipeline = %q, want %q", w.MRN, a.Metadata["pipeline"], w.Metadata["pipeline"])
		}
	}
}

// TestMongoDB runs last because its removal step drops a collection the other tests expect.
func TestMongoDB(t *testing.T) {
	c, port := setup(t)
	want := expected(t, port, zone)
	// The view's pipeline value is checked exactly by TestMongoDBViewPipeline (a known plugin bug), so here it must only be present.
	for i := range want.Assets {
		if want.Assets[i].Type == "View" {
			delete(want.Assets[i].Metadata, "pipeline")
			if want.Assets[i].VolatileMetadata == nil {
				want.Assets[i].VolatileMetadata = harness.VolatileKeys{}
			}
			// plugins/mongodb/mongodb/collection.go:118 sets the pipeline from viewPipelineJSON (collection.go:188), a non-empty JSON string.
			want.Assets[i].VolatileMetadata["pipeline"] = "nonempty"
		}
	}

	// Every documented default is spelled out, because the plugin does not apply them (TestMongoDBDefaults); tls is off for this plaintext server.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-mongodb"), "mongodb", map[string]any{
		"host": "127.0.0.1", "port": port, "tls": false, "zone": zone,
		"include_databases": true, "include_collections": true, "include_views": true, "include_indexes": true,
		"sample_schema": true, "use_random_sampling": true, "exclude_system_dbs": true,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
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
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop events; its asset and edge go, and the shop database's stats lose its collection, index and 61 bytes.
	mongosh(t, "fixture/remove.js")
	gone := "mrn://asset/collection/mongodb@" + zone + "/shop.events"
	after := want.Without(gone)
	shop := "mrn://asset/database/mongodb@" + zone + "/shop"
	for i := range after.Assets {
		if after.Assets[i].MRN == shop {
			md := map[string]any{}
			for k, v := range after.Assets[i].Metadata {
				md[k] = v
			}
			md["collection_count"], md["index_count"] = 2, 2
			after.Assets[i].SizeBytes = 192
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
