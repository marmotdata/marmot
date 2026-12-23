//go:build e2e

package docker

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func build(t *testing.T, dir, name string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path(dir)
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", name, err, b)
	}
	return out
}

// testTools reads through the plugin protocol with the lambda fixture's toolcall, which drives any plugin binary, because the OSS server has no endpoint for a tool.
func testTools(t *testing.T, host string) {
	plugin, toolcall := build(t, "../../../../plugins/docker", "marmot-plugin-docker"), build(t, "../lambda/fixture/toolcall", "toolcall")
	docker := func(args ...string) string {
		return strings.TrimSpace(fx.Exec(t, "dind", nil, append([]string{"docker"}, args...)...))
	}
	read := func(tool string, params map[string]any) map[string]any {
		t.Helper()
		in, err := json.Marshal(map[string]any{
			"binary": plugin, "config": map[string]any{"host": host}, "op": "execute",
			"request": map[string]any{"tool": tool, "params": params, "identity": "user:e2e@example.com", "origin": "task_run:e2e"},
		})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolcall)
		cmd.Stdin = bytes.NewReader(in)
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("toolcall %s: %v", tool, err)
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("%s shows a planted secret: %s", tool, raw)
		}
		var answer struct {
			Result struct{ Output map[string]any }
			Error  string
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Error != "" {
			t.Fatalf("%s answered %s (%v)", tool, raw, err)
		}
		return answer.Result.Output
	}

	fx.Exec(t, "dind", nil, "docker", "run", "-d", "--name", "loop", "--restart", "always", "home/db:1", "sh", "-c", "echo started; echo token=MARMOT_CANARY_e2e >&2; exit 5")
	fx.Exec(t, "dind", nil, "sh", "-c", "docker run --name broken home/db:1 '/bin/nope --password=MARMOT_CANARY_e2e' || true")

	deadline := time.Now().Add(30 * time.Second)
	for docker("inspect", "loop", "--format", "{{.RestartCount}}") == "0" && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	loop := read("container_status", map[string]any{"container": "loop"})
	if loop["last_exit_code"] != 5.0 || loop["restart_policy"] != "always" || loop["restart_count"].(float64) < 1 {
		t.Errorf("container_status of a crash loop: %v", loop)
	}
	broken := read("container_status", map[string]any{"container": "broken"})
	if text, _ := broken["error"].(string); !strings.Contains(text, "no such file or directory") {
		t.Errorf("container_status of a container that cannot start gives the error %q", text)
	}

	logs := read("container_logs", map[string]any{"container": "loop", "tail_lines": 50})
	lines, _ := logs["lines"].([]any)
	if !slices.Contains(lines, any("started")) || !slices.Contains(lines, any("token=[REDACTED]")) || logs["redacted"] != true {
		t.Errorf("container_logs: %v", logs)
	}

	stats := read("container_stats", map[string]any{"container": "media-web-1"})
	if stats["memory_bytes"].(float64) <= 0 || stats["memory_limit_bytes"].(float64) <= 0 || stats["processes"].(float64) < 1 {
		t.Errorf("container_stats: %v", stats)
	}
}
