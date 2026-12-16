//go:build e2e

// Package gke tests the gke plugin, which has no endpoint setting: Google's token and GKE management APIs are answered by the stack's fail-closed HTTPS proxy from fixture/mappings (README.md), and the cluster they describe is a local k3s seeded from fixture/seed.yaml. The test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a cron job removes its asset.
package gke

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-gke")

var fx = harness.NewFixture("gke")

// googleHosts are the hosts the plugin calls; the proxy must have answered every request to them from a mapping.
var googleHosts = []string{"oauth2.googleapis.com", "container.googleapis.com"}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func kubectl(t *testing.T, args []string, file string) {
	t.Helper()
	fx.Exec(t, "k3s", fx.File(t, file), append([]string{"kubectl"}, args...)...)
}

// requireProxiedMarmot skips as SKIP-INFRA unless the running Marmot was started with the proxy's HTTPS_PROXY, so the plugin can never reach the real Google APIs with the test key.
func requireProxiedMarmot(t *testing.T, c *harness.Client, px *harness.Proxy) {
	t.Helper()
	pidFile := filepath.Join(filepath.Dir(c.T.Bin), "marmot.pid")
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Skipf("%s cannot read %s to check Marmot's proxy settings: %v", harness.InfraPrefix, pidFile, err)
	}
	env, err := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/environ")
	if err != nil {
		t.Skipf("%s cannot read Marmot's environment: %v", harness.InfraPrefix, err)
	}
	for _, kv := range strings.Split(string(env), "\x00") {
		if kv == "HTTPS_PROXY="+px.URL {
			return
		}
	}
	t.Skipf("%s Marmot was not started with HTTPS_PROXY=%s; pass the proxy's proxy.env to stack.sh up through E2E_EXTRA_ENV", harness.InfraPrefix, px.URL)
}

// testKey is a throwaway service account key made for this run; its token_uri is Google's, which only the proxy fake answers.
func testKey(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating a key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatalf("encoding the key: %v", err)
	}
	raw, _ := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "e2e-project",
		"private_key_id": "e2e",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "e2e@e2e-project.iam.gserviceaccount.com",
		"client_id":      "1",
		"token_uri":      "https://oauth2.googleapis.com/token",
	})
	return string(raw)
}

func TestGKE(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)
	requireProxiedMarmot(t, c, px)
	fx.Up(t)

	kubectl(t, []string{"apply", "-f", "-"}, "fixture/seed.yaml")
	if harness.Breaking() {
		kubectl(t, []string{"apply", "-f", "-"}, "fixture/break.yaml")
	}

	ca := fx.Exec(t, "k3s", nil, "cat", "/var/lib/rancher/k3s/server/tls/server-ca.crt")
	px.Load(t, fx.Path("fixture/mappings"), map[string]string{
		"K3S_PORT": fx.Port(t, "k3s", 6443),
		"K3S_CA":   base64.StdEncoding.EncodeToString([]byte(ca)),
	})

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-gke"), "gke", map[string]any{
		"project_id": "e2e-project", "location": "europe-west2", "cluster": "e2e-cluster",
		"credentials": map[string]any{"credentials_json": testKey(t)},
		"namespaces":  []string{"e2e-shop"}, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage, and no Google call the fake does not serve.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	px.RequireAllMatched(t, googleHosts...)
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
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, googleHosts...))

	// Removal: delete the cron job; its asset and edge go.
	kubectl(t, []string{"delete", "-f", "-"}, "fixture/remove.yaml")
	gone := "mrn://asset/cronjob/kubernetes@" + zone + "/e2e-cluster-e2e-shop-nightly"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a cron job deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, googleHosts...)
}
