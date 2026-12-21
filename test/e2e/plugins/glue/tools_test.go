//go:build e2e

package glue

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tools run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. Moto keeps job runs and crawls where they are (manual state transitions), so preconditions see a run still starting and a crawl still running. Moto has no BatchStopJobRun and cannot make a run or a crawl fail, so stop_job_run is only planned here and the job_run_failed and crawler_failed triggers are covered by the plugin's unit tests.

const trapSecret = "E2E-TRAP-SECRET"

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-glue")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/glue")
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
		After        json.RawMessage `json:"after"`
		Precondition string          `json:"precondition"`
		Warnings     []string        `json:"warnings"`
	} `json:"plan"`
	Result *struct {
		Target  string          `json:"target"`
		Summary string          `json:"summary"`
		After   json.RawMessage `json:"after"`
		Output  json.RawMessage `json:"output"`
	} `json:"result"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// toolcallBin is fixture/toolcall built by testTools.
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

// call runs one plugin call through fixture/toolcall and returns its answer and the raw JSON.
func call(t *testing.T, binary string, config map[string]any, op string, request map[string]any) (toolAnswer, string) {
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
	return a, string(out)
}

func toolRequest(tool string, params map[string]any, precondition string) map[string]any {
	return map[string]any{"tool": tool, "params": params, "identity": "user:e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

// plan plans a write tool and fails the test if it is refused.
func plan(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) toolAnswer {
	t.Helper()
	a, raw := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if a.Error != "" || a.Plan == nil {
		t.Fatalf("planning %s: %s (%s)", tool, a.Error, a.Code)
	}
	if strings.Contains(raw, trapSecret) {
		t.Errorf("the plan of %s shows the job's secret default argument: %s", tool, raw)
	}
	return a
}

// write plans a write tool and executes it against the plan's precondition.
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) toolAnswer {
	t.Helper()
	p := plan(t, binary, config, tool, params)
	done, raw := call(t, binary, config, "execute", toolRequest(tool, params, p.Plan.Precondition))
	if done.Error != "" || done.Result == nil {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	if strings.Contains(raw, trapSecret) {
		t.Errorf("the result of %s shows the job's secret default argument: %s", tool, raw)
	}
	return done
}

// refused checks that planning a tool is refused with the code given.
func refused(t *testing.T, binary string, config map[string]any, tool string, params map[string]any, code string) {
	t.Helper()
	a, _ := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if a.Code != code {
		t.Errorf("%s %v answered %q (%s), want %s", tool, params, a.Code, a.Error, code)
	}
}

// holdStates makes Moto keep job runs and crawls in the state they start in.
func holdStates(t *testing.T, endpoint string) {
	t.Helper()
	for _, model := range []string{"glue::job_run", "glue::crawl"} {
		body, _ := json.Marshal(map[string]any{"model_name": model, "transition": map[string]any{"progression": "manual", "times": 100000}})
		resp, err := http.Post(endpoint+"/moto-api/state-manager/set-transition", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("setting Moto's %s transition: %v", model, err)
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("setting Moto's %s transition answered %d", model, resp.StatusCode)
		}
	}
}

// testTools starts a run of e2e-load-orders with an argument, reads it back, checks a second start and a stop plan, and starts and stops the crawler.
func testTools(t *testing.T, endpoint string, creds map[string]any) {
	holdStates(t, endpoint)
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"credentials": creds}
	job := map[string]any{"job_name": "e2e-load-orders"}

	// Without tools.jobs and tools.crawlers nothing is planned.
	refused(t, binary, config, "start_job_run", job, "PermissionDenied")
	refused(t, binary, config, "start_crawler", map[string]any{"crawler_name": "e2e-lake-crawler"}, "PermissionDenied")
	config["tools"] = map[string]any{"jobs": []any{"e2e-load-*"}, "crawlers": []any{"e2e-lake-crawler"}}
	refused(t, binary, config, "start_job_run", map[string]any{"job_name": "e2e-cleanup"}, "PermissionDenied")

	// Arguments the job does not declare, or that load code, are refused.
	refused(t, binary, config, "start_job_run", map[string]any{"job_name": "e2e-load-orders", "arguments": `{"--undeclared": "x"}`}, "FailedPrecondition")
	refused(t, binary, config, "start_job_run", map[string]any{"job_name": "e2e-load-orders", "arguments": `{"--extra-py-files": "s3://elsewhere/x.py"}`}, "FailedPrecondition")

	// A run with one argument overridden, read back with get_job_run, which names the arguments but never shows their values.
	started := write(t, binary, config, "start_job_run", map[string]any{"job_name": "e2e-load-orders", "arguments": `{"--run_date": "2026-12-01"}`})
	var after struct {
		JobName string `json:"job_name"`
		RunID   string `json:"run_id"`
	}
	if err := json.Unmarshal(started.Result.After, &after); err != nil || after.JobName != "e2e-load-orders" || !strings.HasPrefix(after.RunID, "jr_") {
		t.Fatalf("start_job_run returned %s, want the job and a jr_ run id", started.Result.After)
	}
	t.Logf("start_job_run started run %s of e2e-load-orders", after.RunID)
	read, raw := call(t, binary, config, "execute", toolRequest("get_job_run", map[string]any{"job_name": "e2e-load-orders", "run_id": after.RunID}, ""))
	if read.Error != "" || read.Result == nil {
		t.Fatalf("get_job_run: %s (%s)", read.Error, read.Code)
	}
	var run struct {
		State         string   `json:"state"`
		RunID         string   `json:"run_id"`
		ArgumentNames []string `json:"argument_names"`
	}
	if err := json.Unmarshal(read.Result.Output, &run); err != nil {
		t.Fatalf("get_job_run output %s: %v", read.Result.Output, err)
	}
	// Moto merges the job's default arguments into the run's, as Glue does.
	if run.RunID != after.RunID || run.State != "STARTING" || strings.Join(run.ArgumentNames, ",") != "--db_password,--run_date" {
		t.Errorf("get_job_run returned %s, want the run STARTING with argument names --db_password and --run_date", read.Result.Output)
	}
	if strings.Contains(raw, trapSecret) || strings.Contains(raw, "2026-12-01") {
		t.Errorf("get_job_run shows argument values: %s", raw)
	}

	// The job allows one run at a time, so a second start is refused while the first is going.
	refused(t, binary, config, "start_job_run", job, "FailedPrecondition")
	// A stop of the starting run plans; Moto has no BatchStopJobRun to execute it against.
	stop := plan(t, binary, config, "stop_job_run", map[string]any{"job_name": "e2e-load-orders", "run_id": after.RunID})
	if stop.Plan.Target != "jobrun/e2e-load-orders/"+after.RunID || !strings.Contains(string(stop.Plan.After), "STOPPING") {
		t.Errorf("stop_job_run plan %+v, want the run going to STOPPING", stop.Plan)
	}

	// The crawler starts, refuses a second start, stops, and refuses a second stop.
	crawler := map[string]any{"crawler_name": "e2e-lake-crawler"}
	p := plan(t, binary, config, "start_crawler", crawler)
	if !strings.Contains(strings.Join(p.Plan.Warnings, " "), "database e2e_lake with update behavior UPDATE_IN_DATABASE and delete behavior LOG") {
		t.Errorf("start_crawler warnings %v, want the crawler's database and schema change policy", p.Plan.Warnings)
	}
	write(t, binary, config, "start_crawler", crawler)
	refused(t, binary, config, "start_crawler", crawler, "FailedPrecondition")
	write(t, binary, config, "stop_crawler", crawler)
	refused(t, binary, config, "stop_crawler", crawler, "FailedPrecondition")
}
