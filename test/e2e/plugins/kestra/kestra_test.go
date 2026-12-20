//go:build e2e

// Package kestra tests the kestra plugin against a real standalone Kestra server, seeded with the checked-in flows in fixture/flows through the Kestra REST API.
package kestra

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

const (
	user     = "admin@example.com"
	password = "Passw0rd!"
)

var zone = harness.UniqueName("e2e-kestra")

var fx = harness.NewFixture("kestra")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// call sends one authenticated request to Kestra and returns the status and body.
func call(t *testing.T, method, url, contentType string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(user, password)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// seed creates every flow in fixture/flows, or in break mode fixture/break.yml in place of load_orders.yml. A flow left from an earlier run on a kept stack is replaced.
func seed(t *testing.T, api string) {
	t.Helper()
	files, err := filepath.Glob(fx.Path("fixture/flows/*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixture flows: %v", err)
	}
	sort.Strings(files)
	for _, file := range files {
		source := fx.File(t, filepath.Join("fixture/flows", filepath.Base(file)))
		if harness.Breaking() && filepath.Base(file) == "load_orders.yml" {
			source = fx.File(t, "fixture/break.yml")
		}
		ns, id := flowKey(source)
		method, url := http.MethodPost, api+"/flows"
		if code, _ := call(t, http.MethodGet, fmt.Sprintf("%s/flows/%s/%s", api, ns, id), "", nil); code == http.StatusOK {
			method, url = http.MethodPut, fmt.Sprintf("%s/flows/%s/%s", api, ns, id)
		}
		code, body := call(t, method, url, "application/x-yaml", source)
		if code != http.StatusOK {
			t.Fatalf("seeding %s: %d %s", filepath.Base(file), code, body)
		}
	}
}

// flowKey reads a flow's namespace and ID from the top-level keys of its YAML source.
func flowKey(source []byte) (namespace, id string) {
	for _, line := range strings.Split(string(source), "\n") {
		if v, ok := strings.CutPrefix(line, "namespace: "); ok {
			namespace = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(line, "id: "); ok {
			id = strings.TrimSpace(v)
		}
	}
	return namespace, id
}

// remove deletes the flows listed in fixture/remove.json.
func remove(t *testing.T, api string) {
	t.Helper()
	var flows []struct {
		Namespace string `json:"namespace"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(fx.File(t, "fixture/remove.json"), &flows); err != nil {
		t.Fatal(err)
	}
	for _, f := range flows {
		if code, body := call(t, http.MethodDelete, fmt.Sprintf("%s/flows/%s/%s", api, f.Namespace, f.ID), "", nil); code != http.StatusNoContent && code != http.StatusOK {
			t.Fatalf("deleting %s/%s: %d %s", f.Namespace, f.ID, code, body)
		}
	}
}

func TestKestra(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "kestra", 8080)
	api := base + "/api/v1/main"
	seed(t, api)

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "KESTRA_URL": base})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-kestra"), "kestra", map[string]any{"url": base, "username": user, "password": password, "namespaces": []any{"marmot"}, "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters: both are required and checked.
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

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Kestra unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting the only flow of marmot.tmp removes its Pipeline and the Namespace with their edges.
	remove(t, api)
	gone := []string{"mrn://asset/namespace/kestra@" + zone + "/marmot.tmp", `mrn://asset/pipeline/kestra@` + zone + `/"marmot.tmp".cleanup`}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting the cleanup flow deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
