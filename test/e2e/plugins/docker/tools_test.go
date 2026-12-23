//go:build e2e

package docker

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func build(t *testing.T, dir, name, pkg string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = fx.Path(dir)
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", name, err, b)
	}
	return out
}

// testTools reads through the plugin protocol with the lambda fixture's toolcall, which drives any plugin binary, because the OSS server has no endpoint for a tool. Every answer is asked for directly and through the filter.
func testTools(t *testing.T, direct, filtered string) {
	plugin, toolcall := build(t, "../../../../plugins/docker", "marmot-plugin-docker", "."), build(t, "../lambda/fixture/toolcall", "toolcall", ".")
	docker := func(args ...string) string {
		return strings.TrimSpace(fx.Exec(t, "dind", nil, append([]string{"docker"}, args...)...))
	}
	read := func(host, tool string, params map[string]any) map[string]any {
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
	fx.Exec(t, "dind", nil, "sh", "-c", "docker run --name broken -p 7070:70 home/db:1 '/bin/nope --opt \"q\" -p MARMOT_CANARY_e2e' || true")
	fx.Exec(t, "dind", nil, "sh", "-c", "docker volume create --opt type=cifs --opt device=//127.0.0.1/films --opt o=addr=127.0.0.1,username=u,pass=MARMOT_CANARY_e2e nas && docker run --name films -v nas:/films home/db:1 || true")
	deadline := time.Now().Add(30 * time.Second)
	for docker("inspect", "loop", "--format", "{{.RestartCount}}") == "0" && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}

	still := map[string][2]map[string]any{}
	for i, host := range []string{direct, filtered} {
		loop := read(host, "container_status", map[string]any{"container": "loop"})
		// Between two crashes it runs for a moment, and Docker has no exit code then.
		for deadline := time.Now().Add(30 * time.Second); loop["state"] == "running" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if code, shown := loop["last_exit_code"]; shown {
				t.Errorf("a running container has the exit code %v", code)
			}
			loop = read(host, "container_status", map[string]any{"container": "loop"})
		}
		if loop["last_exit_code"] != 5.0 || loop["restart_policy"] != "always" || loop["restart_count"].(float64) < 1 {
			t.Errorf("container_status of a crash loop: %v", loop)
		}
		for name, reason := range map[string]any{"broken": "its command could not be run", "films": "a mount failed", "media-web-1": nil} {
			got := read(host, "container_status", map[string]any{"container": name})
			if got["error"] != reason {
				t.Errorf("container_status of %s gives the error %v, want %v", name, got["error"], reason)
			}
			delete(got, "last_health_check") // its time moves on
			pair := still[name]
			pair[i] = got
			still[name] = pair
		}

		logs := read(host, "container_logs", map[string]any{"container": "loop", "tail_lines": 50})
		lines, _ := logs["lines"].([]any)
		if !slices.Contains(lines, any("started")) || !slices.Contains(lines, any("token=[REDACTED]")) || logs["redacted"] != true {
			t.Errorf("container_logs: %v", logs)
		}

		stats := read(host, "container_stats", map[string]any{"container": "media-web-1"})
		if stats["memory_bytes"].(float64) <= 0 || stats["memory_limit_bytes"].(float64) <= 0 || stats["processes"].(float64) < 1 {
			t.Errorf("container_stats: %v", stats)
		}
	}
	for name, pair := range still {
		if !reflect.DeepEqual(pair[0], pair[1]) {
			t.Errorf("container_status of %s differs:\ndirect   %v\nfiltered %v", name, pair[0], pair[1])
		}
	}
	if ports := still["broken"][1]["ports"]; !reflect.DeepEqual(ports, []any{"7070:70/tcp"}) {
		t.Errorf("a stopped container's ports through the filter are %v", ports)
	}
}
