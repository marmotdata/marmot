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

type answer struct {
	Plan *struct {
		Precondition string
		Warnings     []string
	}
	Result struct {
		Output   map[string]any
		Summary  string
		Warnings []string
		Undo     *struct{ Tool string }
	}
	Event *struct {
		Target struct{ Name string }
		Facts  map[string]any
	}
	Error string
}

// testTools reads through the plugin protocol with the lambda fixture's toolcall, which drives any plugin binary, because the OSS server has no endpoint for a tool. Every answer is asked for directly and through the filter.
func testTools(t *testing.T, direct, filtered string) {
	plugin, toolcall := build(t, "../../../../plugins/docker", "marmot-plugin-docker", "."), build(t, "../lambda/fixture/toolcall", "toolcall", ".")
	docker := func(args ...string) string {
		return strings.TrimSpace(fx.Exec(t, "dind", nil, append([]string{"docker"}, args...)...))
	}
	// call sends one request to a fresh plugin process and returns the answer, whose error is the refusal if there is one.
	call := func(in map[string]any) answer {
		t.Helper()
		in["binary"] = plugin
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolcall)
		cmd.Stdin = bytes.NewReader(body)
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("toolcall: %v", err)
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("an answer shows a planted secret: %s", raw)
		}
		var out answer
		if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte("{\"watching\": true}\n")), &out); err != nil {
			t.Fatalf("toolcall answered %s: %v", raw, err)
		}
		return out
	}
	request := func(tool string, params map[string]any, precondition string) map[string]any {
		return map[string]any{"tool": tool, "params": params, "precondition": precondition, "identity": "user:e2e@example.com", "origin": "task_run:e2e"}
	}
	read := func(host, tool string, params map[string]any) map[string]any {
		t.Helper()
		got := call(map[string]any{"config": map[string]any{"host": host}, "op": "execute", "request": request(tool, params, "")})
		if got.Error != "" {
			t.Fatalf("%s: %s", tool, got.Error)
		}
		return got.Result.Output
	}

	fx.Exec(t, "dind", nil, "docker", "run", "-d", "--name", "loop", "--restart", "always", "home/db:1", "sh", "-c", "echo started; echo token=not-a-secret >&2; exit 5")
	fx.Exec(t, "dind", nil, "sh", "-c", "docker run --name broken -p 7070:70 home/db:1 '/bin/nope --opt \"q\" -p MARMOT_CANARY_e2e' || true")
	fx.Exec(t, "dind", nil, "sh", "-c", "docker volume create --opt type=cifs --opt device=//127.0.0.1/films --opt o=addr=127.0.0.1,username=u,pass=MARMOT_CANARY_e2e nas && docker run --name films -v nas:/films home/db:1 || true")
	deadline := time.Now().Add(30 * time.Second)
	for docker("inspect", "loop", "--format", "{{.RestartCount}}") == "0" && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}

	still := map[string][2]map[string]any{}
	for i, host := range []string{direct, filtered} {
		loop := read(host, "container_status", map[string]any{"name": "loop"})
		// Between two crashes it runs for a moment, and Docker has no exit code then.
		for deadline := time.Now().Add(30 * time.Second); loop["state"] == "running" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if code, shown := loop["last_exit_code"]; shown {
				t.Errorf("a running container has the exit code %v", code)
			}
			loop = read(host, "container_status", map[string]any{"name": "loop"})
		}
		if loop["last_exit_code"] != 5.0 || loop["restart_policy"] != "always" || loop["restart_count"].(float64) < 1 {
			t.Errorf("container_status of a crash loop: %v", loop)
		}
		for name, reason := range map[string]any{"broken": "its command could not be run", "films": "a mount failed", "media-web-1": nil} {
			got := read(host, "container_status", map[string]any{"name": name})
			if got["error"] != reason {
				t.Errorf("container_status of %s gives the error %v, want %v", name, got["error"], reason)
			}
			delete(got, "last_health_check") // its time moves on
			pair := still[name]
			pair[i] = got
			still[name] = pair
		}

		logs := read(host, "container_logs", map[string]any{"name": "loop", "tail_lines": 50})
		lines, _ := logs["lines"].([]any)
		if !slices.Contains(lines, any("started")) || !slices.Contains(lines, any("token=not-a-secret")) {
			t.Errorf("container_logs: %v", logs)
		}

		stats := read(host, "container_stats", map[string]any{"name": "media-web-1"})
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

	// Changes go through the filter only, which was started to let them pass.
	config := map[string]any{"host": filtered, "tools": map[string]any{"containers": []string{"*"}}}
	plan := func(tool, name string) answer {
		return call(map[string]any{"config": config, "op": "plan", "request": request(tool, map[string]any{"name": name}, "")})
	}
	change := func(tool, name string) answer {
		t.Helper()
		p := plan(tool, name)
		if p.Error != "" {
			t.Fatalf("planning %s of %s: %s", tool, name, p.Error)
		}
		got := call(map[string]any{"config": config, "op": "execute", "request": request(tool, map[string]any{"name": name}, p.Plan.Precondition)})
		if got.Error != "" {
			t.Fatalf("%s of %s: %s", tool, name, got.Error)
		}
		return got
	}
	inspect := func(name, format string) string { return docker("inspect", name, "--format", format) }

	if p := plan("stop_container", "media-db-1"); p.Plan == nil || !slices.Contains(p.Plan.Warnings, "media-web-1 (running) depends on media-db-1") {
		t.Errorf("the plan to stop media-db-1 does not name what depends on it: %+v", p)
	}
	reads := call(map[string]any{"config": map[string]any{"host": "tcp://127.0.0.1:" + fx.Port(t, "dind", 2398), "tools": config["tools"]}, "op": "plan", "request": request("stop_container", map[string]any{"name": "media-db-1"}, "")})
	if !strings.Contains(reads.Error, "Start it with --level lifecycle") {
		t.Errorf("behind a filter that only reads, planning says %+v", reads)
	}
	started := inspect("media-db-1", "{{.State.StartedAt}}")
	if inspect("media-db-1", "{{.State.Status}}") != "running" {
		t.Error("a plan stopped the container")
	}
	change("restart_container", "media-db-1")
	if now := inspect("media-db-1", "{{.State.StartedAt}}"); now == started {
		t.Error("restart_container did not restart media-db-1")
	}
	if got := change("stop_container", "media-db-1"); got.Result.Undo == nil || got.Result.Undo.Tool != "start_container" || inspect("media-db-1", "{{.State.Status}}") != "exited" {
		t.Errorf("stop_container: %+v, and the daemon says %s", got, inspect("media-db-1", "{{.State.Status}}"))
	}
	change("start_container", "media-db-1")
	if inspect("media-db-1", "{{.State.Status}}") != "running" {
		t.Error("start_container did not start media-db-1")
	}
	// One that crashes again at once: the change is made and the answer says how it went.
	if got := change("restart_container", "loop"); len(got.Result.Warnings) != 1 {
		t.Errorf("restarting a crash loop reads as a success: %+v", got)
	}
	change("stop_container", "loop")
	if state := inspect("loop", "{{.State.Status}}"); state != "exited" {
		t.Errorf("the crash loop is %s after stop_container", state)
	}

	fx.Exec(t, "dind", nil, "docker", "run", "-d", "--rm", "--name", "fleeting", "home/db:1")
	fx.Exec(t, "dind", nil, "docker", "run", "-d", "--name", "kept", "--label", "marmot.tools=false", "home/db:1")
	fx.Exec(t, "dind", nil, "sh", "-c", "docker tag home/db:1 ghcr.io/marmotdata/marmot:e2e && docker network create own && docker run -d --name marmot --network own ghcr.io/marmotdata/marmot:e2e && docker run -d --name marmot-db --network own -e PGDATA=/data home/db:1")
	for name, says := range map[string]string{"fleeting": "would delete it", "kept": "has the label marmot.tools", "marmot": "Marmot itself runs in it", "marmot-db": "may be Marmot's database"} {
		if p := plan("stop_container", name); !strings.Contains(p.Error, says) {
			t.Errorf("planning to stop %s gives %q, want it to say %q", name, p.Error, says)
		}
	}

	// The watcher tells of the one that breaks while it looks, and not of the one that somebody stops with the same exit code.
	fx.Exec(t, "dind", nil, "docker", "run", "-d", "--name", "breaks", "home/db:1", "sh", "-c", "sleep 15; exit 7")
	fx.Exec(t, "dind", nil, "docker", "run", "-d", "--name", "asked", "home/db:1", "sh", "-c", "trap 'exit 7' TERM; while :; do sleep 1; done")
	fx.Exec(t, "dind", nil, "sh", "-c", "(sleep 12; docker stop asked) > /dev/null 2>&1 &")
	got := call(map[string]any{"config": config, "op": "watch", "trigger": "container_trouble", "params": map[string]any{"for_minutes": 1, "containers": []string{"breaks", "asked"}}, "timeout_seconds": 150})
	if got.Event == nil || got.Event.Target.Name != "breaks" || got.Event.Facts["condition"] != "stopped" || got.Event.Facts["exit_code"] != 7.0 {
		t.Errorf("the watcher says %+v", got)
	}
}
