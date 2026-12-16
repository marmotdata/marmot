//go:build e2e

// Package superset tests the superset plugin against a real Superset seeded through its REST API from fixture/content.json, with a PostgreSQL warehouse behind its datasets.
package superset

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-superset")

var fx = harness.NewFixture("superset")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

type api struct {
	t     *testing.T
	base  string
	token string
}

func (a *api) call(method, path string, body, out any) {
	a.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.base+path, reader)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		a.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			a.t.Fatalf("%s %s: decoding %s: %v", method, path, raw, err)
		}
	}
}

type content struct {
	Database map[string]any `json:"database"`
	Datasets []struct {
		Key         string `json:"key"`
		Schema      string `json:"schema"`
		TableName   string `json:"table_name"`
		SQL         string `json:"sql"`
		Description string `json:"description"`
	} `json:"datasets"`
	Dashboards []struct {
		Key            string `json:"key"`
		DashboardTitle string `json:"dashboard_title"`
		Slug           string `json:"slug"`
		Published      bool   `json:"published"`
	} `json:"dashboards"`
	Charts []struct {
		Key         string   `json:"key"`
		SliceName   string   `json:"slice_name"`
		VizType     string   `json:"viz_type"`
		Dataset     string   `json:"dataset"`
		Dashboards  []string `json:"dashboards"`
		Description string   `json:"description"`
	} `json:"charts"`
}

type created struct {
	ID int `json:"id"`
}

// adminID is the user superset fab create-admin makes first; everything seeded is owned by it.
const adminID = 1

func seed(t *testing.T, a *api) map[string]string {
	t.Helper()
	var login struct {
		AccessToken string `json:"access_token"`
	}
	a.call(http.MethodPost, "/api/v1/security/login", map[string]any{"username": "admin", "password": "admin", "provider": "db", "refresh": false}, &login)
	a.token = login.AccessToken

	var c content
	if err := json.Unmarshal(fx.File(t, "fixture/content.json"), &c); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int{}
	var db created
	a.call(http.MethodPost, "/api/v1/database/", c.Database, &db)
	ids["database"] = db.ID

	for _, ds := range c.Datasets {
		body := map[string]any{"database": db.ID, "schema": ds.Schema, "table_name": ds.TableName, "owners": []int{adminID}}
		if ds.SQL != "" {
			body["sql"] = ds.SQL
		}
		var out created
		a.call(http.MethodPost, "/api/v1/dataset/", body, &out)
		ids[ds.Key] = out.ID
		if ds.Description != "" {
			a.call(http.MethodPut, "/api/v1/dataset/"+strconv.Itoa(out.ID), map[string]any{"description": ds.Description}, nil)
		}
	}
	for _, d := range c.Dashboards {
		body := map[string]any{"dashboard_title": d.DashboardTitle, "published": d.Published, "owners": []int{adminID}}
		if d.Slug != "" {
			body["slug"] = d.Slug
		}
		var out created
		a.call(http.MethodPost, "/api/v1/dashboard/", body, &out)
		ids[d.Key] = out.ID
	}
	for _, ch := range c.Charts {
		dashboards := []int{}
		for _, key := range ch.Dashboards {
			dashboards = append(dashboards, ids[key])
		}
		body := map[string]any{
			"slice_name": ch.SliceName, "viz_type": ch.VizType, "datasource_id": ids[ch.Dataset], "datasource_type": "table",
			"dashboards": dashboards, "owners": []int{adminID}, "params": "{}",
		}
		if ch.Description != "" {
			body["description"] = ch.Description
		}
		var out created
		a.call(http.MethodPost, "/api/v1/chart/", body, &out)
		ids[ch.Key] = out.ID
	}

	vars := map[string]string{}
	for k, v := range ids {
		vars["ID_"+k] = strconv.Itoa(v)
	}
	return vars
}

func TestSuperset(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "superset", 8088)
	a := &api{t: t, base: base}
	vars := seed(t, a)
	if harness.Breaking() {
		// Break: the Sales dashboard goes back to draft.
		a.call(http.MethodPut, "/api/v1/dashboard/"+vars["ID_sales"], map[string]any{"published": false}, nil)
	}
	vars["URL"] = base
	vars["ZONE"] = zone
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-superset"), "superset", map[string]any{
		"host": base, "username": "admin", "password": "admin", "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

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

	// Removal: deleting the Orphan pie chart removes its asset and its edge.
	a.call(http.MethodDelete, "/api/v1/chart/"+vars["ID_orphan_pie"], nil, nil)
	gone := "mrn://asset/chart/superset@" + zone + "/orphan-pie"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a chart deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
