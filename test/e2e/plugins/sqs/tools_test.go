//go:build e2e

package sqs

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

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. A dlq_not_empty watch on the empty e2e-orders-dlq fires once fixture/send.py puts two messages in it; get_queue_depth reads both queues; redrive_dlq is planned from e2e-orders-dlq back to e2e-orders and refused for a queue that does not use it; and purge_queue empties e2e-orders-dlq. Moto 5.2.7 has no StartMessageMoveTask, so the redrive is planned and not executed here; the plugin's unit tests execute it against a fake.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-sqs")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/sqs")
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
func startWatch(t *testing.T, binary string, config map[string]any, trigger string, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": trigger, "params": params, "timeout_seconds": 120})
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

func testTools(t *testing.T, endpoint string) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"credentials": map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}}

	// Without tools.queues no tool runs, reads included.
	denied := call(t, binary, config, "execute", toolRequest("get_queue_depth", map[string]any{"queue": "e2e-orders"}, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("get_queue_depth without tools.queues answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"queues": []any{"e2e-orders*"}}

	// The dead letter queue starts empty, so the watch is quiet until messages land in it.
	w := startWatch(t, binary, config, "dlq_not_empty", map[string]any{"queues": []any{"e2e-orders-dlq"}, "interval_seconds": 10})
	py(t, "fixture/send.py")
	ev := w.next(t)
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("dlq_not_empty: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Trigger != "dlq_not_empty" || ev.Event.Target.Kind != "sqs/queue" || ev.Event.Target.Name != "e2e-orders-dlq" ||
		ev.Event.Facts["condition"] != "not_empty" || ev.Event.Facts["messages"] != 2.0 || ev.Event.Facts["queue_arn"] != "arn:aws:sqs:us-east-1:123456789012:e2e-orders-dlq" {
		t.Errorf("dlq_not_empty event %+v, want e2e-orders-dlq not empty with 2 messages", ev.Event)
	}

	depth := read(t, binary, config, "get_queue_depth", map[string]any{"queue": "e2e-orders-dlq"})
	if depth["messages_visible"] != 2.0 || depth["queue_arn"] != "arn:aws:sqs:us-east-1:123456789012:e2e-orders-dlq" {
		t.Errorf("get_queue_depth of e2e-orders-dlq is %v, want 2 messages visible", depth)
	}
	if _, ok := depth["dead_letter_queue"]; ok {
		t.Errorf("e2e-orders-dlq has no redrive policy, but get_queue_depth names a dead letter queue: %v", depth)
	}
	depth = read(t, binary, config, "get_queue_depth", map[string]any{"queue": "e2e-orders"})
	if depth["messages_visible"] != 0.0 || depth["dead_letter_queue"] != "e2e-orders-dlq" || depth["max_receive_count"] != 3.0 {
		t.Errorf("get_queue_depth of e2e-orders is %v, want 0 messages and dead letter queue e2e-orders-dlq after 3 receives", depth)
	}

	// The redrive is planned back to the queue whose redrive policy names the dead letter queue.
	plan := call(t, binary, config, "plan", toolRequest("redrive_dlq", map[string]any{"queue": "e2e-orders-dlq", "destination": "e2e-orders"}, ""))
	if plan.Error != "" {
		t.Fatalf("planning redrive_dlq: %s (%s)", plan.Error, plan.Code)
	}
	var before map[string]any
	_ = json.Unmarshal(plan.Plan.Before, &before)
	if plan.Plan.Target != "queue/e2e-orders-dlq" || before["dead_letter_queue_messages"] != 2.0 || plan.Plan.Precondition == "" {
		t.Errorf("redrive_dlq plan %+v, want e2e-orders-dlq with 2 messages and a precondition", plan.Plan)
	}
	config["tools"] = map[string]any{"queues": []any{"e2e-orders*", "e2e-ledger.fifo"}}
	refused := call(t, binary, config, "plan", toolRequest("redrive_dlq", map[string]any{"queue": "e2e-orders-dlq", "destination": "e2e-ledger.fifo"}, ""))
	if refused.Code != "FailedPrecondition" {
		t.Errorf("redrive_dlq to a queue that does not use the dead letter queue answered %q (%s), want FailedPrecondition", refused.Code, refused.Error)
	}

	// Purging needs tools.allow_purge; with it the dead letter queue is emptied.
	denied = call(t, binary, config, "plan", toolRequest("purge_queue", map[string]any{"queue": "e2e-orders-dlq"}, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("purge_queue without tools.allow_purge answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"queues": []any{"e2e-orders*"}, "allow_purge": true}
	plan = call(t, binary, config, "plan", toolRequest("purge_queue", map[string]any{"queue": "e2e-orders-dlq"}, ""))
	if plan.Error != "" {
		t.Fatalf("planning purge_queue: %s (%s)", plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest("purge_queue", map[string]any{"queue": "e2e-orders-dlq"}, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing purge_queue: %s (%s)", done.Error, done.Code)
	}
	if depth := read(t, binary, config, "get_queue_depth", map[string]any{"queue": "e2e-orders-dlq"}); depth["messages_visible"] != 0.0 {
		t.Errorf("e2e-orders-dlq after the purge is %v, want 0 messages visible", depth)
	}
}
