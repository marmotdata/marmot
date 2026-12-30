//go:build e2e

package airflow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. Each test drives the DAG orders_report, which discovery has already catalogued by the time it runs and which the break step leaves alone. No scheduler runs, so a triggered run stays queued until the test sets its states through the REST API.

// restCall calls Airflow's REST API as the admin and returns the status and body.
type restCall func(t *testing.T, method, path, body string) (int, []byte)

func doREST(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func newRequest(t *testing.T, method, url, body string) *http.Request {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

// rest2 calls Airflow 2 with basic auth.
func rest2(base string) restCall {
	return func(t *testing.T, method, path, body string) (int, []byte) {
		t.Helper()
		req := newRequest(t, method, base+path, body)
		req.SetBasicAuth("admin", "admin")
		return doREST(t, req)
	}
}

// rest3 calls Airflow 3 with a JWT from /auth/token.
func rest3(base string) restCall {
	return func(t *testing.T, method, path, body string) (int, []byte) {
		t.Helper()
		status, raw := doREST(t, newRequest(t, http.MethodPost, base+"/auth/token", `{"username":"admin","password":"admin"}`))
		var tok struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
			t.Fatalf("signing in to Airflow 3: status %d: %s", status, raw)
		}
		req := newRequest(t, method, base+path, body)
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		return doREST(t, req)
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-airflow")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/airflow")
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

func toolcall() *exec.Cmd {
	return exec.Command(toolcallBin)
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request})
	if err != nil {
		t.Fatal(err)
	}
	cmd := toolcall()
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

// watcher is a dag_run_failed watch running in fixture/toolcall.
type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

// startWatch starts the trigger and returns once the plugin has accepted it.
func startWatch(t *testing.T, binary string, config map[string]any, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "dag_run_failed", "params": params, "timeout_seconds": 180})
	if err != nil {
		t.Fatal(err)
	}
	w := &watcher{cmd: toolcall()}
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

