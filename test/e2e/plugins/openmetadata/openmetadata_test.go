//go:build e2e

// Package openmetadata tests the openmetadata plugin against a real OpenMetadata server seeded through its REST API from fixture/content.json: a Postgres database service with a database, two tables, column lineage between them, a classification tag and two related glossary terms.
package openmetadata

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone = harness.UniqueName("e2e-om")
	// service names the OpenMetadata service; it is unique to the run because the glossary and service names are global in OpenMetadata.
	service = strings.ReplaceAll(harness.UniqueName("e2e_om"), "-", "_")
)

var fx = harness.NewFixture("openmetadata")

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

func (a *api) call(method, path, contentType string, body, out any) {
	a.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.base+"/api"+path, reader)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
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
			a.t.Fatalf("%s %s: decoding: %v", method, path, err)
		}
	}
}

func (a *api) json(method, path string, body, out any) {
	a.t.Helper()
	a.call(method, path, "application/json", body, out)
}

type content struct {
	Service  map[string]any `json:"service"`
	Database struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"database"`
	Schema struct {
		Name string `json:"name"`
	} `json:"schema"`
	Tables []struct {
		Key         string           `json:"key"`
		Name        string           `json:"name"`
		TableType   string           `json:"tableType"`
		Description string           `json:"description"`
		Tags        []map[string]any `json:"tags"`
		Columns     []map[string]any `json:"columns"`
	} `json:"tables"`
	Glossary struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Terms       []struct {
			Name         string   `json:"name"`
			Description  string   `json:"description"`
			RelatedTerms []string `json:"relatedTerms"`
		} `json:"terms"`
	} `json:"glossary"`
	Lineage []struct {
		From    string `json:"from"`
		To      string `json:"to"`
		Columns []struct {
			From     []string `json:"from"`
			To       string   `json:"to"`
			Function string   `json:"function"`
		} `json:"columns"`
	} `json:"lineage"`
}

type entity struct {
	ID                 string `json:"id"`
	FullyQualifiedName string `json:"fullyQualifiedName"`
}

// seed signs in as OpenMetadata's default admin and creates the fixture; it returns the ids the expectation needs.
func seed(t *testing.T, a *api) map[string]string {
	t.Helper()
	var login struct {
		AccessToken string `json:"accessToken"`
	}
	a.json(http.MethodPost, "/v1/users/login", map[string]any{"email": "admin@open-metadata.org", "password": base64.StdEncoding.EncodeToString([]byte("admin"))}, &login)
	a.token = login.AccessToken

	var c content
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(fx.File(t, "fixture/content.json")), "${SVC}", service)), &c); err != nil {
		t.Fatal(err)
	}
	var svc, glossary, db, schema entity
	a.json(http.MethodPost, "/v1/services/databaseServices", c.Service, &svc)
	a.json(http.MethodPost, "/v1/glossaries", map[string]any{"name": c.Glossary.Name, "description": c.Glossary.Description}, &glossary)
	for _, term := range c.Glossary.Terms {
		body := map[string]any{"glossary": glossary.FullyQualifiedName, "name": term.Name, "description": term.Description}
		if len(term.RelatedTerms) > 0 {
			body["relatedTerms"] = term.RelatedTerms
		}
		a.json(http.MethodPost, "/v1/glossaryTerms", body, nil)
	}
	a.json(http.MethodPost, "/v1/databases", map[string]any{"name": c.Database.Name, "description": c.Database.Description, "service": svc.FullyQualifiedName}, &db)
	a.json(http.MethodPost, "/v1/databaseSchemas", map[string]any{"name": c.Schema.Name, "database": db.FullyQualifiedName}, &schema)
	ids := map[string]string{"DB": db.ID}
	tables := map[string]entity{}
	for _, tb := range c.Tables {
		body := map[string]any{"name": tb.Name, "tableType": tb.TableType, "databaseSchema": schema.FullyQualifiedName, "columns": tb.Columns, "tags": tb.Tags}
		if tb.Description != "" {
			body["description"] = tb.Description
		}
		var out entity
		a.json(http.MethodPost, "/v1/tables", body, &out)
		tables[tb.Key] = out
		ids["T_"+tb.Key] = out.ID
	}
	for _, l := range c.Lineage {
		from, to := tables[l.From], tables[l.To]
		var columns []map[string]any
		for _, col := range l.Columns {
			var fromCols []string
			for _, f := range col.From {
				fromCols = append(fromCols, from.FullyQualifiedName+"."+f)
			}
			entry := map[string]any{"fromColumns": fromCols, "toColumn": to.FullyQualifiedName + "." + col.To}
			if col.Function != "" {
				entry["function"] = col.Function
			}
			columns = append(columns, entry)
		}
		a.json(http.MethodPut, "/v1/lineage", map[string]any{"edge": map[string]any{
			"fromEntity":     map[string]any{"id": from.ID, "type": "table"},
			"toEntity":       map[string]any{"id": to.ID, "type": "table"},
			"lineageDetails": map[string]any{"columnsLineage": columns},
		}}, nil)
	}
	return ids
}

func TestOpenMetadata(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "server", 8585)
	a := &api{t: t, base: base}
	ids := seed(t, a)
	if harness.Breaking() {
		// Break: orders gets a different description.
		a.call(http.MethodPatch, "/v1/tables/"+ids["T_orders"], "application/json-patch+json", []map[string]any{{"op": "replace", "path": "/description", "value": "Some orders"}}, nil)
	}
	ids["ZONE"] = zone
	ids["SVC"] = service
	want := harness.LoadExpected(t, fx.Path("expected.json"), ids)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-openmetadata"), "openmetadata", map[string]any{
		"host": base, "jwt_token": a.token, "services": []string{service}, "service_map": map[string]string{service: zone},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 5*time.Minute)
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
	assertRelated(t, c)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 5*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: soft-deleting order_summary hides it (include_deleted defaults to false), so its asset and edges go.
	a.json(http.MethodDelete, "/v1/tables/"+ids["T_order_summary"], nil, nil)
	gone := "mrn://asset/view/postgresql@" + zone + "/omshop.public.order_summary"
	third := c.RunPipeline(t, p.ID, 5*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// assertRelated checks that the two glossary terms related in OpenMetadata are linked in Marmot from both sides (glossary.go relatedNames, imported as RelatedTerms). Term names carry the per-run glossary name, so they are this run's terms.
func assertRelated(t *testing.T, c *harness.Client) {
	t.Helper()
	revenue, income := "Business"+service+".Revenue", "Business"+service+".Income"
	ids := termIDs(t, c, revenue, income)
	for _, pair := range [][2]string{{revenue, income}, {income, revenue}} {
		id, ok := ids[pair[0]]
		if !ok {
			t.Errorf("glossary term %q is missing", pair[0])
			continue
		}
		var out struct {
			RelatedTerms []struct {
				Name string `json:"name"`
			} `json:"related_terms"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/glossary/related/"+id, nil, http.StatusOK, &out)
		var names []string
		for _, r := range out.RelatedTerms {
			names = append(names, r.Name)
		}
		if !slices.Contains(names, pair[1]) {
			t.Errorf("glossary term %q is related to %q, want %q among them", pair[0], names, pair[1])
		}
	}
}

// termIDs finds the ids of glossary terms by name.
func termIDs(t *testing.T, c *harness.Client, names ...string) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for offset := 0; ; offset += 100 {
		var page struct {
			Terms []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"terms"`
			Total int `json:"total"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/glossary/list"+harness.Q("limit", "100", "offset", strconv.Itoa(offset)), nil, http.StatusOK, &page)
		for _, tm := range page.Terms {
			if slices.Contains(names, tm.Name) {
				ids[tm.Name] = tm.ID
			}
		}
		if len(page.Terms) == 0 || offset+len(page.Terms) >= page.Total {
			return ids
		}
	}
}
