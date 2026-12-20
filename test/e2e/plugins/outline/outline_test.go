//go:build e2e

// Package outline tests the outline plugin against a real Outline seeded through its API: an Engineering collection with a runbook and a page nested under it that links to it, plus a draft; an Operations collection with an on-call page that links to the nested page by its absolute address and an archived page; a private collection the plugin's key cannot see; and a group. The plugin signs in as a member with a read-scoped API key, as its README advises.
package outline

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-outline")

var fx = harness.NewFixture("outline")

const (
	adminKey  = "ol_api_e2eadminkey000000000000000000000000000"
	readerKey = "ol_api_e2ereaderkey00000000000000000000000000"
	// siteURL is the URL compose.yml gives Outline, which it reports as the workspace's address.
	siteURL = "http://outline.e2e.test:3000"

	docRunbooks = "0e5c3a8e-1111-4c1a-9a00-00000000d001"
	docOrders   = "0e5c3a8e-1111-4c1a-9a00-00000000d002"
	docDraft    = "0e5c3a8e-1111-4c1a-9a00-00000000d003"
	docOnCall   = "0e5c3a8e-1111-4c1a-9a00-00000000d004"
	docArchived = "0e5c3a8e-1111-4c1a-9a00-00000000d005"
	docPrivate  = "0e5c3a8e-1111-4c1a-9a00-00000000d006"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// api calls an Outline RPC method with the admin's key and returns the reply's data.
func api(t *testing.T, base, method string, body map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/api/"+method, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s: %d %s", method, resp.StatusCode, out)
	}
	var reply struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		t.Fatalf("%s: decoding %s: %v", method, out, err)
	}
	return reply.Data
}

// seeded holds the IDs Outline chose for what the test created.
type seeded struct {
	engineering, operations, group string
}

func seed(t *testing.T, base string) seeded {
	t.Helper()
	fx.Exec(t, "postgres", fx.File(t, "fixture/seed.sql"), "psql", "-q", "-U", "outline", "-d", "outline", "-v", "ON_ERROR_STOP=1")

	var s seeded
	s.engineering = api(t, base, "collections.create", map[string]any{"name": "Engineering", "description": "How we build things", "icon": "code", "permission": "read"})["id"].(string)
	s.operations = api(t, base, "collections.create", map[string]any{"name": "Operations", "permission": "read_write"})["id"].(string)
	private := api(t, base, "collections.create", map[string]any{"name": "Leadership"})["id"].(string)
	s.group = api(t, base, "groups.create", map[string]any{"name": "Data team", "description": "Owns the warehouse"})["id"].(string)

	create := func(id, title, text, collection, parent string, publish bool) map[string]any {
		body := map[string]any{"id": id, "title": title, "text": text, "collectionId": collection, "publish": publish}
		if parent != "" {
			body["parentDocumentId"] = parent
		}
		return api(t, base, "documents.create", body)
	}
	runbooks := create(docRunbooks, "Runbooks", "Top runbooks for the data platform.", s.engineering, "", true)
	orders := create(docOrders, "Orders pipeline", "Loads orders nightly. Depends on the [Runbooks]("+runbooks["path"].(string)+") page.", s.engineering, docRunbooks, true)
	create(docDraft, "Scratch", "Not ready yet.", s.engineering, "", false)
	create(docOnCall, "On-call", "Escalate per the [Orders pipeline]("+siteURL+orders["path"].(string)+") page, or check [the vendor](https://status.example.com).", s.operations, "", true)
	create(docArchived, "Old process", "Superseded.", s.operations, "", true)
	api(t, base, "documents.archive", map[string]any{"id": docArchived})
	create(docPrivate, "Board notes", "Confidential.", private, "", true)
	return s
}

func TestOutline(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "outline", 3000)
	s := seed(t, base)
	if harness.Breaking() {
		// Break: archiving the runbook archives Orders pipeline under it too, so both assets go with their edges.
		api(t, base, "documents.archive", map[string]any{"id": docRunbooks})
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{
		"ZONE": zone, "ENGINEERING": s.engineering, "OPERATIONS": s.operations, "GROUP": s.group,
	})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-outline"), "outline", map[string]any{
		"url": base, "api_key": readerKey, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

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

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Outline unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: moving On-call to the trash removes its asset with its edges.
	api(t, base, "documents.delete", map[string]any{"id": docOnCall})
	gone := []string{"mrn://asset/document/outline@" + zone + "/" + docOnCall}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a document deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
