//go:build e2e

// Package gravitino tests the gravitino plugin against a real Apache Gravitino server whose jdbc-postgresql catalog reads a PostgreSQL warehouse the postgresql plugin catalogs first in the same zone. The test seeds Gravitino over its REST API (fixture/seed.json), so the warehouse's tables must land on the postgresql plugin's assets with Gravitino's tags, owners, policies and domains merged on and no second asset, while Gravitino's own metalake, catalogs, schemas, fileset and model become assets of their own. It then checks that a second run changes nothing, that a run with Gravitino unreachable fails and changes nothing, that the glossary arrived with its hierarchy, related terms and asset links and without the draft term, that a table dropped from the warehouse loses what Gravitino added to it while a model deleted in Gravitino is deleted, and the break step.
package gravitino

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone = harness.UniqueName("e2e-gv")
	// Gravitino names allow letters, digits and underscores only.
	run = strings.ReplaceAll(harness.UniqueName("gv"), "-", "_")
	fx  = harness.NewFixture("gravitino")
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

type restCall struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Media  string          `json:"media"`
	Body   json.RawMessage `json:"body"`
}

// apply makes the REST calls in a fixture file against Gravitino, with ${RUN} as this run's metalake, and fails the test on any answer but code 0.
func apply(t *testing.T, base, file string) {
	t.Helper()
	var calls struct {
		Calls []restCall `json:"calls"`
	}
	if err := json.Unmarshal(fx.File(t, file), &calls); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	for _, call := range calls.Calls {
		gravitino(t, base, call.Method, strings.ReplaceAll(call.Path, "${RUN}", run), call.Media, []byte(strings.ReplaceAll(string(call.Body), "${RUN}", run)))
	}
}

