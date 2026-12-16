//go:build e2e

// Package bigquery tests the bigquery plugin against the goccy BigQuery emulator: it seeds datasets, tables, rows and a view through the emulator's REST API from fixture/seed.json, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json and expected_schemas.json, then checks a second run changes nothing and that deleting a table removes its asset. The plugin finds the emulator only through BIGQUERY_EMULATOR_HOST in Marmot's environment, so the stack must be started with E2E_EXTRA_ENV pointing at stack.env in this directory.
package bigquery

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// emulator is the host port compose.yml publishes and stack.env names; the two must agree.
const emulator = "http://127.0.0.1:19145"

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-bigquery")

var fx = harness.NewFixture("bigquery")

var seeded bool

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply sends each request in a fixture file to the emulator and fails on any non-2xx answer.
func apply(t *testing.T, file string) {
	t.Helper()
	var reqs []struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(fx.File(t, file), &reqs); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	for _, r := range reqs {
		var body io.Reader
		if r.Body != nil {
			body = bytes.NewReader(r.Body)
		}
		req, err := http.NewRequest(r.Method, emulator+r.Path, body)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: status %d: %s", r.Method, r.Path, resp.StatusCode, raw)
		}
	}
}

// setUp starts the emulator and seeds it once for every test in the package.
func setUp(t *testing.T) *harness.Client {
	t.Helper()
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	if fx.Port(t, "bigquery", 9050) != "19145" {
		t.Fatalf("compose.yml must publish the emulator on 19145, the port stack.env names")
	}
	if !seeded {
		apply(t, "fixture/seed.json")
		if harness.Breaking() {
			apply(t, "fixture/break.json")
		}
		seeded = true
	}
	return c
}

// deadEndKey is a throwaway service account key whose token endpoint is a closed local port. The plugin requires one auth method even though BIGQUERY_EMULATOR_HOST overrides them all; if the stack was started without that variable, this key fails locally instead of sending anything to Google.
func deadEndKey(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating a key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatalf("encoding the key: %v", err)
	}
	raw, _ := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "e2e-project",
		"private_key_id": "e2e",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "e2e@e2e-project.iam.gserviceaccount.com",
		"client_id":      "1",
		"token_uri":      "http://127.0.0.1:1/token",
	})
	return string(raw)
}

func newPipeline(t *testing.T, c *harness.Client, zone string) *harness.Pipeline {
	t.Helper()
	p := c.CreatePipeline(t, harness.UniqueName("e2e-bigquery"), "bigquery", map[string]any{
		"project_id": "e2e-project", "credentials_json": deadEndKey(t), "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	return p
}

// runOnce runs the pipeline and turns a run that went to the dead-end token endpoint into SKIP-INFRA, because that means the stack lacks BIGQUERY_EMULATOR_HOST rather than that Marmot is wrong.
func runOnce(t *testing.T, c *harness.Client, p *harness.Pipeline) *harness.JobRun {
	t.Helper()
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	if run.Status != "succeeded" {
		text := ""
		if run.ErrorMessage != nil {
			text += *run.ErrorMessage
		}
		if run.Log != nil {
			text += *run.Log
		}
		if strings.Contains(text, "127.0.0.1:1") {
			t.Skipf("%s Marmot was started without BIGQUERY_EMULATOR_HOST; start the stack with E2E_EXTRA_ENV=%s", harness.InfraPrefix, fx.Path("stack.env"))
		}
	}
	harness.RequireSucceeded(t, run)
	return run
}

// assertSchemas compares the json_schema each named asset holds with expected_schemas.json.
func assertSchemas(t *testing.T, c *harness.Client, zone, section string) {
	t.Helper()
	raw := strings.ReplaceAll(string(fx.File(t, "expected_schemas.json")), "${ZONE}", zone)
	var all map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
		t.Fatalf("decoding expected_schemas.json: %v", err)
	}
	var want map[string]any
	if err := json.Unmarshal(all[section], &want); err != nil || len(want) == 0 {
		t.Fatalf("expected_schemas.json has no %q section: %v", section, err)
	}
	for mrn, w := range want {
		a := c.AssetByMRN(t, mrn)
		if a == nil {
			t.Errorf("asset %s is not in Marmot", mrn)
			continue
		}
		var got any
		if err := json.Unmarshal([]byte(a.Schema["json_schema"]), &got); err != nil {
			t.Errorf("%s: schema.json_schema is not JSON: %v", mrn, err)
			continue
		}
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(w)
		if !bytes.Equal(gb, wb) {
			t.Errorf("%s: json_schema differs\n got: %s\nwant: %s", mrn, gb, wb)
		}
	}
}

func TestBigQuery(t *testing.T) {
	c := setUp(t)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	p := newPipeline(t, c, zone)

	// First run: exactly the expected assets, fields, schemas and lineage.
	run := runOnce(t, c, p)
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
	assertSchemas(t, c, zone, "main")
	if t.Failed() {
		return
	}

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := runOnce(t, c, p)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was. The plugin reaches the emulator only through BIGQUERY_EMULATOR_HOST, so the emulator is stopped; it keeps its data in memory, so it is seeded again when it comes back.
	harness.SourceDown(t, c, p, want, func(st testing.TB) func() {
		fx.Stop(st, "bigquery")
		return func() {
			fx.Start(st, "bigquery")
			apply(st.(*testing.T), "fixture/seed.json")
			if harness.Breaking() {
				apply(st.(*testing.T), "fixture/break.json")
			}
		}
	})

	// A source-down run left going by the step's timeout (the known issuebigquery) must end before the removal step, or it does the removal itself.
	waitIdle(t, c, p.ID, 16*time.Minute)

	// Removal: delete staging.tmp; its asset and edge go.
	apply(t, "fixture/remove.json")
	gone := "mrn://asset/table/bigquery@" + zone + "/e2e-project.staging.tmp"
	third := runOnce(t, c, p)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// TestBigQueryFieldDescriptions checks that a column's description reaches its json_schema property, separately from TestBigQuery so a gap here does not hide the rest.
func TestBigQueryFieldDescriptions(t *testing.T) {
	c := setUp(t)
	own := harness.UniqueName("e2e-bigquery-desc")
	p := newPipeline(t, c, own)
	runOnce(t, c, p)
	assertSchemas(t, c, own, "field_descriptions")
}

// waitIdle waits until no run of the pipeline is still going. A source-down run that outlived the step's timeout keeps retrying until the plugin's own deadline and then finishes, so without this wait it can do the removal step's deletions itself and the removal run counts none. It waits on Marmot's job, never on an assertion.
func waitIdle(t *testing.T, c *harness.Client, pipelineID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var out struct {
			Runs []harness.JobRun `json:"runs"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/ingestion/runs?schedule_id="+pipelineID+"&limit=50", nil, http.StatusOK, &out)
		busy := 0
		for i := range out.Runs {
			if !out.Runs[i].Done() {
				busy++
			}
		}
		if busy == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pipeline %s still has %d run(s) going after %s", pipelineID, busy, timeout)
		}
		time.Sleep(2 * time.Second)
	}
}
