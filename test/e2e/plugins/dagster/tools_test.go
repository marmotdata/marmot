//go:build e2e

package dagster

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. They act on cleanup_job and orders_job after discovery is done, so the runs they launch never reach the discovery expectations. The fixture's instance launches runs straight from the webserver, so a launched run really runs.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-dagster")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/dagster")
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
		Summary string          `json:"summary"`
		Output  json.RawMessage `json:"output"`
		After   json.RawMessage `json:"after"`
		Undo    *struct {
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
		Facts map[string]any `json:"facts"`
	} `json:"event"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// toolcallBin is fixture/toolcall built by TestDagsterTools, run directly so a watch that is stopped leaves no go run behind.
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

// read executes a read tool and decodes its output into out.
func read(t *testing.T, binary string, config map[string]any, tool string, params map[string]any, out any) {
	t.Helper()
	a := call(t, binary, config, "execute", toolRequest(tool, params, ""))
	if a.Error != "" {
		t.Fatalf("%s: %s (%s)", tool, a.Error, a.Code)
	}
	if err := json.Unmarshal(a.Result.Output, out); err != nil {
		t.Fatalf("%s output %s: %v", tool, a.Result.Output, err)
	}
}

// launched returns the run ID a launch or re-execution answered with.
func launched(t *testing.T, a toolAnswer) string {
	t.Helper()
	var r struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(a.Result.After, &r); err != nil || r.RunID == "" {
		t.Fatalf("the launch returned %s, want a run_id", a.Result.After)
	}
	return r.RunID
}

// watcher is a run_failed watch running in fixture/toolcall.
type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

// startWatch starts the trigger and returns once the plugin has accepted it.
func startWatch(t *testing.T, binary string, config map[string]any, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "run_failed", "params": params, "timeout_seconds": 180})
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

// gql sends one GraphQL document to the webserver and decodes its data into out.
func gql(t *testing.T, base, query string, variables map[string]any, out any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(base+"/graphql", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("querying Dagster: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []any           `json:"errors"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || len(envelope.Errors) > 0 || resp.StatusCode != http.StatusOK {
		t.Fatalf("querying Dagster: status %d: %s", resp.StatusCode, raw)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		t.Fatalf("decoding %s: %v", envelope.Data, err)
	}
}

type runState struct {
	Status       string  `json:"status"`
	CanTerminate bool    `json:"canTerminate"`
	ParentRunID  *string `json:"parentRunId"`
}

func runStatus(t *testing.T, base, runID string) runState {
	t.Helper()
	var out struct {
		RunOrError runState `json:"runOrError"`
	}
	gql(t, base, `query($id: ID!) { runOrError(runId: $id) { ... on Run { status canTerminate parentRunId } } }`, map[string]any{"id": runID}, &out)
	return out.RunOrError
}

// waitRun waits until a run reaches one of the given statuses.
func waitRun(t *testing.T, base, runID string, until func(runState) bool) runState {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		s := runStatus(t, base, runID)
		if until(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s is still %s", runID, s.Status)
		}
		time.Sleep(time.Second)
	}
}

func finished(s runState) bool {
	return s.Status == "SUCCESS" || s.Status == "FAILURE" || s.Status == "CANCELED"
}

func instigatorStatus(t *testing.T, base, kind, name string) string {
	t.Helper()
	repo := `repositoryName: "__repository__", repositoryLocationName: "shop"`
	if kind == "schedule" {
		var out struct {
			S struct {
				State struct {
					Status string `json:"status"`
				} `json:"scheduleState"`
			} `json:"scheduleOrError"`
		}
		gql(t, base, `query($n: String!) { scheduleOrError(scheduleSelector: {`+repo+`, scheduleName: $n}) { ... on Schedule { scheduleState { status } } } }`, map[string]any{"n": name}, &out)
		return out.S.State.Status
	}
	var out struct {
		S struct {
			State struct {
				Status string `json:"status"`
			} `json:"sensorState"`
		} `json:"sensorOrError"`
	}
	gql(t, base, `query($n: String!) { sensorOrError(sensorSelector: {`+repo+`, sensorName: $n}) { ... on Sensor { sensorState { status } } } }`, map[string]any{"n": name}, &out)
	return out.S.State.Status
}

