//go:build e2e

// Package docker runs the docker plugin through Marmot against a Docker daemon in its own container, seeded by fixture/seed.sh, once directly and otherwise through marmot docker-proxy, as people are told to run it, and checks what lands against expected.json, that no planted secret does, that a second run changes nothing, that a removed container's asset goes, that the tools read what the daemon says, and that an agent told of a container in trouble has it restarted once a person approves.
package docker

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

const (
	// canary is what fixture/seed.sh plants in environment values, labels, commands, a health check and an address.
	canary = "MARMOT_CANARY"
	// daemon is the hostname in compose.yml. The test stops when anything else answers, so it can never read this machine's own Docker.
	daemon = "marmot-e2e-dind"
)

var zone = harness.UniqueName("e2e-docker")

var fx = harness.NewFixture("docker")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// setup starts and seeds the daemon, puts the filter in front of it and returns the endpoints of both.
func setup(t *testing.T) (direct, filtered string) {
	t.Helper()
	fx.Up(t)
	direct = "tcp://127.0.0.1:" + fx.Port(t, "dind", 2375)
	if name := strings.TrimSpace(fx.Exec(t, "dind", nil, "docker", "-H", "tcp://127.0.0.1:2375", "info", "--format", "{{.Name}}")); name != daemon {
		t.Fatalf("the daemon is %q, not the fixture's", name)
	}
	fx.Exec(t, "dind", fx.File(t, "fixture/seed.sh"), "sh")

	filter, err := os.ReadFile(build(t, "../../../..", "marmot", "./cmd"))
	if err != nil {
		t.Fatal(err)
	}
	fx.Exec(t, "dind", filter, "sh", "-c", "cat > /usr/local/bin/marmot && chmod +x /usr/local/bin/marmot")
	fx.Exec(t, "dind", nil, "sh", "-c", "marmot docker-proxy --listen 0.0.0.0:2399 --all-addresses --level lifecycle > /tmp/filter.log 2>&1 & marmot docker-proxy --listen 0.0.0.0:2398 --all-addresses > /tmp/reads.log 2>&1 & for i in $(seq 50); do wget -qO- http://127.0.0.1:2399/version > /dev/null 2>&1 && exit 0; sleep 0.2; done; cat /tmp/filter.log; exit 1")
	return direct, "tcp://127.0.0.1:" + fx.Port(t, "dind", 2399)
}

func TestDocker(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	direct, host := setup(t)
	if harness.Breaking() {
		fx.Exec(t, "dind", fx.File(t, "fixture/break.sh"), "sh")
	}
	t.Run("Direct", func(t *testing.T) {
		// The same assets in a zone of their own.
		zone := harness.UniqueName("e2e-docker-direct")
		want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
		p := c.CreatePipeline(t, harness.UniqueName("e2e-docker-direct"), "docker", map[string]any{"host": direct, "zone": zone, "tags": []string{"e2e"}})
		t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
		run := c.RunPipeline(t, p.ID, 3*time.Minute)
		harness.RequireSucceeded(t, run)
		harness.AssertRunAssets(t, c, run, want)
		harness.AssertCatalog(t, c, want)
		noSecret(t, c, want)
	})
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-docker"), "docker", map[string]any{"host": host, "zone": zone, "tags": []string{"e2e"}})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	if first.AssetsCreated != *want.Run.AssetsCreated || first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d assets and %d edges, want %d and %d", first.AssetsCreated, first.LineageCreated, *want.Run.AssetsCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	noSecret(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertCatalog(t, c, want)

	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	fx.Exec(t, "dind", fx.File(t, "fixture/remove.sh"), "sh")
	gone := "mrn://asset/container/docker@" + zone + "/" + daemon + ".torrent"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a container deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)

	t.Run("Tools", func(t *testing.T) { testTools(t, direct, host) })
	t.Run("Agent", func(t *testing.T) { testAgent(t, c, host) })
}

func noSecret(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, mrn := range want.MRNs() {
		if body := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, mrn), nil).Body); strings.Contains(body, canary) {
			t.Errorf("a planted secret is in the catalog on %s", mrn)
		}
	}
}
