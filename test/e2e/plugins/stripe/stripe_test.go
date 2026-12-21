//go:build e2e

// Package stripe runs the stripe plugin through Marmot against stripe-mock, Stripe's official API mock, with WireMock in front for what stripe-mock cannot do (a stable account, a second page of products, a removal and the break), and checks what lands against expected.json; then that a second run changes nothing, that an unreachable API leaves the catalog alone, that the tools plan and execute over the plugin protocol with fixture/toolcall, and that a meter Stripe stops returning is removed.
package stripe

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone   = harness.UniqueName("e2e-stripe")
	whZone = harness.UniqueName("e2e-stripe-wh")
)

var fx = harness.NewFixture("stripe")

const product = "prod_QXg1hqf4jFNsqG"

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// load adds every mapping in a fixture directory to the WireMock in front of stripe-mock.
func load(t *testing.T, base, dir string) {
	t.Helper()
	files, err := filepath.Glob(fx.Path(dir + "/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no mappings in %s: %v", dir, err)
	}
	for _, f := range files {
		body := fx.File(t, dir+"/"+filepath.Base(f))
		resp, err := http.Post(base+"/__admin/mappings", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("loading %s: %v", f, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("loading %s: status %d", f, resp.StatusCode)
		}
	}
}

// requireAllMatched fails for any request no mapping answered, so a request the fixture did not expect cannot pass unnoticed.
func requireAllMatched(t *testing.T, base string) {
	t.Helper()
	resp, err := http.Get(base + "/__admin/requests/unmatched")
	if err != nil {
		t.Fatalf("reading unmatched requests: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Requests []struct {
			Method string `json:"method"`
			URL    string `json:"url"`
		} `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding unmatched requests: %v", err)
	}
	for _, r := range out.Requests {
		t.Errorf("no mapping answered %s %s", r.Method, r.URL)
	}
}

func reset(t *testing.T, base string) {
	t.Helper()
	for _, path := range []string{"/__admin/mappings/reset", "/__admin/requests/reset"} {
		resp, err := http.Post(base+path, "application/json", nil)
		if err != nil {
			t.Fatalf("resetting the fake: %v", err)
		}
		resp.Body.Close()
	}
}

func TestStripe(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "stripe", 8080)
	reset(t, base)
	if harness.Breaking() {
		load(t, base, "fixture/break")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "WH_ZONE": whZone})

	config := map[string]any{
		"api_key": "rk_test_e2e", "api_base": base,
		"objects":       []string{"balance_transaction"},
		"data_pipeline": map[string]any{"warehouse": "snowflake", "database": "STRIPE", "schema": "STRIPE", "zone": whZone},
		"zone":          zone, "tags": []string{"e2e"},
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-stripe"), "stripe", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	requireAllMatched(t, base)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the API unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	t.Run("Tools", func(t *testing.T) { testTools(t, config) })

	// Removal: Stripe stops returning the billing meter, so its asset and its edge go.
	load(t, base, "fixture/remove")
	gone := "mrn://asset/meter/stripe@" + zone + "/meter_123"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after the meter disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-stripe")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/stripe")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Output    json.RawMessage `json:"output"`
		After     json.RawMessage `json:"after"`
		Untrusted bool            `json:"untrusted"`
		Undo      *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request})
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

// testTools reads the balance totals from stripe-mock, refuses an archive outside tools.products, and archives the T-shirt product on its planned precondition, refusing a stale one. stripe-mock is stateless: it reflects the active value it is sent and always returns the product as active, so the archive's re-read before the write sees the planned state.
func testTools(t *testing.T, base map[string]any) {
	binary := buildPlugin(t)
	config := map[string]any{}
	for k, v := range base {
		config[k] = v
	}

	denied := call(t, binary, config, "execute", toolRequest("get_balance_summary", nil, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("get_balance_summary without tools.read_balance answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	archive := map[string]any{"product_id": product, "active": false}
	outside := call(t, binary, config, "plan", toolRequest("set_product_active", archive, ""))
	if outside.Code != "PermissionDenied" {
		t.Errorf("set_product_active outside tools.products answered %q (%s), want PermissionDenied", outside.Code, outside.Error)
	}

	config["tools"] = map[string]any{"products": []string{product}, "read_balance": true}
	balance := call(t, binary, config, "execute", toolRequest("get_balance_summary", nil, ""))
	if balance.Error != "" {
		t.Fatalf("get_balance_summary: %s", balance.Error)
	}
	if !balance.Result.Untrusted {
		t.Errorf("get_balance_summary output is not marked untrusted")
	}
	jsonEq(t, "get_balance_summary output", balance.Result.Output, `{"livemode":false,"available":[{"currency":"usd","amount":0}],"pending":[{"currency":"usd","amount":0}],"unit":"smallest currency unit, such as cents"}`)

	plan := call(t, binary, config, "plan", toolRequest("set_product_active", archive, ""))
	if plan.Error != "" {
		t.Fatalf("planning set_product_active: %s", plan.Error)
	}
	jsonEq(t, "plan before", plan.Plan.Before, `{"active":true}`)
	jsonEq(t, "plan after", plan.Plan.After, `{"active":false}`)

	stale := call(t, binary, config, "execute", toolRequest("set_product_active", archive, "v1:stale"))
	if stale.Code != "FailedPrecondition" {
		t.Errorf("a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, binary, config, "execute", toolRequest("set_product_active", archive, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing set_product_active: %s", done.Error)
	}
	jsonEq(t, "result after", done.Result.After, `{"active":false}`)
	if done.Result.Undo == nil || done.Result.Undo.Tool != "set_product_active" || done.Result.Undo.Params["active"] != true {
		t.Errorf("undo %+v, want set_product_active with active true", done.Result.Undo)
	}
}
