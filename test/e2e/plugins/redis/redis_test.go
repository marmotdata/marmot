//go:build e2e

// Package redis tests the redis plugin: it seeds keys into two logical databases of a real Redis from fixture/seed.redis, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that flushing a database removes its asset. Two more tests check the documented defaults of discover_all_databases and tls.
package redis

import (
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-redis")

var fx = harness.NewFixture("redis")

var seedOnce sync.Once

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func cli(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "redis", fx.File(t, file), "redis-cli")
}

func setup(t *testing.T) (*harness.Client, int) {
	t.Helper()
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	seedOnce.Do(func() {
		cli(t, "fixture/seed.redis")
		if harness.Breaking() {
			cli(t, "fixture/break.redis")
		}
	})
	port, err := strconv.Atoi(fx.Port(t, "redis", 6379))
	if err != nil {
		t.Fatalf("published port: %v", err)
	}
	return c, port
}

func expected(t *testing.T, port int, z string) *harness.Expected {
	t.Helper()
	return harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"PORT": strconv.Itoa(port), "ZONE": z})
}

// TestRedisDefaults leaves discover_all_databases out, which the config spec documents as default true, and expects every database holding keys, as with it set.
func TestRedisDefaults(t *testing.T) {
	c, port := setup(t)
	z := harness.UniqueName("e2e-redis-defaults")
	want := expected(t, port, z)
	p := c.CreatePipeline(t, harness.UniqueName("e2e-redis-defaults"), "redis", map[string]any{
		"host": "127.0.0.1", "port": port, "tls": false, "zone": z,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
}

// TestRedisTLSDefault leaves tls out, which the config spec documents as default true, so against this plaintext server the run must fail.
func TestRedisTLSDefault(t *testing.T) {
	c, port := setup(t)
	p := c.CreatePipeline(t, harness.UniqueName("e2e-redis-tls"), "redis", map[string]any{
		"host": "127.0.0.1", "port": port, "discover_all_databases": true, "zone": harness.UniqueName("e2e-redis-tls"),
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	if run.Status != "failed" {
		t.Errorf("a pipeline without tls ran %s against a plaintext server; the config spec documents tls as default true, so it should have tried TLS and failed", run.Status)
	}
}

// TestRedis runs last because its removal step flushes a database the other tests expect.
func TestRedis(t *testing.T) {
	c, port := setup(t)
	want := expected(t, port, zone)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-redis"), "redis", map[string]any{
		"host": "127.0.0.1", "port": port, "tls": false, "discover_all_databases": true, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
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

	// Removal: flush db3; a database without keys is not catalogued, so its asset goes.
	cli(t, "fixture/remove.redis")
	gone := "mrn://asset/database/redis@" + zone + "/db3"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after flushing a database deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
