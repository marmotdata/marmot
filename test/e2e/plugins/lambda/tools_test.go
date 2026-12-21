//go:build e2e

package lambda

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. get_function_errors reads e2e-enrich-orders and its SQS event source mapping; set_reserved_concurrency sets it to 0, the kill switch, and its undo removes the reservation again; and a function_state_failed watch on the Active function stays quiet. Moto 5.2.7 keeps every function Active with a successful last update, so the trigger firing is covered by the plugin's unit tests.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-lambda")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/lambda")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Summary      string          `json:"summary"`
		Before       json.RawMessage `json:"before"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Target string          `json:"target"`
		Output json.RawMessage `json:"output"`
		After  json.RawMessage `json:"after"`
		Undo   *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Event *struct {
		Trigger string `json:"trigger"`
		Target  struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"target"`
		Facts map[string]any `json:"facts"`
	} `json:"event"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// toolcallBin is fixture/toolcall built by testTools, run directly so a watch that is stopped leaves no go run behind.
var toolcallBin string

func buildToolcall(t *testing.T) {
	t.Helper()
	toolcallBin = filepath.Join(t.TempDir(), "toolcall")
	cmd := exec.Command("go", "build", "-o", toolcallBin, ".")
	cmd.Dir = fx.Path("fixture/toolcall")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building fixture/toolcall: %v\n%s", err, b)
	}
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(toolcallBin)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture/toolcall %s: %v\n%s", op, err, stderr.String())
	}
	var a toolAnswer
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("fixture/toolcall %s answered %s: %v", op, out, err)
	}
	return a
}

func toolRequest(tool string, params map[string]any, precondition string) map[string]any {
	return map[string]any{"tool": tool, "params": params, "identity": "user:e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

// read executes a read tool and decodes its output.
func read(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) map[string]any {
	t.Helper()
	a := call(t, binary, config, "execute", toolRequest(tool, params, ""))
	if a.Error != "" {
		t.Fatalf("%s: %s (%s)", tool, a.Error, a.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(a.Result.Output, &out); err != nil {
		t.Fatalf("%s output %s: %v", tool, a.Result.Output, err)
	}
	return out
}

// watcher is a trigger watch running in fixture/toolcall.
type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

// startWatch starts the trigger and returns once the plugin has accepted it.
func startWatch(t *testing.T, binary string, config map[string]any, trigger string, params map[string]any, timeoutSeconds int) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": trigger, "params": params, "timeout_seconds": timeoutSeconds})
	if err != nil {
		t.Fatal(err)
	}
	w := &watcher{cmd: exec.Command(toolcallBin)}
	w.cmd.Stdin = bytes.NewReader(in)
	w.cmd.Stderr = &w.stderr
	pipe, err := w.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.cmd.Start(); err != nil {
		t.Fatalf("starting the watch: %v", err)
	}
	t.Cleanup(func() { _ = w.cmd.Process.Kill(); _ = w.cmd.Wait() })
	w.stdout = bufio.NewReader(pipe)
	line, err := w.stdout.ReadString('\n')
	if err != nil || !strings.Contains(line, `"watching"`) {
		t.Fatalf("the watch did not start: %q %v\n%s", line, err, w.stderr.String())
	}
	return w
}

// next waits for the watch's answer: its first event, or the error it ended with.
func (w *watcher) next(t *testing.T) toolAnswer {
	t.Helper()
	line, err := w.stdout.ReadString('\n')
	if err != nil {
		t.Fatalf("the watch ended without an answer: %v\n%s", err, w.stderr.String())
	}
	var a toolAnswer
	if err := json.Unmarshal([]byte(line), &a); err != nil {
		t.Fatalf("the watch answered %s: %v", line, err)
	}
	return a
}

// write plans a write tool and executes it against the plan's precondition.
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) toolAnswer {
	t.Helper()
	plan := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if plan.Error != "" {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return done
}

func testTools(t *testing.T, endpoint string) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"credentials": map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}}
	fn := map[string]any{"function": "e2e-enrich-orders"}

	denied := call(t, binary, config, "execute", toolRequest("get_function_errors", fn, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("get_function_errors without tools.functions answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"functions": []any{"e2e-enrich-*"}}
	denied = call(t, binary, config, "plan", toolRequest("set_reserved_concurrency", map[string]any{"function": "e2e-notify", "reserved": 0}, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("set_reserved_concurrency on a function tools.functions does not list answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	health := read(t, binary, config, "get_function_errors", fn)
	mappings, _ := health["event_source_mappings"].([]any)
	if health["state"] != "Active" || health["last_update_status"] != "Successful" || health["function_arn"] != "arn:aws:lambda:us-east-1:123456789012:function:e2e-enrich-orders" || len(mappings) != 1 {
		t.Errorf("get_function_errors answered %v, want e2e-enrich-orders Active, last update Successful, one event source mapping", health)
	} else if m, _ := mappings[0].(map[string]any); m["event_source_arn"] != "arn:aws:sqs:us-east-1:123456789012:e2e-orders-in" || m["state"] != "Enabled" {
		t.Errorf("the event source mapping is %v, want the enabled e2e-orders-in queue", m)
	}
	if _, ok := health["reserved_concurrency"]; ok {
		t.Errorf("e2e-enrich-orders has no reservation, but get_function_errors shows %v", health["reserved_concurrency"])
	}

	// 0 is the kill switch; the undo receipt puts back what was there, no reservation at all.
	killed := write(t, binary, config, "set_reserved_concurrency", map[string]any{"function": "e2e-enrich-orders", "reserved": 0})
	if got := read(t, binary, config, "get_function_errors", fn)["reserved_concurrency"]; got != 0.0 {
		t.Errorf("reserved_concurrency after the kill switch is %v, want 0", got)
	}
	if killed.Result.Undo == nil || killed.Result.Undo.Tool != "set_reserved_concurrency" || killed.Result.Undo.Params["unreserved"] != true || killed.Result.Undo.Params["function"] != "e2e-enrich-orders" {
		t.Fatalf("set_reserved_concurrency undo %+v, want unreserved for e2e-enrich-orders", killed.Result.Undo)
	}
	restored := write(t, binary, config, killed.Result.Undo.Tool, killed.Result.Undo.Params)
	if got, ok := read(t, binary, config, "get_function_errors", fn)["reserved_concurrency"]; ok {
		t.Errorf("reserved_concurrency after the undo is %v, want none", got)
	}
	if restored.Result.Undo == nil || restored.Result.Undo.Params["reserved"] != 0.0 {
		t.Errorf("the undo's own undo is %+v, want reserved 0", restored.Result.Undo)
	}
	again := call(t, binary, config, "plan", toolRequest("set_reserved_concurrency", map[string]any{"function": "e2e-enrich-orders", "unreserved": true}, ""))
	if again.Code != "FailedPrecondition" {
		t.Errorf("removing a reservation that is not there answered %q (%s), want FailedPrecondition", again.Code, again.Error)
	}

	// An Active function with a successful last update does not fire within two polls.
	w := startWatch(t, binary, config, "function_state_failed", map[string]any{"functions": []any{"e2e-enrich-orders"}, "interval_seconds": 10}, 25)
	if ev := w.next(t); ev.Event != nil || ev.Error == "" {
		t.Errorf("function_state_failed on an Active function answered %+v, want no event before the watch's timeout", ev)
	}
}
