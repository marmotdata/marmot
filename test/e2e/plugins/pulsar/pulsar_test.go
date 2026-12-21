//go:build e2e

// Package pulsar tests the pulsar plugin: it starts Pulsar standalone with its functions worker, seeds a tenant, namespaces, topics with schemas and subscriptions and a function over the admin REST API, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, that an unreachable cluster leaves the catalog alone and that deleting the function removes it, its edges and its subscription.
package pulsar

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-pulsar")

var fx = harness.NewFixture("pulsar")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// admin calls the admin REST API and returns the status and body.
func admin(t *testing.T, base, method, path, contentType string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building %s %s: %v", method, path, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// adminSetup calls the admin REST API for a fixture change, retrying for up to 60s while Pulsar answers 503, as it does until the functions worker has elected its leader; that waits on the fixture, never on an assertion.
func adminSetup(t *testing.T, base, method, path, contentType string, body []byte) (int, []byte) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		status, raw := admin(t, base, method, path, contentType, body)
		if status != http.StatusServiceUnavailable || time.Now().After(deadline) {
			return status, raw
		}
		time.Sleep(2 * time.Second)
	}
}

// apply runs the admin calls in a fixture file in order.
func apply(t *testing.T, base, file string) {
	t.Helper()
	var calls []struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(fx.File(t, file), &calls); err != nil {
		t.Fatalf("reading %s: %v", file, err)
	}
	for _, call := range calls {
		status, body := adminSetup(t, base, call.Method, call.Path, "application/json", call.Body)
		if status >= 300 {
			t.Fatalf("%s %s: status %d: %s", call.Method, call.Path, status, body)
		}
	}
}

// createFunction registers fixture/function.json with the example jar the image ships, which start.sh makes the functions directory.
func createFunction(t *testing.T, base string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="functionConfig"`)
	h.Set("Content-Type", "application/json")
	part, err := w.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(fx.File(t, "fixture/function.json")); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("url", "file:///pulsar/examples/api-examples.jar"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	status, body := adminSetup(t, base, http.MethodPost, "/admin/v3/functions/shop/orders/enrich", w.FormDataContentType(), buf.Bytes())
	if status >= 300 {
		t.Fatalf("creating function enrich: status %d: %s", status, body)
	}
}

// waitFunction waits until the function's one instance runs and its subscription on raw exists, so the first run sees a settled fixture. It waits on the fixture, never on an assertion.
func waitFunction(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	last := ""
	for time.Now().Before(deadline) {
		_, body := admin(t, base, http.MethodGet, "/admin/v3/functions/shop/orders/enrich/status", "", nil)
		last = string(body)
		var st struct {
			NumRunning int `json:"numRunning"`
		}
		_, subsBody := admin(t, base, http.MethodGet, "/admin/v2/persistent/shop/orders/raw/subscriptions", "", nil)
		var subs []string
		if json.Unmarshal(body, &st) == nil && st.NumRunning == 1 && json.Unmarshal(subsBody, &subs) == nil && slices.Contains(subs, "shop/orders/enrich") {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("function enrich not running with its subscription within 3m: %s", last)
}

func TestPulsar(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "pulsar", 8080)
	apply(t, base, "fixture/seed.json")
	createFunction(t, base)
	if harness.Breaking() {
		apply(t, base, "fixture/break.json")
	}
	waitFunction(t, base)

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-pulsar"), "pulsar", map[string]any{
		"admin_url": base,
		"tenants":   []string{"shop"},
		"zone":      zone,
		"tags":      []string{"e2e"},
	})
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

	// Source down: with the admin API unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the function; its asset and edges go, and Pulsar removes its subscription on raw, which the topic no longer lists.
	if status, body := adminSetup(t, base, http.MethodDelete, "/admin/v3/functions/shop/orders/enrich", "", nil); status >= 300 {
		t.Fatalf("deleting function: status %d: %s", status, body)
	}
	waitNoSubscription(t, base)
	fn := "mrn://asset/function/pulsar@" + zone + "/shop.orders.enrich"
	after := want.Without(fn)
	raw := "mrn://asset/topic/pulsar@" + zone + "/shop.orders.raw"
	found := false
	for i := range after.Assets {
		if after.Assets[i].MRN == raw {
			md := map[string]any{}
			for k, v := range after.Assets[i].Metadata {
				md[k] = v
			}
			md["subscriptions"] = []any{}
			after.Assets[i].Metadata = md
			found = true
		}
	}
	if !found {
		t.Fatalf("expected.json has no %s", raw)
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting the function deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, after, fn)
}

// waitNoSubscription waits until Pulsar has removed the deleted function's subscription on raw.
func waitNoSubscription(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	last := ""
	for time.Now().Before(deadline) {
		_, body := admin(t, base, http.MethodGet, "/admin/v2/persistent/shop/orders/raw/subscriptions", "", nil)
		last = string(body)
		var subs []string
		if json.Unmarshal(body, &subs) == nil && len(subs) == 0 {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("the function's subscription on raw was not removed within 1m: %s", last)
}
