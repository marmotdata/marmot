//go:build e2e

// Package azureblob tests the azureblob plugin against Azurite: it seeds containers, container metadata, a lease and blobs through the Blob REST API from fixture/seed.json, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a container removes its asset.
package azureblob

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// account and key are Azurite's published development account, documented at https://learn.microsoft.com/azure/storage/common/storage-use-azurite; they work only against the emulator.
const (
	account = "devstoreaccount1"
	key     = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-azureblob")

var fx = harness.NewFixture("azureblob")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply sends each request in a fixture file to Azurite, signed with the development account's shared key, and fails on any non-2xx answer.
func apply(t *testing.T, base, file string) {
	t.Helper()
	var reqs []struct {
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers"`
		Text    string            `json:"text"`
	}
	if err := json.Unmarshal(fx.File(t, file), &reqs); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	for _, r := range reqs {
		req, err := http.NewRequest(r.Method, base+"/"+account+r.Path, strings.NewReader(r.Text))
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		req.ContentLength = int64(len(r.Text))
		req.Header.Set("x-ms-date", time.Now().UTC().Format(http.TimeFormat))
		req.Header.Set("x-ms-version", "2021-08-06")
		for k, v := range r.Headers {
			req.Header.Set(k, v)
		}
		signSharedKey(t, req)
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

// signSharedKey adds the Shared Key authorisation header the Blob service requires, as described at https://learn.microsoft.com/rest/api/storageservices/authorize-with-shared-key.
func signSharedKey(t *testing.T, req *http.Request) {
	t.Helper()
	var msHeaders []string
	for k := range req.Header {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-ms-") {
			msHeaders = append(msHeaders, lk)
		}
	}
	sort.Strings(msHeaders)
	var canonical strings.Builder
	for _, k := range msHeaders {
		canonical.WriteString(k + ":" + strings.TrimSpace(req.Header.Get(k)) + "\n")
	}
	resource := "/" + account + req.URL.EscapedPath()
	query := req.URL.Query()
	var keys []string
	for k := range query {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := query[k]
		sort.Strings(v)
		resource += "\n" + strings.ToLower(k) + ":" + strings.Join(v, ",")
	}
	length := ""
	if req.ContentLength > 0 {
		length = fmt.Sprint(req.ContentLength)
	}
	toSign := strings.Join([]string{req.Method, "", "", length, "", req.Header.Get("Content-Type"), "", "", "", "", "", ""}, "\n") + "\n" + canonical.String() + resource
	secret, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		t.Fatalf("decoding the Azurite key: %v", err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(toSign))
	req.Header.Set("Authorization", "SharedKey "+account+":"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
}

func TestAzureBlob(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "azurite", 10000)
	apply(t, base, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, base, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-azureblob"), "azureblob", map[string]any{
		"account_name": account, "account_key": key, "endpoint": base + "/" + account + "/",
		"include_metadata": true, "include_blob_count": true, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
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

	// Removal: delete a container; its asset goes.
	apply(t, base, "fixture/remove.json")
	gone := "mrn://asset/container/azureblob@" + zone + "/public"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a container deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