func isPaused(t *testing.T, rest restCall, prefix, dagID string) bool {
	t.Helper()
	status, body := rest(t, http.MethodGet, prefix+"/dags/"+dagID, "")
	var d struct {
		IsPaused bool `json:"is_paused"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &d) != nil {
		t.Fatalf("reading DAG %s: status %d: %s", dagID, status, body)
	}
	return d.IsPaused
}

// testTools runs the tools and the trigger against a real Airflow: an allow-list refusal, an unpause and its undo, a trigger whose run then shows in list_dag_runs, a dag_run_failed event for that run once it fails, and a clear of its failed task.
func testTools(t *testing.T, base string, rest restCall, prefix string) {
	binary := buildPlugin(t)
	buildToolcall(t)
	const dag = "orders_report"
	config := map[string]any{"host": base, "username": "admin", "password": "admin"}

	// Without tools.dags nothing is planned.
	denied := call(t, binary, config, "plan", toolRequest("unpause_dag", map[string]any{"dag_id": dag}, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("unpause_dag without tools.dags answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"dags": []any{dag}}

	if !isPaused(t, rest, prefix, dag) {
		t.Fatalf("%s is not paused at the start; the fixture leaves new DAGs paused", dag)
	}
	paused := call(t, binary, config, "plan", toolRequest("trigger_dag_run", map[string]any{"dag_id": dag}, ""))
	if paused.Code != "FailedPrecondition" || !strings.Contains(paused.Error, "paused") {
		t.Errorf("triggering a paused DAG answered %q (%s), want FailedPrecondition", paused.Code, paused.Error)
	}

	// Unpause, trigger a run, see it listed, and pause again through the undo.
	unpaused := write(t, binary, config, "unpause_dag", map[string]any{"dag_id": dag})
	if isPaused(t, rest, prefix, dag) {
		t.Errorf("%s is still paused after unpause_dag", dag)
	}
	badConf := call(t, binary, config, "plan", toolRequest("trigger_dag_run", map[string]any{"dag_id": dag, "conf": `{"limit": 5}`}, ""))
	if badConf.Code != "FailedPrecondition" || !strings.Contains(badConf.Error, "declares no params") {
		t.Errorf("a conf key the DAG does not declare answered %q (%s), want FailedPrecondition", badConf.Code, badConf.Error)
	}
	triggered := write(t, binary, config, "trigger_dag_run", map[string]any{"dag_id": dag})
	var started struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(triggered.Result.After, &started); err != nil || started.RunID == "" {
		t.Fatalf("trigger_dag_run returned %s, want a run_id", triggered.Result.After)
	}
	listed := call(t, binary, config, "execute", toolRequest("list_dag_runs", map[string]any{"dag_id": dag}, ""))
	if listed.Error != "" {
		t.Fatalf("list_dag_runs: %s", listed.Error)
	}
	var runs struct {
		Runs []struct {
			RunID string `json:"run_id"`
			Note  string `json:"note"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(listed.Result.Output, &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs.Runs) != 1 || runs.Runs[0].RunID != started.RunID || !strings.Contains(runs.Runs[0].Note, "task_run:e2e") {
		t.Errorf("list_dag_runs after the trigger: %+v, want only run %s noted with its task run", runs.Runs, started.RunID)
	}
	if unpaused.Result.Undo == nil || unpaused.Result.Undo.Tool != "pause_dag" {
		t.Fatalf("unpause_dag undo %+v, want pause_dag", unpaused.Result.Undo)
	}
	write(t, binary, config, unpaused.Result.Undo.Tool, unpaused.Result.Undo.Params)
	if !isPaused(t, rest, prefix, dag) {
		t.Errorf("%s is not paused after the undo", dag)
	}

	// Fail the run's task and then the run while a watch runs: the watch reports the run, and its failed task can be cleared.
	w := startWatch(t, binary, config, map[string]any{"dags": []any{dag}, "interval_minutes": 1})
	// The plugin's first poll marks when the watch began; give it a moment so the failure lands after it.
	time.Sleep(5 * time.Second)
	runPath := prefix + "/dags/" + dag + "/dagRuns/" + started.RunID
	tiBody := `{"new_state": "failed"}`
	if prefix == "/api/v1" {
		tiBody = `{"new_state": "failed", "dry_run": false}`
	}
	if s, b := rest(t, http.MethodPatch, runPath+"/taskInstances/report", tiBody); s != http.StatusOK {
		t.Fatalf("failing task report: status %d: %s", s, b)
	}
	if s, b := rest(t, http.MethodPatch, runPath, `{"state": "failed"}`); s != http.StatusOK {
		t.Fatalf("failing run %s: status %d: %s", started.RunID, s, b)
	}
	ev := w.next(t)
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("dag_run_failed: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Target.Kind != "airflow/dagrun" || ev.Event.Target.Namespace != dag || ev.Event.Target.Name != started.RunID || ev.Event.Facts["condition"] != "failed" {
		t.Errorf("dag_run_failed event %+v, want run %s of %s failed", ev.Event, started.RunID, dag)
	}

	cleared := write(t, binary, config, "clear_failed_tasks", map[string]any{"dag_id": dag, "run_id": started.RunID})
	if !strings.Contains(cleared.Result.Summary, "Cleared 1") {
		t.Errorf("clear_failed_tasks: %q, want one task instance cleared", cleared.Result.Summary)
	}
	tis := call(t, binary, config, "execute", toolRequest("list_task_instances", map[string]any{"dag_id": dag, "run_id": started.RunID}, ""))
	if tis.Error != "" {
		t.Fatalf("list_task_instances: %s", tis.Error)
	}
	var got struct {
		TaskInstances []struct {
			TaskID string `json:"task_id"`
			State  string `json:"state"`
		} `json:"task_instances"`
	}
	if err := json.Unmarshal(tis.Result.Output, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.TaskInstances) != 1 || got.TaskInstances[0].TaskID != "report" || got.TaskInstances[0].State == "failed" {
		t.Errorf("task instances after the clear: %+v, want report no longer failed", got.TaskInstances)
	}
	again := call(t, binary, config, "plan", toolRequest("clear_failed_tasks", map[string]any{"dag_id": dag, "run_id": started.RunID}, ""))
	if again.Code != "FailedPrecondition" {
		t.Errorf("clearing again answered %q (%s), want FailedPrecondition with nothing left to clear", again.Code, again.Error)
	}
}

// TestAirflowRunError has a scheduler run orders_etl with a task that fails, and finds the exception the task raised on the run. It comes last, as the scheduler leaves runs behind.
func TestAirflowRunError(t *testing.T) {
	c, base := setup(t)
	const dag, runID = "/api/v1/dags/orders_etl", "e2e-fail"
	if s := api(t, http.MethodPost, base+dag+"/dagRuns", `{"dag_run_id": "`+runID+`"}`); s != http.StatusOK {
		t.Fatalf("triggering a run: status %d", s)
	}
	if s := api(t, http.MethodPatch, base+dag, `{"is_paused": false}`); s != http.StatusOK {
		t.Fatalf("unpausing orders_etl: status %d", s)
	}
	fx.Exec(t, "airflow", nil, "bash", "-c", "touch /tmp/e2e-fail; nohup airflow scheduler >/tmp/scheduler.log 2>&1 &")
	rest := rest2(base)
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
		s, b := rest(t, http.MethodGet, dag+"/dagRuns/"+runID, "")
		var run struct {
			State string `json:"state"`
		}
		if s == http.StatusOK && json.Unmarshal(b, &run) == nil && run.State == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s has not failed: status %d: %s", runID, s, b)
		}
	}
	z := harness.UniqueName("e2e-airflow-error")
	p := c.CreatePipeline(t, z, "airflow", map[string]any{"host": base, "username": "admin", "password": "admin", "zone": z})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 3*time.Minute))
	harness.AssertRunError(t, c, "mrn://asset/pipeline/airflow@"+z+"/orders_etl", runID, "airflow.exceptions.AirflowException: Bash command failed. The command returned a non-zero exit code 1.")
}
