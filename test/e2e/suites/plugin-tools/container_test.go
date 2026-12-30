//go:build e2e

package plugintools

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/harness/infra"
)

// TestContainer runs a tool in the Docker image as the docs have people run it, with one volume at /var/lib/marmot and no setting that moves anything. Then it puts a new container in the old one's place and checks that the policy file and the audit log are still there.
//
// E2E_MARMOT_IMAGE names an image to test in place of one built from this checkout.
func TestContainer(t *testing.T) {
	t.Parallel()
	harness.RequireLocal(t, harness.LoadTarget(t))
	fx.Up(t)
	name := fx.Project + "-marmot"
	image := os.Getenv("E2E_MARMOT_IMAGE")
	must := func(out string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// begin is must for what starts a container, where a failure of Docker's own says nothing about Marmot.
	begin := func(out string, err error) {
		t.Helper()
		if err != nil && infra.Is(out) {
			t.Skipf("%s %v", harness.InfraPrefix, err)
		}
		must(out, err)
	}
	gone := func() { _, _ = docker(t, nil, "rm", "-f", name) }
	if image == "" {
		image = name + ":e2e"
		t.Cleanup(func() { _, _ = docker(t, nil, "image", "rm", image) })
		started := time.Now()
		if out, err := docker(t, nil, "build", "-t", image, filepath.Join(harness.Root(), "..", "..")); err != nil {
			if infra.Is(out) {
				t.Skipf("%s %v", harness.InfraPrefix, err)
			}
			t.Fatal(err)
		}
		t.Logf("built the image in %s", time.Since(started).Round(time.Second))
	}
	gone()
	t.Cleanup(func() { _, _ = docker(t, nil, "volume", "rm", name) })
	t.Cleanup(gone)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := docker(t, nil, "logs", "--tail", "60", name)
			t.Logf("the end of the container's log:\n%s", out)
		}
	})

	fx.Exec(t, "db", nil, "createdb", "-U", "marmot", "container")
	port, key := freePort(t), newKey(t)
	url := "http://127.0.0.1:" + port
	run := func() {
		t.Helper()
		args := []string{"run", "-d", "--name", name, "--network", fx.Project + "_default", "-p", "127.0.0.1:" + port + ":8080", "-v", name + ":/var/lib/marmot",
			"-e", "MARMOT_PLUGINS_ALLOWED_FILE_PATHS=/var/lib/marmot/counter"}
		for _, kv := range settings("db", "5432", "container", key) {
			args = append(args, "-e", kv)
		}
		begin(docker(t, nil, append(args, image)...))
	}
	up := func() {
		t.Helper()
		harness.Until(t, 90*time.Second, "the container answering", func() bool { return ready(url) })
	}
	write := func(path string, content []byte) {
		t.Helper()
		must(docker(t, content, "exec", "-i", name, "sh", "-c", "cat > "+path))
	}

	run()
	up()
	// The counter goes into the plugins folder by hand, as a plugin somebody made themselves does.
	const plugins, talker = "/var/lib/marmot/plugins", "/tmp/scriptedmodel"
	must(docker(t, nil, "exec", name, "mkdir", "-p", "-m", "755", plugins))
	for program, path := range map[string]string{"counter": plugins + "/marmot-plugin-e2ecounter", "scriptedmodel": talker} {
		built := filepath.Join(t.TempDir(), program)
		build(t, built, program)
		raw, err := os.ReadFile(built)
		if err != nil {
			t.Fatal(err)
		}
		write(path, raw)
		must(docker(t, nil, "exec", name, "chmod", "755", path))
	}
	write("/var/lib/marmot/counter", []byte("2"))
	begin(docker(t, nil, "restart", name))
	up()

	admin := signInFirstAdmin(t, url)
	counter := admin.CreatePipeline(t, "counter", "e2ecounter", map[string]any{"state_file": "/var/lib/marmot/counter"})
	switchTools(t, admin, counter.ID, "get_count", "put_count")
	serving(t, admin, counter.ID, "get_count", "put_count")
	holds := func(want string) {
		t.Helper()
		if got := must(docker(t, nil, "exec", name, "cat", "/var/lib/marmot/counter")); got != want {
			t.Fatalf("the counter is %q, want %q", got, want)
		}
	}
	script, err := json.Marshal(asking("put_count", map[string]any{"count": 4}))
	if err != nil {
		t.Fatal(err)
	}
	must(docker(t, nil, "exec", "-d", name, "sh", "-c", `"$0" talker "$1" > /tmp/model.url 2> /tmp/model.err`, talker, string(script)))
	var address string
	harness.Until(t, 30*time.Second, "the scripted model starting", func() bool {
		out, _ := docker(t, nil, "exec", name, "cat", "/tmp/model.url")
		address = strings.TrimSpace(out)
		return strings.HasPrefix(address, "http://")
	})
	connect(t, admin, address)
	p := asked(t, admin, runAgent(t, admin, saveAgent(t, admin, "put_count")), "put_count")
	holds("2")
	succeeded(t, approve(t, admin, p, ""))
	holds("4")

	// Marmot wrote the policy file. The docs have people change it like this.
	const policy = plugins + "/local-runner-policy.yaml"
	if got := must(docker(t, nil, "exec", name, "cat", policy)); !strings.Contains(got, "sole_admin: true") {
		t.Errorf("the policy file Marmot wrote: %s", got)
	}
	write(policy, []byte("approvals:\n  trust: marmot\n  max_age: 15m\n  sole_admin: true\ndefaults:\n  approvals: 1\ndeny:\n  - counter/put_count\n"))

	gone()
	run()
	up()
	// Until this container's own runner is connected, Marmot still counts on the one that was killed.
	var now runner
	harness.Until(t, 90*time.Second, "the new container running the tools", func() bool {
		admin.JSON(t, http.MethodGet, "/api/v1/local-runner", nil, http.StatusOK, &now)
		return now.Status == "leading" && now.Healthy
	})
	serving(t, admin, counter.ID, "get_count")
	for _, tool := range toolsOf(t, admin, counter.ID) {
		if tool.Name == "put_count" && (!tool.On || tool.Serving) {
			t.Errorf("the policy file denies put_count, which in the new container is %+v", tool)
		}
	}
	holds("4")
	if len(now.AuditFaults) != 0 {
		t.Errorf("the runner in the new container: %+v", now)
	}
	// Word for word the command in the docs.
	if out := must(docker(t, nil, "exec", name, "marmot", "ingest", "verify-audit-log", plugins+"/audit", "--with-database")); !strings.Contains(out, "The audit log is intact and matches what the database recorded") {
		t.Errorf("the check said %q", out)
	}
}
