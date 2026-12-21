//go:build e2e

package prefect

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. They pause orders-etl/nightly and resume it through the undo, trigger a run of it and cancel that run (no worker runs it, so it waits scheduled), and watch broken/on-demand while a run triggered through the tool is executed in the container and fails.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-prefect")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/prefect")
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
		Precondition string          `json:"precondition"`
		After        json.RawMessage `json:"after"`
	} `json:"plan"`
	Result *struct {
		Target    string          `json:"target"`
		Summary   string          `json:"summary"`
		After     json.RawMessage `json:"after"`
		Output    json.RawMessage `json:"output"`
		Untrusted bool            `json:"untrusted"`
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

// rest reads one object from the Prefect API, as the check on what a tool did.
func rest(t *testing.T, host, path string) map[string]any {
	t.Helper()
	resp, err := http.Get(host + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %v", path, resp.StatusCode, err)
	}
	return out
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// triggered reads the flow run id trigger_run returned.
func triggered(t *testing.T, a toolAnswer) string {
	t.Helper()
	var after struct {
		FlowRunID      string   `json:"flow_run_id"`
		ParameterNames []string `json:"parameter_names"`
	}
	if err := json.Unmarshal(a.Result.After, &after); err != nil || !uuidPattern.MatchString(after.FlowRunID) {
		t.Fatalf("trigger_run returned %s, want a flow_run_id", a.Result.After)
	}
	return after.FlowRunID
}

// watcher is a flow_run_failed watch running in fixture/toolcall.
type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

// startWatch starts the trigger and returns once the plugin has accepted it.
func startWatch(t *testing.T, binary string, config map[string]any, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "flow_run_failed", "params": params, "timeout_seconds": 180})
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

// testTools pauses and resumes a deployment, triggers and cancels a run, reads a run, and watches a deployment whose run fails.
func testTools(t *testing.T, host string) {
	seed(t, "tools")
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"host": host}
	nightly := map[string]any{"deployment": "orders-etl/nightly"}

	// Without tools.deployments nothing is planned.
	denied := call(t, binary, config, "plan", toolRequest("pause_deployment", nightly, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("pause_deployment without tools.deployments answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"deployments": []any{"orders-etl/*", "broken/on-demand"}}
	if a := call(t, binary, config, "plan", toolRequest("resume_deployment", nightly, "")); a.Code != "FailedPrecondition" {
		t.Errorf("resuming a deployment that is not paused answered %q (%s), want FailedPrecondition", a.Code, a.Error)
	}
	if a := call(t, binary, config, "plan", toolRequest("pause_deployment", map[string]any{"deployment": "orders-etl/hourly"}, "")); a.Code != "NotFound" {
		t.Errorf("pausing a deployment that does not exist answered %q (%s), want NotFound", a.Code, a.Error)
	}

	// Pause, checked through the API, then resume through the undo.
	paused := write(t, binary, config, "pause_deployment", nightly)
	if got := rest(t, host, "/deployments/name/orders-etl/nightly")["paused"]; got != true {
		t.Errorf("after pause_deployment the deployment's paused is %v, want true", got)
	}
	if paused.Result.Undo == nil || paused.Result.Undo.Tool != "resume_deployment" || paused.Result.Undo.Params["deployment"] != "orders-etl/nightly" {
		t.Fatalf("pause_deployment undo %+v, want resume_deployment of orders-etl/nightly", paused.Result.Undo)
	}
	resumed := write(t, binary, config, paused.Result.Undo.Tool, paused.Result.Undo.Params)
	if got := rest(t, host, "/deployments/name/orders-etl/nightly")["paused"]; got != false {
		t.Errorf("after the undo the deployment's paused is %v, want false", got)
	}
	if resumed.Result.Undo == nil || resumed.Result.Undo.Tool != "pause_deployment" {
		t.Errorf("resume_deployment undo %+v, want pause_deployment", resumed.Result.Undo)
	}

	// Parameters the flow does not declare are refused; orders-etl declares none.
	if a := call(t, binary, config, "plan", toolRequest("trigger_run", map[string]any{"deployment": "orders-etl/nightly", "parameters": `{"limit": 5}`}, "")); a.Code != "FailedPrecondition" {
		t.Errorf("trigger_run with an undeclared parameter answered %q (%s), want FailedPrecondition", a.Code, a.Error)
	}

	// Trigger a run; no worker runs it, so it waits scheduled until cancel_flow_run cancels it.
	runID := triggered(t, write(t, binary, config, "trigger_run", nightly))
	run := rest(t, host, "/flow_runs/"+runID)
	if run["state_type"] != "SCHEDULED" || run["deployment_id"] != rest(t, host, "/deployments/name/orders-etl/nightly")["id"] {
		t.Errorf("the triggered run is %v of deployment %v, want SCHEDULED of orders-etl/nightly", run["state_type"], run["deployment_id"])
	}
	read := call(t, binary, config, "execute", toolRequest("get_flow_run", map[string]any{"flow_run_id": runID}, ""))
	if read.Error != "" || read.Result == nil || !read.Result.Untrusted {
		t.Fatalf("get_flow_run: %s (%s), want an untrusted result", read.Error, read.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(read.Result.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out["state"] != "SCHEDULED" || out["flow"] != "orders-etl" || out["deployment"] != "orders-etl/nightly" {
		t.Errorf("get_flow_run returned %v, want the scheduled run of orders-etl/nightly", out)
	}
	write(t, binary, config, "cancel_flow_run", map[string]any{"flow_run_id": runID})
	if got := rest(t, host, "/flow_runs/"+runID)["state_type"]; got != "CANCELLED" {
		t.Errorf("after cancel_flow_run the run is %v, want CANCELLED", got)
	}
	if a := call(t, binary, config, "plan", toolRequest("cancel_flow_run", map[string]any{"flow_run_id": runID}, "")); a.Code != "FailedPrecondition" {
		t.Errorf("cancelling a cancelled run answered %q (%s), want FailedPrecondition", a.Code, a.Error)
	}

	// Watch broken/on-demand, then trigger a run of it with a parameter and execute it here: it fails, and the watch fires.
	w := startWatch(t, binary, config, map[string]any{"deployments": []any{"broken/on-demand"}, "interval_minutes": 1})
	brokenID := triggered(t, write(t, binary, config, "trigger_run", map[string]any{"deployment": "broken/on-demand", "parameters": `{"rows": 7}`}))
	fx.Exec(t, "prefect", nil, "sh", "-c", "cd /tmp && prefect flow-run execute "+brokenID+" >/dev/null 2>&1 || true")
	if got := rest(t, host, "/flow_runs/"+brokenID)["state_type"]; got != "FAILED" {
		t.Fatalf("the broken run ended %v, want FAILED", got)
	}
	ev := w.next(t)
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("flow_run_failed: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Trigger != "flow_run_failed" || ev.Event.Target.Kind != "prefect/flowrun" || ev.Event.Target.Name != brokenID || ev.Event.Target.Namespace != "broken/on-demand" ||
		ev.Event.Facts["condition"] != "failed" || ev.Event.Facts["deployment"] != "broken/on-demand" || ev.Event.Facts["flow"] != "broken" || ev.Event.Facts["state"] != "FAILED" ||
		!strings.Contains(ev.Event.Detail, "the load step failed after 7 rows") {
		t.Errorf("flow_run_failed event %+v, want the failed run %s of broken/on-demand with its state message in the detail", ev.Event, brokenID)
	}
}