// TestDagsterTools runs the tools and the run_failed trigger against the real webserver: an allow-list refusal, a schedule and a sensor started and stopped again through their undo, a run config Dagster refuses, a failing launch that the watch reports and whose runs and log the reads return, its re-execution from failure, a long run terminated, and a materialization read back after an asset job runs.
func TestDagsterTools(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	base := "http://127.0.0.1:" + fx.Port(t, "dagster", 3000)
	// TestDagster's removal step drops cleanup_job; bring it back.
	fx.Exec(t, "dagster", nil, "rm", "-f", "/tmp/e2e-remove")
	reloadLocation(t, base)

	binary := buildPlugin(t)
	buildToolcall(t)
	const job = "cleanup_job"
	config := map[string]any{"host": base}

	// Without tools.jobs nothing is planned.
	denied := call(t, binary, config, "plan", toolRequest("launch_run", map[string]any{"job": job}, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("launch_run without tools.jobs answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"jobs": []any{job, "orders_job"}}

	// A schedule and a sensor, each started and stopped again through the undo.
	for _, in := range []struct{ kind, name string }{{"schedule", "nightly_cleanup"}, {"sensor", "cleanup_sensor"}} {
		if got := instigatorStatus(t, base, in.kind, in.name); got != "STOPPED" {
			t.Fatalf("%s %s is %s at the start, want STOPPED", in.kind, in.name, got)
		}
		started := write(t, binary, config, "start_"+in.kind, map[string]any{in.kind: in.name})
		if got := instigatorStatus(t, base, in.kind, in.name); got != "RUNNING" {
			t.Errorf("%s %s is %s after start_%s, want RUNNING", in.kind, in.name, got, in.kind)
		}
		if started.Result.Undo == nil || started.Result.Undo.Tool != "stop_"+in.kind {
			t.Fatalf("start_%s undo %+v, want stop_%s", in.kind, started.Result.Undo, in.kind)
		}
		write(t, binary, config, started.Result.Undo.Tool, started.Result.Undo.Params)
		if got := instigatorStatus(t, base, in.kind, in.name); got != "STOPPED" {
			t.Errorf("%s %s is %s after the undo, want STOPPED", in.kind, in.name, got)
		}
	}

	// Dagster checks the run config against the job's schema while planning.
	bad := call(t, binary, config, "plan", toolRequest("launch_run", map[string]any{"job": job, "run_config": `{"ops": {"list_files": {"config": {"fail": "yes"}}}}`}, ""))
	if bad.Code != "FailedPrecondition" || !strings.Contains(bad.Error, "config schema") {
		t.Errorf("a run config of the wrong type answered %q (%s), want FailedPrecondition", bad.Code, bad.Error)
	}

	// A failing launch while a watch runs: the watch reports it, and the reads return its run and log.
	w := startWatch(t, binary, config, map[string]any{"jobs": []any{job}, "interval_minutes": 1})
	// The plugin's first poll marks when the watch began; give it a moment so the failure lands after it.
	time.Sleep(5 * time.Second)
	failed := launched(t, write(t, binary, config, "launch_run", map[string]any{"job": job, "run_config": `{"ops": {"list_files": {"config": {"fail": true}}}}`}))
	if s := waitRun(t, base, failed, finished); s.Status != "FAILURE" {
		t.Fatalf("run %s ended %s, want FAILURE", failed, s.Status)
	}
	ev := w.next(t)
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("run_failed: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Target.Kind != "dagster/run" || ev.Event.Target.Namespace != job || ev.Event.Target.Name != failed || ev.Event.Facts["condition"] != "failure" || ev.Event.Facts["failed_steps"] != "list_files" {
		t.Errorf("run_failed event %+v, want run %s of %s failed in list_files", ev.Event, failed, job)
	}

	var runs struct {
		Runs []struct {
			RunID         string            `json:"run_id"`
			Status        string            `json:"status"`
			RunConfigKeys []string          `json:"run_config_keys"`
			Tags          map[string]string `json:"tags"`
		} `json:"runs"`
	}
	read(t, binary, config, "list_runs", map[string]any{"job": job, "status": "FAILURE"}, &runs)
	if len(runs.Runs) != 1 || runs.Runs[0].RunID != failed || !slices.Equal(runs.Runs[0].RunConfigKeys, []string{"ops.list_files.config.fail"}) || runs.Runs[0].Tags["marmot/origin"] != "task_run:e2e" {
		t.Errorf("list_runs after the failed launch: %+v, want only run %s with its config key and its task run tag", runs.Runs, failed)
	}

	type logEvent struct {
		Type       string `json:"type"`
		ErrorCause string `json:"error_cause"`
	}
	var logs struct {
		Events []logEvent `json:"events"`
	}
	read(t, binary, config, "get_run_logs", map[string]any{"run_id": failed}, &logs)
	if !slices.ContainsFunc(logs.Events, func(e logEvent) bool {
		return e.Type == "ExecutionStepFailureEvent" && strings.Contains(e.ErrorCause, "list_files was asked to fail")
	}) {
		t.Errorf("get_run_logs of %s has no step failure with the op's error: %+v", failed, logs.Events)
	}

	// Discovery finds the failed run with the exception its op raised.
	z := harness.UniqueName("e2e-dagster-error")
	p := c.CreatePipeline(t, z, "dagster", map[string]any{"host": base, "zone": z})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 3*time.Minute))
	harness.AssertRunError(t, c, "mrn://asset/pipeline/dagster@"+z+"/"+job, failed, "Exception: list_files was asked to fail")

	// Re-execute the failed run: a new run whose parent it is, failing again with the same config.
	again := launched(t, write(t, binary, config, "reexecute_failed", map[string]any{"run_id": failed}))
	if s := waitRun(t, base, again, finished); s.ParentRunID == nil || *s.ParentRunID != failed || s.Status != "FAILURE" {
		t.Errorf("re-execution %s: %+v, want a failed run whose parent is %s", again, s, failed)
	}
	finishedRun := call(t, binary, config, "plan", toolRequest("terminate_run", map[string]any{"run_id": failed}, ""))
	if finishedRun.Code != "FailedPrecondition" {
		t.Errorf("terminating a finished run answered %q (%s), want FailedPrecondition", finishedRun.Code, finishedRun.Error)
	}

	// A long run, terminated while it runs.
	long := launched(t, write(t, binary, config, "launch_run", map[string]any{"job": job, "run_config": `{"ops": {"list_files": {"config": {"delay_seconds": 300}}}}`}))
	waitRun(t, base, long, func(s runState) bool { return s.Status == "STARTED" && s.CanTerminate })
	write(t, binary, config, "terminate_run", map[string]any{"run_id": long})
	if s := waitRun(t, base, long, finished); s.Status != "CANCELED" {
		t.Errorf("run %s ended %s after terminate_run, want CANCELED", long, s.Status)
	}

	// An asset job run, whose materialization of raw_orders the read returns with its metadata label.
	assets := launched(t, write(t, binary, config, "launch_run", map[string]any{"job": "orders_job"}))
	if s := waitRun(t, base, assets, finished); s.Status != "SUCCESS" {
		t.Fatalf("run %s of orders_job ended %s, want SUCCESS", assets, s.Status)
	}
	var mats struct {
		Materializations []struct {
			RunID        string   `json:"run_id"`
			MetadataKeys []string `json:"metadata_keys"`
		} `json:"materializations"`
	}
	read(t, binary, config, "get_asset_materializations", map[string]any{"asset_key": "raw_orders"}, &mats)
	if len(mats.Materializations) != 1 || mats.Materializations[0].RunID != assets || !slices.Contains(mats.Materializations[0].MetadataKeys, "row_count") {
		t.Errorf("get_asset_materializations of raw_orders: %+v, want one from run %s recording row_count", mats.Materializations, assets)
	}
}
