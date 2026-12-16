//go:build e2e

// Package kubernetes runs the kubernetes plugin through Marmot against a k3s cluster in its own container, seeded from fixture/seed.yaml, and checks the cluster, namespaces, workloads, services and cron job that land against expected.json, then that a second run changes nothing and that deleting a deployment removes its asset.
package kubernetes

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-k8s")

var fx = harness.NewFixture("kubernetes")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func kubectl(t *testing.T, stdin []byte, args ...string) string {
	t.Helper()
	return fx.Exec(t, "k3s", stdin, append([]string{"kubectl"}, args...)...)
}

// waitForAccess waits until the service account token can read everything the plugin reads, because a fresh cluster grants a new role binding a moment after it is created and the plugin skips, with only a warning, a namespace it cannot read. This waits for the cluster to settle; it never retries an assertion.
func waitForAccess(t *testing.T, token string) {
	t.Helper()
	args := []string{"compose", "-p", fx.Project, "-f", fx.Path("compose.yml"), "exec", "-T", "k3s",
		"kubectl", "--kubeconfig=/dev/null", "--server=https://127.0.0.1:6443", "--certificate-authority=/var/lib/rancher/k3s/server/tls/server-ca.crt", "--token=" + token}
	checks := [][]string{
		{"get", "namespace", "e2e-shop", "e2e-ops"},
		{"-n", "e2e-shop", "get", "deployments,statefulsets,services,cronjobs,jobs"},
		{"-n", "e2e-ops", "get", "deployments,statefulsets,services,cronjobs"},
	}
	deadline := time.Now().Add(90 * time.Second)
	for _, check := range checks {
		for {
			out, err := exec.Command("docker", append(args, check...)...).CombinedOutput()
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Skipf("%s the service account could not read %v within 90s: %s", harness.InfraPrefix, check, out)
			}
			time.Sleep(time.Second)
		}
	}
}

func TestKubernetes(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	kubectl(t, fx.File(t, "fixture/seed.yaml"), "apply", "-f", "-")
	if harness.Breaking() {
		fx.Exec(t, "k3s", fx.File(t, "fixture/break.sh"), "sh")
	}
	token := strings.TrimSpace(kubectl(t, nil, "-n", "default", "create", "token", "marmot-e2e", "--duration=2h"))
	ca := fx.Exec(t, "k3s", nil, "cat", "/var/lib/rancher/k3s/server/tls/server-ca.crt")
	waitForAccess(t, token)

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "PLATFORM": "linux/" + runtime.GOARCH})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-kubernetes"), "kubernetes", map[string]any{
		"host": "https://127.0.0.1:" + fx.Port(t, "k3s", 6443), "token": token, "ca_certificate": ca,
		"cluster_name": "e2e", "namespaces": []string{"e2e-shop", "e2e-ops"}, "zone": zone, "tags": []string{"e2e"},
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

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the worker deployment; its asset and its CONTAINS edge go.
	fx.Exec(t, "k3s", fx.File(t, "fixture/remove.sh"), "sh")
	gone := "mrn://asset/deployment/kubernetes@" + zone + "/e2e-e2e-ops-worker"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a deployment deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
