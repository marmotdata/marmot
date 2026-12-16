//go:build e2e

// Package flink tests the flink plugin: it submits the example jobs in fixture/jobs.json to a Flink session cluster through the JobManager REST API, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that restarting the JobManager, which forgets its jobs, and submitting one WordCount again removes the assets of the jobs that are gone and keeps WordCount's.
package flink

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-flink")

var fx = harness.NewFixture("flink")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func flinkDo(t *testing.T, method, url, contentType string, body []byte, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building %s %s: %v", method, url, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decoding %s: %v: %s", url, err, raw)
		}
	} else if resp.StatusCode != http.StatusOK && out != nil {
		t.Fatalf("%s %s: status %d: %s", method, url, resp.StatusCode, raw)
	}
	return resp.StatusCode
}

// uploadJar copies an example jar out of the JobManager container and uploads it through POST /jars/upload.
func uploadJar(t *testing.T, base, jar string) string {
	t.Helper()
	content := fx.Exec(t, "jobmanager", nil, "cat", jar)
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="jarfile"; filename="`+path.Base(jar)+`"`)
	h.Set("Content-Type", "application/x-java-archive")
	part, err := w.CreatePart(h)
	if err != nil {
		t.Fatalf("building upload: %v", err)
	}
	_, _ = part.Write([]byte(content))
	_ = w.Close()
	var out struct {
		Filename string `json:"filename"`
	}
	flinkDo(t, http.MethodPost, base+"/jars/upload", w.FormDataContentType(), buf.Bytes(), &out)
	if out.Filename == "" {
		t.Fatalf("uploading %s returned no filename", jar)
	}
	return path.Base(out.Filename)
}

// waitState waits for a job to reach its final state. It waits on the fixture, never on an assertion.
func waitState(t *testing.T, base, jid, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	state := ""
	for time.Now().Before(deadline) {
		var job struct {
			State string `json:"state"`
		}
		if flinkDo(t, http.MethodGet, base+"/jobs/"+jid, "", nil, nil) == http.StatusOK {
			flinkDo(t, http.MethodGet, base+"/jobs/"+jid, "", nil, &job)
			state = job.State
			if state == want {
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("job %s is %s after 2m, want %s", jid, state, want)
}

// submit runs every job in a fixture file in order, each to its final state, and records its job id under its key.
func submit(t *testing.T, base, file string, jars, vars map[string]string) {
	t.Helper()
	var f struct {
		Jobs []struct {
			Key   string   `json:"key"`
			Jar   string   `json:"jar"`
			Args  []string `json:"args"`
			Final string   `json:"final"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(fx.File(t, file), &f); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	for _, j := range f.Jobs {
		id, ok := jars[j.Jar]
		if !ok {
			id = uploadJar(t, base, j.Jar)
			jars[j.Jar] = id
		}
		body, _ := json.Marshal(map[string]any{"programArgsList": j.Args})
		var out struct {
			JobID string `json:"jobid"`
		}
		flinkDo(t, http.MethodPost, base+"/jars/"+id+"/run", "application/json", body, &out)
		if out.JobID == "" {
			t.Fatalf("running %s returned no job id", j.Jar)
		}
		waitState(t, base, out.JobID, j.Final)
		vars[j.Key] = out.JobID
	}
}

func TestFlink(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "jobmanager", 8081)
	vars := map[string]string{"ZONE": zone, "FLINK_URL": base}
	jars := map[string]string{}
	submit(t, base, "fixture/jobs.json", jars, vars)
	if harness.Breaking() {
		submit(t, base, "fixture/break.json", jars, vars)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-flink"), "flink", map[string]any{"host": base, "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal (P2-18): a JobManager lists its jobs until it restarts, so restarting it forgets all three; one WordCount is then submitted again. Only what left the JobManager may go: the older WordCount, the failed socket job and their tasks. WordCount keeps its name, so its pipeline and tasks stay, now describing the new job id.
	restart := exec.Command("docker", "compose", "-p", fx.Project, "-f", fx.Path("compose.yml"), "restart", "jobmanager")
	if out, err := restart.CombinedOutput(); err != nil {
		t.Fatalf("restarting the JobManager: %v\n%s", err, out)
	}
	// A restarted container is published on a new ephemeral port (P2-19), so the pipeline is pointed at it.
	base = "http://127.0.0.1:" + fx.Port(t, "jobmanager", 8081)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var overview struct {
			Jobs []json.RawMessage `json:"jobs"`
		}
		var tms struct {
			TaskManagers []struct {
				SlotsNumber int `json:"slotsNumber"`
			} `json:"taskmanagers"`
		}
		ready := false
		if resp, err := http.Get(base + "/jobs/overview"); err == nil {
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &overview) == nil && len(overview.Jobs) == 0 {
				if resp, err := http.Get(base + "/taskmanagers"); err == nil {
					raw, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					ready = json.Unmarshal(raw, &tms) == nil && len(tms.TaskManagers) > 0 && tms.TaskManagers[0].SlotsNumber == 2
				}
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the restarted JobManager did not answer with no jobs and a registered TaskManager within 2m")
		}
		time.Sleep(time.Second)
	}
	c.RepointPipeline(t, p, func(config map[string]any) { config["host"] = base })
	vars["FLINK_URL"] = base
	submit(t, base, "fixture/resubmit.json", map[string]string{}, vars)
	after := harness.LoadExpected(t, fx.Path("expected.json"), vars)
	var gone []string
	for _, m := range after.MRNs() {
		if !strings.Contains(m, "@"+zone+"/wordcount") || strings.Contains(m, "@"+zone+"/wordcount-(") {
			gone = append(gone, m)
		}
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after restarting the JobManager and resubmitting WordCount deleted %d assets, want %d (%v)", third.AssetsDeleted, len(gone), gone)
	}
	harness.AssertCatalog(t, c, after.Without(gone...), gone...)
}
