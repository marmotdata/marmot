//go:build e2e

// Package snowflake tests the snowflake plugin against fakesnow, a Snowflake emulator that speaks the SQL API v2, behind WireMock, which answers the statements fakesnow cannot run from fixture/mappings and passes the rest through (README.md). It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then a second run changes nothing, a data query through Marmot reads past fakesnow's first result partition, tools plan and execute over the plugin protocol with fixture/toolcall, a revoked token fails the run, the source going down fails a run without withdrawing anything, and dropping a table removes its asset and edges.
package snowflake

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-snowflake")

var fx = harness.NewFixture("snowflake")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// post sends a request to a local fake and returns the status and body.
func post(t *testing.T, url string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encoding a request to %s: %v", url, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(http.MethodPost, url, reader)
	if err != nil {
		t.Fatalf("building a request to %s: %v", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer e2e-seed")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("calling %s: %v", url, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// apply runs a SQL file against fakesnow one statement at a time, as its SQL API takes one statement per request. Statements are separated by a semicolon at the end of a line; lines starting with -- are comments.
func apply(t *testing.T, fakesnow, file string) {
	t.Helper()
	for _, chunk := range strings.Split(string(fx.File(t, file)), ";\n") {
		var lines []string
		for _, line := range strings.Split(chunk, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				lines = append(lines, line)
			}
		}
		stmt := strings.TrimSpace(strings.Join(lines, "\n"))
		if stmt == "" {
			continue
		}
		body := map[string]any{"statement": stmt}
		// fakesnow resolves the range() table function only with a current schema, and creates a session's database when it is missing, so the schema is set only for the statement that needs it, after ANALYTICS exists.
		if strings.Contains(stmt, "range(") {
			body["database"], body["schema"] = "ANALYTICS", "RAW"
		}
		status, answer := post(t, fakesnow+"/api/v2/statements", body)
		if status != http.StatusOK {
			t.Fatalf("%s: %q answered %d: %s", file, stmt, status, answer)
		}
	}
}

type journalEntry struct {
	Request struct {
		Method string `json:"method"`
		URL    string `json:"url"`
		Body   string `json:"body"`
	} `json:"request"`
	StubMapping struct {
		ID string `json:"id"`
	} `json:"stubMapping"`
	WasMatched bool `json:"wasMatched"`
}

// journal returns every request WireMock has received since the last reset, oldest first.
func journal(t *testing.T, base string) []journalEntry {
	t.Helper()
	resp, err := http.Get(base + "/__admin/requests")
	if err != nil {
		t.Fatalf("reading the fake's request journal: %v", err)
	}
	defer resp.Body.Close()
	var j struct {
		Requests []journalEntry `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&j); err != nil {
		t.Fatalf("decoding the fake's request journal: %v", err)
	}
	for i, k := 0, len(j.Requests)-1; i < k; i, k = i+1, k-1 {
		j.Requests[i], j.Requests[k] = j.Requests[k], j.Requests[i]
	}
	return j.Requests
}

// Mapping ids, uuid5 of "marmot-e2e-snowflake/<file name>" as fixture/mappings writes them.
const (
	throttledID = "warehouses-throttled"
	tasksID     = "pipelines-tasks-result"
)

// mappingIDs reads each mapping file's id, so the journal can be checked against the mappings by name.
func mappingIDs(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(fx.Path("fixture/mappings/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no mappings in fixture/mappings: %v", err)
	}
	ids := map[string]string{}
	for _, f := range files {
		var m struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(fx.File(t, "fixture/mappings/"+filepath.Base(f)), &m); err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
		ids[strings.TrimSuffix(filepath.Base(f), ".json")] = m.ID
	}
	return ids
}

// requireAllMatched fails the test when any request reached WireMock that no mapping answered: the fixture would then not be saying what the plugin sent.
func requireAllMatched(t *testing.T, base string) {
	t.Helper()
	for _, r := range journal(t, base) {
		if !r.WasMatched {
			t.Errorf("no mapping answered %s %s: %s", r.Request.Method, r.Request.URL, r.Request.Body)
		}
	}
}

// buildPlugin builds the plugin binary from this tree for fixture/toolcall.
func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-snowflake")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/snowflake")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		TargetKind   string          `json:"target_kind"`
		Summary      string          `json:"summary"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Target  string          `json:"target"`
		Summary string          `json:"summary"`
		Before  json.RawMessage `json:"before"`
		After   json.RawMessage `json:"after"`
		Output  json.RawMessage `json:"output"`
		Undo    *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	Event   *struct {
		Target struct {
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"target"`
		Facts       map[string]any `json:"facts"`
		Fingerprint string         `json:"fingerprint"`
		Detail      string         `json:"detail"`
	} `json:"event"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request, asset any) toolAnswer {
	t.Helper()
	return callWith(t, map[string]any{"binary": binary, "config": config, "op": op, "request": request, "asset": asset})
}

// callWith sends fixture/toolcall a request it is given whole.
func callWith(t *testing.T, request map[string]any) toolAnswer {
	t.Helper()
	op := request["op"]
	in, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = fx.Path("fixture/toolcall")
	cmd.Env = append(os.Environ(), "GOWORK=off")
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
	return map[string]any{"tool": tool, "params": params, "identity": "e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

func jsonEq(t *testing.T, what string, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Errorf("%s: %s is not JSON: %v", what, got, err)
		return
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: want %s is not JSON: %v", what, want, err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if !bytes.Equal(gb, wb) {
		t.Errorf("%s:\n got: %s\nwant: %s", what, gb, wb)
	}
}

func TestSnowflake(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	fakesnow := "http://127.0.0.1:" + fx.Port(t, "fakesnow", 64616)
	base := "http://127.0.0.1:" + fx.Port(t, "snowflake", 8080)
	post(t, base+"/__admin/scenarios/reset", nil)
	req, _ := http.NewRequest(http.MethodDelete, base+"/__admin/requests", nil)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	ids := mappingIDs(t)

	apply(t, fakesnow, "fixture/seed.sql")
	if harness.Breaking() {
		apply(t, fakesnow, "fixture/break.sql")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	config := map[string]any{
		"account": "e2e-account", "token": "e2e-pat", "url": base, "warehouse": "MARMOT_WH", "role": "MARMOT_READER", "zone": zone,
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-snowflake"), "snowflake", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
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

	// The first SHOW WAREHOUSES was throttled once and retried as the same request, and SHOW TASKS answered asynchronously and was polled to its result.
	var throttled, retried, polled int
	for _, r := range journal(t, base) {
		switch r.StubMapping.ID {
		case ids[throttledID]:
			throttled++
		case ids["warehouses"]:
			if strings.Contains(r.Request.URL, "retry=true") {
				retried++
			}
		case ids[tasksID]:
			polled++
		}
	}
	if throttled != 1 || retried != 1 {
		t.Errorf("SHOW WAREHOUSES was throttled %d times and retried %d times, want 1 and 1", throttled, retried)
	}
	if polled != 1 {
		t.Errorf("the running SHOW TASKS was polled %d times to its result, want 1", polled)
	}
	requireAllMatched(t, base)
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

	t.Run("Query", func(t *testing.T) { testQuery(t, c, config) })
	t.Run("Tools", func(t *testing.T) { testTools(t, base, config) })
	t.Run("RevokedToken", func(t *testing.T) {
		revoked := map[string]any{"account": "e2e-account", "token": "e2e-revoked", "url": base, "zone": zone + "-revoked"}
		rp := c.CreatePipeline(t, harness.UniqueName("e2e-snowflake-revoked"), "snowflake", revoked)
		t.Cleanup(func() { c.DeletePipeline(t, rp.ID) })
		r := c.RunPipeline(t, rp.ID, 3*time.Minute)
		if r.Status != "failed" {
			t.Fatalf("a run with a revoked token ended %q, want failed", r.Status)
		}
		if r.ErrorMessage == nil || !strings.Contains(*r.ErrorMessage, "401") || strings.Contains(*r.ErrorMessage, "e2e-revoked") {
			t.Errorf("a revoked token's run should fail naming Snowflake's 401 and never the token, got %v", r.ErrorMessage)
		}
		if r.AssetsCreated != 0 || r.AssetsDeleted != 0 {
			t.Errorf("a revoked token's run changed the catalog: created %d, deleted %d", r.AssetsCreated, r.AssetsDeleted)
		}
	})

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop one table; its asset and every edge touching it go.
	apply(t, fakesnow, "fixture/remove.sql")
	gone := "mrn://asset/table/snowflake@" + zone + "/analytics.mart.customer_totals"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}

// testQuery runs a data query through Marmot against a queryable pipeline for the same account. The statement reads 12,000 rows; Marmot asks the plugin for one row more than its 10,000 cap, which lies in fakesnow's second result partition, so the run proves the plugin reads past the first partition and stops there.
func testQuery(t *testing.T, c *harness.Client, config map[string]any) {
	name := harness.UniqueName("e2e-snowflake-query")
	var qp struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": name, "plugin_id": "snowflake", "config": config, "cron_expression": "", "enabled": false, "queryable": true,
	}, http.StatusCreated, &qp)
	t.Cleanup(func() { c.DeletePipeline(t, qp.ID) })

	var res struct {
		Columns []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"columns"`
		Rows           [][]any  `json:"rows"`
		RowCount       int64    `json:"row_count"`
		Truncated      bool     `json:"truncated"`
		ReferencedMRNs []string `json:"referenced_mrns"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/query/run", map[string]any{
		"source": name, "statement": "SELECT N, KIND FROM ANALYTICS.RAW.EVENTS ORDER BY N", "max_rows": 10000,
	}, http.StatusOK, &res)

	if len(res.Columns) != 2 || res.Columns[0].Name != "N" || res.Columns[1].Name != "KIND" {
		t.Errorf("columns %+v, want N and KIND", res.Columns)
	}
	if res.RowCount != 10000 || len(res.Rows) != 10000 || !res.Truncated {
		t.Fatalf("query returned %d rows (row_count %d, truncated %v), want 10000 and truncated", len(res.Rows), res.RowCount, res.Truncated)
	}
	if fmt.Sprint(res.Rows[0]) != "[1 click]" || fmt.Sprint(res.Rows[9999]) != "[10000 click]" {
		t.Errorf("first and last rows %v and %v, want [1 click] and [10000 click]", res.Rows[0], res.Rows[9999])
	}
	wantMRN := "mrn://asset/table/snowflake@" + zone + "/analytics.raw.events"
	if len(res.ReferencedMRNs) != 1 || res.ReferencedMRNs[0] != wantMRN {
		t.Errorf("referenced MRNs %v, want [%s] from the EXPLAIN plan", res.ReferencedMRNs, wantMRN)
	}

	// A write is refused before it reaches Snowflake.
	r := c.Do(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": name, "statement": "DELETE FROM ANALYTICS.RAW.EVENTS"})
	if r.Status == http.StatusOK {
		t.Errorf("a DELETE ran through Marmot")
	}
}

// testTools plans and executes tools over the plugin protocol: two reads (warehouse status from WireMock, table query history from fakesnow's ACCOUNT_USAGE tables), and a warehouse suspend that is refused on a stale precondition, runs on the planned one and is undone by its inverse. It also previews a table and watches the task_failed trigger until it reports the failed run of PIPELINES.ETL.BUILD_DAILY that WireMock's TASK_HISTORY answer holds.
func testTools(t *testing.T, base string, config map[string]any) {
	binary := buildPlugin(t)
	wh := map[string]any{"warehouse": "TRANSFORM_WH"}

	status := call(t, binary, config, "execute", toolRequest("warehouse_status", wh, ""), nil)
	if status.Error != "" {
		t.Fatalf("warehouse_status: %s", status.Error)
	}
	jsonEq(t, "warehouse_status output", status.Result.Output, `{"name":"TRANSFORM_WH","state":"STARTED","type":"STANDARD","size":"Small","running":2,"queued":0,"auto_suspend":300,"auto_resume":true,"scaling_policy":"ECONOMY"}`)

	history := call(t, binary, config, "execute", toolRequest("table_query_history", map[string]any{"database": "ANALYTICS", "schema": "RAW", "table": "ORDERS", "days": 7, "limit": 10}, ""), nil)
	if history.Error != "" {
		t.Fatalf("table_query_history: %s", history.Error)
	}
	var queries struct {
		Queries []map[string]any `json:"queries"`
	}
	if err := json.Unmarshal(history.Result.Output, &queries); err != nil {
		t.Fatalf("table_query_history output %s: %v", history.Result.Output, err)
	}
	if len(queries.Queries) != 2 || queries.Queries[0]["query_id"] != "e2e-q-task" || queries.Queries[1]["query_id"] != "e2e-q-totals" ||
		queries.Queries[1]["user"] != "ALICE" || queries.Queries[1]["warehouse"] != "TRANSFORM_WH" || queries.Queries[1]["elapsed_ms"] != float64(1250) {
		t.Errorf("table_query_history for ORDERS: %s, want e2e-q-task then e2e-q-totals (ALICE on TRANSFORM_WH, 1250 ms)", history.Result.Output)
	}

	plan := call(t, binary, config, "plan", toolRequest("suspend_warehouse", wh, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning suspend_warehouse: %s", plan.Error)
	}
	if plan.Plan.Target != "mrn://asset/warehouse/snowflake@"+zone+"/transform_wh" || plan.Plan.TargetKind != "snowflake/warehouse" {
		t.Errorf("suspend_warehouse targets %s (%s), want the TRANSFORM_WH asset", plan.Plan.Target, plan.Plan.TargetKind)
	}
	jsonEq(t, "suspend_warehouse before", plan.Plan.Before, `{"state":"STARTED","size":"Small"}`)
	jsonEq(t, "suspend_warehouse after", plan.Plan.After, `{"state":"SUSPENDED"}`)

	stale := call(t, binary, config, "execute", toolRequest("suspend_warehouse", wh, "sha256:0000"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("executing on a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}

	done := call(t, binary, config, "execute", toolRequest("suspend_warehouse", wh, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("executing suspend_warehouse: %s", done.Error)
	}
	if done.Result.Undo == nil || done.Result.Undo.Tool != "resume_warehouse" || done.Result.Undo.Params["warehouse"] != "TRANSFORM_WH" {
		t.Errorf("suspend_warehouse undo %+v, want resume_warehouse of TRANSFORM_WH", done.Result.Undo)
	}
	after := call(t, binary, config, "execute", toolRequest("warehouse_status", wh, ""), nil)
	if after.Error != "" || !strings.Contains(string(after.Result.Output), `"state":"SUSPENDED"`) {
		t.Errorf("after suspending, warehouse_status said %s %s", after.Result.Output, after.Error)
	}

	undoPlan := call(t, binary, config, "plan", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, ""), nil)
	if undoPlan.Error != "" {
		t.Fatalf("planning the undo: %s", undoPlan.Error)
	}
	undone := call(t, binary, config, "execute", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, undoPlan.Plan.Precondition), nil)
	if undone.Error != "" {
		t.Fatalf("executing the undo: %s", undone.Error)
	}

	// Each change reached Snowflake once, tagged with the task run that made it.
	var suspends, resumes int
	for _, r := range journal(t, base) {
		if strings.Contains(r.Request.Body, `ALTER WAREHOUSE \"TRANSFORM_WH\" SUSPEND`) {
			suspends++
		}
		if strings.Contains(r.Request.Body, `ALTER WAREHOUSE \"TRANSFORM_WH\" RESUME`) {
			resumes++
		}
		if strings.Contains(r.Request.Body, "ALTER WAREHOUSE") && !strings.Contains(r.Request.Body, `"query_tag":"marmot task_run:e2e e2e@example.com"`) {
			t.Errorf("a change went without the task run's query tag: %s", r.Request.Body)
		}
	}
	if suspends != 1 || resumes != 1 {
		t.Errorf("Snowflake saw %d suspends and %d resumes, want 1 and 1", suspends, resumes)
	}

	preview := call(t, binary, config, "preview", nil, map[string]any{
		"type": "Table", "metadata": map[string]any{"database": "ANALYTICS", "schema": "RAW", "table_name": "ORDERS"},
	})
	if preview.Error != "" {
		t.Fatalf("previewing ORDERS: %s", preview.Error)
	}
	var rows []string
	for _, r := range preview.Rows {
		rows = append(rows, fmt.Sprint(r))
	}
	sort.Strings(rows)
	if fmt.Sprint(preview.Columns) != "[ID CUSTOMER_ID AMOUNT PLACED_AT]" || strings.Join(rows, " ") != "[1 1 12.50 2026-01-02T10:00:00Z] [2 1 250.00 2026-01-03T11:30:00Z] [3 2 99.99 2026-01-03T12:00:00Z]" {
		t.Errorf("preview of ORDERS: columns %v rows %v", preview.Columns, preview.Rows)
	}

	// A database outside the manifest's identifier pattern is refused before the plugin sees it.
	refused := callWith(t, map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "task_failed", "params": map[string]any{"databases": []string{`P"; DROP DATABASE X; --`}}})
	if refused.Error == "" {
		t.Errorf("a watch on a database name outside the manifest was accepted")
	}

	watched := callWith(t, map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "task_failed", "params": map[string]any{"databases": []string{"PIPELINES"}}})
	if watched.Error != "" || watched.Event == nil {
		t.Fatalf("watching task_failed: %s", watched.Error)
	}
	ev := watched.Event
	if ev.Target.Kind != "snowflake/task" || ev.Target.Namespace != "e2e-account" || ev.Target.Name != "PIPELINES.ETL.BUILD_DAILY" {
		t.Errorf("task_failed target %+v, want snowflake/task e2e-account PIPELINES.ETL.BUILD_DAILY", ev.Target)
	}
	if ev.Facts["condition"] != "failed" || ev.Facts["database"] != "PIPELINES" || ev.Facts["schema"] != "ETL" || ev.Facts["task"] != "BUILD_DAILY" ||
		ev.Facts["error_code"] != "100038" || ev.Facts["query_id"] != "e2e-q-failed" {
		t.Errorf("task_failed facts %v", ev.Facts)
	}
	if ev.Detail != "Numeric value 'abc' is not recognized" || !strings.HasPrefix(ev.Fingerprint, "sha256:") {
		t.Errorf("task_failed detail %q and fingerprint %q", ev.Detail, ev.Fingerprint)
	}
	var polls int
	for _, r := range journal(t, base) {
		if strings.Contains(r.Request.Body, "marmot:task_failures") {
			polls++
		}
	}
	if polls < 1 {
		t.Errorf("the watch never read PIPELINES's task history")
	}
}