func gravitino(t *testing.T, base, method, path, media string, body []byte) {
	t.Helper()
	req, err := http.NewRequest(method, base+"/api"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	accept := "application/vnd.gravitino.v1+json"
	if media == "v2" {
		accept = "application/vnd.gravitino.v2+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Content-Type", "application/json")
	if media == "v2" {
		req.Header.Set("Content-Type", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	var envelope struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(out, &envelope); err != nil || resp.StatusCode != http.StatusOK || envelope.Code != 0 {
		t.Fatalf("%s %s: HTTP %d code %d %s", method, path, resp.StatusCode, envelope.Code, envelope.Message)
	}
}

// runExpectation is want with only the edges this plugin sends, the ones with a Gravitino asset at an end: AssertCatalog checks every edge touching an expected asset, the postgresql pipeline's included, while the run's own lineage entities are only this plugin's.
func runExpectation(want *harness.Expected) *harness.Expected {
	out := *want
	out.Lineage = nil
	for _, l := range want.Lineage {
		if ours(l.Source) || ours(l.Target) {
			out.Lineage = append(out.Lineage, l)
		}
	}
	return &out
}

func ours(mrn string) bool { return strings.Contains(mrn, "/gravitino/") }

type contribution struct {
	Role       string `json:"role"`
	WriterInfo *struct {
		Source string `json:"source"`
	} `json:"writer_info"`
}

// gravitinoContribution returns what the gravitino pipeline contributed to an asset, or nil.
func gravitinoContribution(t *testing.T, c *harness.Client, mrn string) *contribution {
	t.Helper()
	id := c.Resolve(t, mrn)
	if id == "" {
		t.Fatalf("%s is not in Marmot", mrn)
	}
	var out struct {
		Contributions []contribution `json:"contributions"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/identity/"+id, nil, http.StatusOK, &out)
	for i, ct := range out.Contributions {
		if ct.WriterInfo != nil && ct.WriterInfo.Source == "gravitino" {
			return &out.Contributions[i]
		}
	}
	return nil
}

func TestGravitino(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	pgPort := fx.Port(t, "postgres", 5432)
	base := "http://127.0.0.1:" + fx.Port(t, "gravitino", 8090)

	// The warehouse's own pipeline, in its own zone.
	wh := c.CreatePipeline(t, harness.UniqueName("e2e-gv-warehouse"), "postgresql", map[string]any{
		"host": "127.0.0.1", "port": mustAtoi(t, pgPort), "user": "shop", "password": "shop", "ssl_mode": "disable", "zone": zone,
		"enable_metrics": false, "filter": map[string]any{"exclude": []string{"^postgres$"}},
	})
	t.Cleanup(func() { c.DeletePipeline(t, wh.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, wh.ID, 3*time.Minute))

	apply(t, base, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, base, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "RUN": run, "HOST": "127.0.0.1", "PORT": pgPort})
	runWant := runExpectation(want)

	// Gravitino reaches the warehouse as postgres:5432 inside the compose network, an address the postgresql pipeline never bound, so catalog_zones names the zone.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-gravitino"), "gravitino", map[string]any{
		"host": base, "metalakes": []string{run}, "catalog_zones": map[string]string{"warehouse": zone},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, runWant)
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	// No stand-in: Gravitino's tables merge onto the postgresql plugin's, so nothing exists under the Gravitino fallback name.
	harness.AssertCatalog(t, c, want, "mrn://asset/table/gravitino/"+run+".warehouse.sales.customers", "mrn://asset/table/postgresql/gvshop.sales.customers")

	customers := "mrn://asset/table/postgresql@" + zone + "/gvshop.sales.customers"
	switch ct := gravitinoContribution(t, c, customers); {
	case ct == nil:
		t.Errorf("the customers table has no contribution from the gravitino pipeline")
	case ct.Role != "federated":
		t.Errorf("the gravitino contribution to the customers table has role %q, want federated", ct.Role)
	}
	assertGlossary(t, c, map[string]string{
		"Customer " + run:         "",
		"Active customer " + run:  "Customer " + run,
		"Churned customer " + run: "Customer " + run,
	}, "Prospect "+run, [2]string{"Churned customer " + run, "Active customer " + run}, map[string][]string{
		"Customer " + run:         {customers},
		"Churned customer " + run: {"mrn://asset/model/gravitino/" + run + ".ml.churn.churn_clf"},
	})
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, first, again, runWant)
	harness.AssertCatalog(t, c, want)

	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: a table dropped from the warehouse is no longer listed by Gravitino, so the run withdraws what it added and the table stays, since the postgresql pipeline still describes it; a model deleted from a schema that keeps another is deleted, since nothing else describes it.
	t.Run("Removal", func(t *testing.T) {
		refunds := "mrn://asset/table/postgresql@" + zone + "/gvshop.sales.refunds"
		model := "mrn://asset/model/gravitino/" + run + ".ml.churn.old_clf"
		fx.Exec(t, "postgres", nil, "psql", "-U", "shop", "-d", "gvshop", "-c", "DROP TABLE sales.refunds")
		gravitino(t, base, http.MethodDelete, "/metalakes/"+run+"/catalogs/ml/schemas/churn/models/old_clf", "", nil)

		r := c.RunPipeline(t, p.ID, 3*time.Minute)
		harness.RequireSucceeded(t, r)
		if r.AssetsDeleted != 1 {
			t.Errorf("run after the removals deleted %d assets, want 1", r.AssetsDeleted)
		}
		harness.AssertCatalog(t, c, want.Without(model, refunds), model)
		a := c.AssetByMRN(t, refunds)
		if a == nil {
			t.Fatalf("%s went when Gravitino stopped listing it; the postgresql pipeline still describes it", refunds)
		}
		if v, ok := a.Metadata["gravitino"]; ok {
			t.Errorf("%s still has metadata.gravitino = %v after Gravitino stopped listing it", refunds, v)
		}
		if ct := gravitinoContribution(t, c, refunds); ct != nil {
			t.Errorf("%s still has a contribution from the gravitino pipeline", refunds)
		}
		if t.Failed() {
			return
		}

		// Emptied: churn_clf is now the only model of its schema. Gravitino leaves out what a user may not see without an error, so an empty schema may be one the user lost the right to, and Marmot keeps the model and says so.
		gravitino(t, base, http.MethodDelete, "/metalakes/"+run+"/catalogs/ml/schemas/churn/models/churn_clf", "", nil)
		last := c.RunPipeline(t, p.ID, 3*time.Minute)
		harness.RequireSucceeded(t, last)
		harness.AssertEmptiedKept(t, last)
		harness.AssertCatalog(t, c, want.Without(model, refunds), model)
	})
}

type term struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	ParentID *string `json:"parent_term_id"`
}

// assertGlossary checks that the run's terms arrived under their parents and the draft did not, that a pair of terms is related both ways, and that terms are linked to exactly the given assets.
func assertGlossary(t *testing.T, c *harness.Client, parents map[string]string, draft string, related [2]string, links map[string][]string) {
	t.Helper()
	byName, byID := map[string]term{}, map[string]term{}
	for offset := 0; ; offset += 100 {
		var page struct {
			Terms []term `json:"terms"`
			Total int    `json:"total"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/glossary/list"+harness.Q("limit", "100", "offset", strconv.Itoa(offset)), nil, http.StatusOK, &page)
		for _, tm := range page.Terms {
			byName[tm.Name], byID[tm.ID] = tm, tm
		}
		if len(page.Terms) == 0 || offset+len(page.Terms) >= page.Total {
			break
		}
	}
	for name, parent := range parents {
		tm, ok := byName[name]
		if !ok {
			t.Errorf("glossary term %q is missing", name)
			continue
		}
		got := ""
		if tm.ParentID != nil {
			got = byID[*tm.ParentID].Name
		}
		if got != parent {
			t.Errorf("glossary term %q sits under %q, want %q", name, got, parent)
		}
	}
	if _, ok := byName[draft]; ok {
		t.Errorf("the draft term %q was imported", draft)
	}
	if t.Failed() {
		return
	}
	for _, pair := range [][2]string{related, {related[1], related[0]}} {
		var out struct {
			RelatedTerms []struct {
				Name string `json:"name"`
			} `json:"related_terms"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/glossary/related/"+byName[pair[0]].ID, nil, http.StatusOK, &out)
		var names []string
		for _, r := range out.RelatedTerms {
			names = append(names, r.Name)
		}
		if !slices.Contains(names, pair[1]) {
			t.Errorf("glossary term %q is related to %q, want %q among them", pair[0], names, pair[1])
		}
	}
	for name, want := range links {
		var out struct {
			Assets []struct {
				MRN string `json:"mrn"`
			} `json:"assets"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/assets/by-glossary-term/"+byName[name].ID+harness.Q("limit", "100"), nil, http.StatusOK, &out)
		var got []string
		for _, a := range out.Assets {
			got = append(got, a.MRN)
		}
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("glossary term %q is linked to %v, want %v", name, got, want)
		}
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("port %q is not a number", s)
	}
	return n
}
