//go:build e2e

// Package metabase tests the metabase plugin against a real Metabase, set up through its setup-token flow and seeded through the REST API from fixture/content.json on top of the bundled Sample Database.
package metabase

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-metabase")

var fx = harness.NewFixture("metabase")

const (
	adminEmail    = "admin@example.com"
	adminPassword = "Marmot-e2e-1"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

type mb struct {
	t       *testing.T
	base    string
	session string
}

// call sends a request to Metabase's API and decodes the reply into out when it is not nil.
func (m *mb) call(method, path string, body any, out any) {
	m.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			m.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, m.base+"/api"+path, reader)
	if err != nil {
		m.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if m.session != "" {
		req.Header.Set("X-Metabase-Session", m.session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		m.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			m.t.Fatalf("%s %s: decoding %s: %v", method, path, raw, err)
		}
	}
}

type content struct {
	Collections []struct {
		Key, Name, Parent string
	} `json:"collections"`
	Cards []struct {
		Key          string         `json:"key"`
		Name         string         `json:"name"`
		Collection   string         `json:"collection"`
		Type         string         `json:"type"`
		Display      string         `json:"display"`
		Description  string         `json:"description"`
		Archived     bool           `json:"archived"`
		DatasetQuery map[string]any `json:"dataset_query"`
	} `json:"cards"`
	Dashboards []struct {
		Key         string   `json:"key"`
		Name        string   `json:"name"`
		Collection  string   `json:"collection"`
		Description string   `json:"description"`
		Cards       []string `json:"cards"`
		Text        string   `json:"text"`
		Archived    bool     `json:"archived"`
	} `json:"dashboards"`
}

type idOnly struct {
	ID int `json:"id"`
}

// seed sets Metabase up, adds the Sample Database and creates the fixture's collections, cards and dashboards. It returns the ids the expectation needs, keyed by placeholder name.
func seed(t *testing.T, base string) (map[string]string, *mb) {
	t.Helper()
	m := &mb{t: t, base: base}

	var props struct {
		SetupToken string `json:"setup-token"`
	}
	m.call(http.MethodGet, "/session/properties", nil, &props)
	m.call(http.MethodPost, "/setup", map[string]any{
		"token": props.SetupToken,
		"user":  map[string]any{"email": adminEmail, "password": adminPassword, "first_name": "E2E", "last_name": "Admin", "site_name": "e2e"},
		"prefs": map[string]any{"site_name": "e2e", "allow_tracking": false},
	}, nil)
	var session struct {
		ID string `json:"id"`
	}
	m.call(http.MethodPost, "/session", map[string]any{"username": adminEmail, "password": adminPassword}, &session)
	m.session = session.ID

	var db idOnly
	m.call(http.MethodPost, "/database/sample_database", nil, &db)
	var meta struct {
		Tables []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"tables"`
	}
	// The sample database's tables appear once its first sync finishes.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		m.call(http.MethodGet, "/database/"+strconv.Itoa(db.ID)+"/metadata", nil, &meta)
		if len(meta.Tables) > 0 {
			break
		}
		// P2-28: a sync that never finishes is a broken fixture, not an empty table map.
		if time.Now().After(deadline) {
			t.Fatalf("the sample database (id %d) has no tables 2m after it was added: its first sync did not finish", db.ID)
		}
		time.Sleep(time.Second)
	}
	vars := map[string]string{"DB_ID": strconv.Itoa(db.ID)}
	tables := map[string]int{}
	for _, tb := range meta.Tables {
		tables[tb.Name] = tb.ID
		vars["TABLE_"+tb.Name] = strconv.Itoa(tb.ID)
	}

	var c content
	if err := json.Unmarshal(fx.File(t, "fixture/content.json"), &c); err != nil {
		t.Fatal(err)
	}
	collections := map[string]int{}
	for _, col := range c.Collections {
		body := map[string]any{"name": col.Name}
		if col.Parent != "" {
			body["parent_id"] = collections[col.Parent]
		}
		var created idOnly
		m.call(http.MethodPost, "/collection", body, &created)
		collections[col.Key] = created.ID
		vars["COLL_"+col.Key] = strconv.Itoa(created.ID)
	}

	cards := map[string]int{}
	// resolve swaps the fixture's db:, table: and card: references for the ids Metabase assigned.
	var resolve func(v any) any
	resolve = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				x[k] = resolve(e)
			}
		case []any:
			for i, e := range x {
				x[i] = resolve(e)
			}
		case string:
			switch {
			case strings.HasPrefix(x, "db:"):
				return db.ID
			case strings.HasPrefix(x, "table:"):
				id, ok := tables[strings.TrimPrefix(x, "table:")]
				if !ok {
					t.Fatalf("fixture names unknown table %s", x)
				}
				return id
			case strings.HasPrefix(x, "card:"):
				id, ok := cards[strings.TrimPrefix(x, "card:")]
				if !ok {
					t.Fatalf("fixture names unknown card %s", x)
				}
				return fmt.Sprintf("card__%d", id)
			}
		}
		return v
	}
	for _, card := range c.Cards {
		body := map[string]any{
			"name": card.Name, "type": card.Type, "display": card.Display,
			"dataset_query": resolve(card.DatasetQuery), "visualization_settings": map[string]any{},
		}
		if card.Description != "" {
			body["description"] = card.Description
		}
		if card.Collection != "" {
			body["collection_id"] = collections[card.Collection]
		}
		var created idOnly
		m.call(http.MethodPost, "/card", body, &created)
		cards[card.Key] = created.ID
		vars["ID_"+card.Key] = strconv.Itoa(created.ID)
		if card.Archived {
			m.call(http.MethodPut, "/card/"+strconv.Itoa(created.ID), map[string]any{"archived": true}, nil)
		}
	}

	for _, d := range c.Dashboards {
		body := map[string]any{"name": d.Name}
		if d.Description != "" {
			body["description"] = d.Description
		}
		if d.Collection != "" {
			body["collection_id"] = collections[d.Collection]
		}
		var created idOnly
		m.call(http.MethodPost, "/dashboard", body, &created)
		vars["ID_"+d.Key] = strconv.Itoa(created.ID)
		var dashcards []map[string]any
		for i, key := range d.Cards {
			dashcards = append(dashcards, map[string]any{"id": -(i + 1), "card_id": cards[key], "row": i * 4, "col": 0, "size_x": 6, "size_y": 4})
		}
		if d.Text != "" {
			dashcards = append(dashcards, map[string]any{
				"id": -(len(d.Cards) + 1), "card_id": nil, "row": len(d.Cards) * 4, "col": 0, "size_x": 6, "size_y": 2,
				"visualization_settings": map[string]any{"virtual_card": map[string]any{"display": "text", "visualization_settings": map[string]any{}, "archived": false, "dataset_query": map[string]any{}}, "text": d.Text},
			})
		}
		update := map[string]any{"dashcards": dashcards}
		if d.Archived {
			update["archived"] = true
		}
		m.call(http.MethodPut, "/dashboard/"+strconv.Itoa(created.ID), update, nil)
	}
	return vars, m
}

func TestMetabase(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "metabase", 3000)
	vars, m := seed(t, base)
	if harness.Breaking() {
		// Break: Order count is shown as a bar chart instead of a line.
		m.call(http.MethodPut, "/card/"+vars["ID_order_count"], map[string]any{"display": "bar"}, nil)
	}
	vars["URL"] = base
	vars["ZONE"] = zone
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-metabase"), "metabase", map[string]any{
		"host": base, "username": adminEmail, "password": adminPassword, "zone": zone,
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

	// Removal: archiving Exec summary hides it from discovery, so its asset and its edge go.
	m.call(http.MethodPut, "/dashboard/"+vars["ID_exec_summary"], map[string]any{"archived": true}, nil)
	gone := "mrn://asset/dashboard/metabase@" + zone + "/exec-summary"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after archiving a dashboard deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
