//go:build e2e

// Package redash tests the redash plugin against a real Redash 8 seeded through its REST API from fixture/content.json: a PostgreSQL data source, saved queries with visualisations, and dashboards with widgets.
package redash

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-redash")

var fx = harness.NewFixture("redash")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

type api struct {
	t    *testing.T
	base string
	key  string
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
	req.Header.Set("Authorization", "Key "+a.key)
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
	DataSource map[string]any `json:"data_source"`
	Queries    []struct {
		Key            string         `json:"key"`
		Name           string         `json:"name"`
		Description    string         `json:"description"`
		Query          string         `json:"query"`
		Published      bool           `json:"published"`
		Archived       bool           `json:"archived"`
		Tags           []string       `json:"tags"`
		Schedule       map[string]any `json:"schedule"`
		Options        map[string]any `json:"options"`
		Visualizations []struct {
			Key     string         `json:"key"`
			Type    string         `json:"type"`
			Name    string         `json:"name"`
			Options map[string]any `json:"options"`
		} `json:"visualizations"`
	} `json:"queries"`
	Dashboards []struct {
		Key       string   `json:"key"`
		Name      string   `json:"name"`
		Published bool     `json:"published"`
		Tags      []string `json:"tags"`
		Widgets   []struct {
			Visualization string `json:"visualization"`
			Text          string `json:"text"`
		} `json:"widgets"`
	} `json:"dashboards"`
}

type created struct {
	ID   int    `json:"id"`
	Slug string `json:"slug"`
}

// seed creates the fixture and returns the ids Redash assigned, keyed by placeholder name, and each dashboard's slug.
func seed(t *testing.T, a *api) (map[string]string, map[string]string) {
	t.Helper()
	var c content
	if err := json.Unmarshal(fx.File(t, "fixture/content.json"), &c); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int{}
	var ds created
	a.call(http.MethodPost, "/api/data_sources", c.DataSource, &ds)
	ids["ds"] = ds.ID

	for _, q := range c.Queries {
		body := map[string]any{"name": q.Name, "query": q.Query, "data_source_id": ds.ID}
		if q.Description != "" {
			body["description"] = q.Description
		}
		if q.Schedule != nil {
			body["schedule"] = q.Schedule
		}
		if q.Options != nil {
			body["options"] = q.Options
		}
		var out struct {
			ID             int `json:"id"`
			Visualizations []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"visualizations"`
		}
		a.call(http.MethodPost, "/api/queries", body, &out)
		ids[q.Key] = out.ID
		// Redash gives every new query a default visualisation; it is addressed as <query key>:<name>.
		for _, v := range out.Visualizations {
			ids[q.Key+":"+v.Name] = v.ID
		}
		update := map[string]any{"is_draft": !q.Published}
		if len(q.Tags) > 0 {
			update["tags"] = q.Tags
		}
		a.call(http.MethodPost, "/api/queries/"+strconv.Itoa(out.ID), update, nil)
		for _, v := range q.Visualizations {
			var vis created
			a.call(http.MethodPost, "/api/visualizations", map[string]any{"query_id": out.ID, "type": v.Type, "name": v.Name, "options": v.Options}, &vis)
			ids[v.Key] = vis.ID
		}
		if q.Archived {
			a.call(http.MethodDelete, "/api/queries/"+strconv.Itoa(out.ID), nil, nil)
		}
	}

	slugs := map[string]string{}
	for _, d := range c.Dashboards {
		var out created
		a.call(http.MethodPost, "/api/dashboards", map[string]any{"name": d.Name}, &out)
		ids[d.Key] = out.ID
		slugs[d.Key] = out.Slug
		for _, w := range d.Widgets {
			body := map[string]any{"dashboard_id": out.ID, "width": 1, "options": map[string]any{}, "text": w.Text, "visualization_id": nil}
			if w.Visualization != "" {
				id, ok := ids[w.Visualization]
				if !ok {
					t.Fatalf("fixture names unknown visualisation %s", w.Visualization)
				}
				body["visualization_id"] = id
			}
			var widget created
			a.call(http.MethodPost, "/api/widgets", body, &widget)
			if w.Visualization != "" {
				ids["w_"+w.Visualization] = widget.ID
			}
		}
		update := map[string]any{"is_draft": !d.Published}
		if len(d.Tags) > 0 {
			update["tags"] = d.Tags
		}
		a.call(http.MethodPost, "/api/dashboards/"+strconv.Itoa(out.ID), update, nil)
	}

	vars := map[string]string{}
	for k, v := range ids {
		vars["ID_"+k] = strconv.Itoa(v)
	}
	return vars, slugs
}

func TestRedash(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	key := strings.TrimSpace(fx.Exec(t, "postgres", nil, "psql", "-U", "redash", "-d", "redash", "-tAc", "SELECT api_key FROM users WHERE email = 'admin@example.com'"))
	base := "http://127.0.0.1:" + fx.Port(t, "redash", 5000)
	a := &api{t: t, base: base, key: key}
	vars, slugs := seed(t, a)
	if harness.Breaking() {
		// Break: Customer lookup is published.
		a.call(http.MethodPost, "/api/queries/"+vars["ID_customer_lookup"], map[string]any{"is_draft": false}, nil)
	}
	vars["URL"] = base
	vars["ZONE"] = zone
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-redash"), "redash", map[string]any{"host": base, "api_key": key, "zone": zone})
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

	// Removal: archiving Empty draft hides it from discovery, so its asset goes.
	a.call(http.MethodDelete, "/api/dashboards/"+slugs["empty_draft"], nil, nil)
	gone := "mrn://asset/dashboard/redash@" + zone + "/empty-draft"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after archiving a dashboard deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
