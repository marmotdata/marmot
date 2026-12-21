//go:build e2e

package kafkaconnect

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tools and the triggers run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. They read file-source-events' status, pause it and resume it through the undo the pause returned, refuse a pause planned against a state that has since changed, restart it, and watch for a task failure while fixture/broken-sink.json creates a FileStream sink whose task cannot open its file on the read-only fixture mount; the failed task is then restarted on its own and through restart_connector.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-kafkaconnect")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/kafkaconnect")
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
		Target    string          `json:"target"`
		Summary   string          `json:"summary"`
		After     json.RawMessage `json:"after"`
		Output    json.RawMessage `json:"output"`
		Untrusted bool            `json:"untrusted"`
		Warnings  []string        `json:"warnings"`
		Undo      *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Event *struct {
		Trigger string `json:"trigger"`
		Target  struct {
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"target"`
		Facts  map[string]any `json:"facts"`
		Detail string         `json:"detail"`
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

// write plans a write tool and executes it against the plan's precondition.
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) (toolAnswer, toolAnswer) {
	t.Helper()
	plan := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if plan.Error != "" {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return plan, done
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

// waitState waits until Connect reports the connector, and every task when task is set, in the given states. It waits on the fixture, never on an assertion.
func waitState(t *testing.T, base, name, connectorState, taskState string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	last := ""
	for time.Now().Before(deadline) {
		status, body := connect(t, base, http.MethodGet, "/connectors/"+name+"/status", nil)
		last = string(body)
		var s struct {
			Connector struct {
				State string `json:"state"`
			} `json:"connector"`
			Tasks []struct {
				State string `json:"state"`
			} `json:"tasks"`
		}
		if status == http.StatusOK && json.Unmarshal(body, &s) == nil && s.Connector.State == connectorState && len(s.Tasks) > 0 {
			ready := true
			for _, task := range s.Tasks {
				if taskState != "" && task.State != taskState {
					ready = false
				}
			}
			if ready {
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("connector %s not %s with tasks %s within 1m: %s", name, connectorState, taskState, last)
}

// jsonEqual reports whether a JSON document says the same as want, whatever its spacing and key order.
func jsonEqual(got json.RawMessage, want string) bool {
	var a, b any
	if json.Unmarshal(got, &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return false
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func testTools(t *testing.T, base string) {
	binary := buildPlugin(t)
	buildToolcall(t)
	const events = "file-source-events"
	const broken = "e2e-broken-sink"
	config := map[string]any{"host": base, "zone": zone}

	// Without tools.connectors nothing is planned, but the read needs no entry.
	denied := call(t, binary, config, "plan", toolRequest("pause_connector", map[string]any{"connector": events}, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("pause_connector without tools.connectors answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	read := call(t, binary, config, "execute", toolRequest("get_connector_status", map[string]any{"connector": events}, ""))
	if read.Error != "" {
		t.Fatalf("get_connector_status: %s (%s)", read.Error, read.Code)
	}
	var status struct {
		Connector string           `json:"connector"`
		Type      string           `json:"type"`
		State     string           `json:"state"`
		Tasks     []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(read.Result.Output, &status); err != nil {
		t.Fatalf("get_connector_status output %s: %v", read.Result.Output, err)
	}
	if status.Connector != events || status.Type != "source" || status.State != "RUNNING" || len(status.Tasks) != 1 || status.Tasks[0]["state"] != "RUNNING" || !read.Result.Untrusted {
		t.Errorf("get_connector_status answered %s (untrusted %t), want %s a RUNNING source with one RUNNING task, marked untrusted", read.Result.Output, read.Result.Untrusted, events)
	}
	// file-source-events reads /fixture/events.txt; no config value may come back.
	if strings.Contains(string(read.Result.Output), "events.txt") || strings.Contains(string(read.Result.Output), "RegexRouter") {
		t.Errorf("get_connector_status returned config values: %s", read.Result.Output)
	}

	config["tools"] = map[string]any{"connectors": []any{events, "e2e-broken-*"}}
	if a := call(t, binary, config, "plan", toolRequest("pause_connector", map[string]any{"connector": "file-source-orders"}, "")); a.Code != "PermissionDenied" {
		t.Errorf("pause_connector on file-source-orders answered %q (%s), want PermissionDenied", a.Code, a.Error)
	}

	// Pause, then resume through the undo the pause returned.
	plan, paused := write(t, binary, config, "pause_connector", map[string]any{"connector": events})
	if want := "mrn://asset/pipeline/kafka-connect@" + zone + "/" + events; plan.Plan.Target != want {
		t.Errorf("pause_connector target %s, want %s", plan.Plan.Target, want)
	}
	waitState(t, base, events, "PAUSED", "PAUSED")
	if a := call(t, binary, config, "plan", toolRequest("pause_connector", map[string]any{"connector": events}, "")); a.Code != "FailedPrecondition" {
		t.Errorf("pausing a paused connector answered %q (%s), want FailedPrecondition", a.Code, a.Error)
	}
	if paused.Result.Undo == nil || paused.Result.Undo.Tool != "resume_connector" || paused.Result.Undo.Params["connector"] != events {
		t.Fatalf("pause_connector undo %+v, want resume_connector of %s", paused.Result.Undo, events)
	}
	write(t, binary, config, paused.Result.Undo.Tool, paused.Result.Undo.Params)
	waitState(t, base, events, "RUNNING", "RUNNING")

	// A pause planned while running is refused once the connector was paused behind the plan's back.
	stale := call(t, binary, config, "plan", toolRequest("pause_connector", map[string]any{"connector": events}, ""))
	if stale.Error != "" {
		t.Fatalf("planning pause_connector: %s (%s)", stale.Error, stale.Code)
	}
	if code, body := connect(t, base, http.MethodPut, "/connectors/"+events+"/pause", nil); code != http.StatusAccepted {
		t.Fatalf("pausing through the REST API: %d %s", code, body)
	}
	waitState(t, base, events, "PAUSED", "PAUSED")
	if a := call(t, binary, config, "execute", toolRequest("pause_connector", map[string]any{"connector": events}, stale.Plan.Precondition)); a.Code != "FailedPrecondition" {
		t.Errorf("executing a stale pause answered %q (%s), want FailedPrecondition", a.Code, a.Error)
	}
	if code, body := connect(t, base, http.MethodPut, "/connectors/"+events+"/resume", nil); code != http.StatusAccepted {
		t.Fatalf("resuming through the REST API: %d %s", code, body)
	}
	waitState(t, base, events, "RUNNING", "RUNNING")

	// Restarts: nothing to do when only failed instances are asked for, the connector instance by default.
	if a := call(t, binary, config, "plan", toolRequest("restart_connector", map[string]any{"connector": events, "include_tasks": true, "only_failed": true}, "")); a.Code != "FailedPrecondition" {
		t.Errorf("restarting only the failed parts of a healthy connector answered %q (%s), want FailedPrecondition", a.Code, a.Error)
	}
	restart, _ := write(t, binary, config, "restart_connector", map[string]any{"connector": events})
	if restart.Plan.Summary != "Restart the connector instance of Kafka Connect connector "+events {
		t.Errorf("restart_connector plan summary %q", restart.Plan.Summary)
	}
	waitState(t, base, events, "RUNNING", "RUNNING")

	// task_failed fires for a sink whose task cannot open its file.
	w := startWatch(t, binary, config, "task_failed", map[string]any{"connectors": []any{broken}, "poll_seconds": 10})
	// The watch's first poll records what is already there; give it a moment so the sink is created after it.
	time.Sleep(5 * time.Second)
	putConnector(t, base, broken, "fixture/broken-sink.json")
	t.Cleanup(func() { connect(t, base, http.MethodDelete, "/connectors/"+broken, nil) })
	ev := w.next(t)
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("task_failed: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Trigger != "task_failed" || ev.Event.Target.Kind != "kafkaconnect/task" || ev.Event.Target.Namespace != broken || ev.Event.Target.Name != "task-0" ||
		ev.Event.Facts["condition"] != "failed" || ev.Event.Facts["connector"] != broken || ev.Event.Facts["task_id"] != float64(0) ||
		ev.Event.Facts["state"] != "FAILED" || ev.Event.Facts["connector_type"] != "sink" {
		t.Errorf("task_failed event %+v, want task 0 of %s failed", ev.Event, broken)
	}
	// FileStreamSinkTask.start throws a ConnectException naming the file it could not create.
	if !strings.Contains(ev.Event.Detail, "ConnectException") || !strings.Contains(ev.Event.Detail, "/fixture/broken-sink-out.txt") || len(ev.Event.Detail) > 512 {
		t.Errorf("task_failed detail %q, want the start of the ConnectException trace, at most 512 bytes", ev.Event.Detail)
	}

	// Restart the failed task on its own; it fails again, as the mount stays read-only.
	waitState(t, base, broken, "RUNNING", "FAILED")
	taskPlan, _ := write(t, binary, config, "restart_task", map[string]any{"connector": broken, "task": 0})
	if want := "mrn://asset/task/kafka-connect@" + zone + "/" + broken + ".task-0"; taskPlan.Plan.Target != want || !jsonEqual(taskPlan.Plan.Before, `{"state":"FAILED"}`) {
		t.Errorf("restart_task planned %s with %s, want %s from FAILED", taskPlan.Plan.Target, taskPlan.Plan.Before, want)
	}
	waitState(t, base, broken, "RUNNING", "FAILED")

	// And through restart_connector, which restarts only the failed task.
	connPlan, done := write(t, binary, config, "restart_connector", map[string]any{"connector": broken, "include_tasks": true, "only_failed": true})
	if connPlan.Plan.Summary != "Restart task 0 of Kafka Connect connector "+broken || !jsonEqual(connPlan.Plan.Before, `{"tasks":{"0":"FAILED"}}`) {
		t.Errorf("restart_connector planned %q with %s, want task 0 from FAILED", connPlan.Plan.Summary, connPlan.Plan.Before)
	}
	// Kafka 4.4 takes includeTasks and onlyFailed and answers with what it restarts.
	var after struct {
		Tasks map[string]string `json:"tasks"`
	}
	if err := json.Unmarshal(done.Result.After, &after); err != nil || len(done.Result.Warnings) != 0 || after.Tasks["0"] != "RESTARTING" {
		t.Errorf("restart_connector answered %s with warnings %v, want task 0 RESTARTING", done.Result.After, done.Result.Warnings)
	}
}
