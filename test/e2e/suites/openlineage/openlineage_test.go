//go:build e2e

// Package openlineage runs real OpenLineage producers, DuckDB's duck_lineage extension and dbt-ol, against the target Marmot and checks the lineage Marmot builds through its API against lineage written out by hand. The source Postgres comes from compose.yml beside this file, seeded from source/seed.sql.
package openlineage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/suites/internal/lineage"
)

var fx = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "openlineage"), Project: harness.ProjectName("suite-openlineage")}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// source starts and seeds the source Postgres and points the environment at it.
func source(t *testing.T, e *lineage.Env) {
	t.Helper()
	harness.RequireLocal(t, e.C.T)
	fx.Up(t)
	fx.Exec(t, "source", fx.File(t, "source/seed.sql"), "psql", "-q", "-v", "ON_ERROR_STOP=1", "-U", "shop", "-d", "shop")
	e.WithSource("127.0.0.1", fx.Port(t, "source", 5432))
}

var (
	edge    = lineage.Edge
	colEdge = lineage.ColEdge
	same    = lineage.Same
)

func duckJob(namespace, name string) string {
	return "mrn://asset/job/duckdb/" + namespace + "." + name
}

// TestDuckLineageWithPlugins is the issue 377 flow: the Postgres plugin catalogues the source, DuckDB copies and transforms it with duck_lineage sending events, then the DuckDB plugin catalogues the DuckDB file. Every table must be one asset, the plugins' own, with OpenLineage's lineage on it and no merging by hand.
func TestDuckLineageWithPlugins(t *testing.T) {
	e := lineage.Load(t)
	source(t, e)
	e.Ingest(t, "postgres", fmt.Sprintf("name: it-postgres\nruns:\n  - postgresql:\n      host: %s\n      port: %s\n      user: shop\n      password: shop\n", e.PGHost, e.PGPort))
	// A namespace of this run's own makes every job MRN new, so lineage left by an earlier run on a reused stack cannot stand in for events that never arrived; the work directory keeps the outputs out of the source tree.
	ns, work := lineage.Namespace("duckdb-e2e"), t.TempDir()
	e.Run(t, "./duck_lineage/run.sh", "DUCK_LINEAGE_NAMESPACE="+ns, "WORK_DIR="+work)
	dbFile := filepath.Join(work, "shopdb.duckdb")
	// DuckDB lets one process at a time open a database file; give duck_lineage's session time to close.
	time.Sleep(time.Second)
	e.Ingest(t, "duckdb", fmt.Sprintf("name: it-duckdb\nruns:\n  - duckdb:\n      path: %s\n", dbFile))

	// The DuckDB plugin files a local database file under a zone named after the machine it runs on, and adopts the stubs OpenLineage made under the unzoned name, so each DuckDB table is compared under the MRN its name now leads to.
	duckTable := func(name string) string {
		m := "mrn://asset/table/duckdb/shopdb.main." + name
		if ref, ok := e.Resolve(t, m); ok {
			return ref.MRN
		}
		return m
	}
	view := "mrn://asset/view/duckdb/shopdb.main.eu_orders"
	if ref, ok := e.Resolve(t, view); ok {
		view = ref.MRN
	}
	po, pc := "mrn://asset/table/postgresql/shop.public.orders", "mrn://asset/table/postgresql/shop.public.customers"
	out, csv := "mrn://asset/file/file/out.parquet", "mrn://asset/file/file/regions.csv"
	dj := func(name string) string { return duckJob(ns, name) }
	copyJob, ctOrders, ctCustomers := dj("copy_orders_8aff966c"), dj("create_table_orders_orders_80b43dc7"), dj("create_table_customers_customers_4a7e8f3f")
	ctRegions, ctRevenue, insOrders := dj("create_table_regions_bcdfbfd7"), dj("create_table_revenue_by_region_orders_customers_dd011b2b"), dj("insert_orders_7bdd2724")
	ctTop, alter, ctView := dj("create_table_top_regions_revenue_by_region_07987a7e"), dj("alter_70dd2edf"), dj("create_view_bf84bdbb")
	ctUniq, insUniq := dj("create_table_uniq_e002db6f"), dj("insert_uniq_orders_orders_1da94a62")
	jobs := []string{copyJob, ctOrders, ctCustomers, ctRegions, ctRevenue, insOrders, ctTop, alter, ctView, ctUniq, insUniq}

	nodes, edges := e.OpenLineageGraph(t, ns, jobs)
	ordersCols := same("created_at", "customer_id", "id", "total")
	lineage.RequireEdges(t, []string{
		edge(po, "CONSUMES", copyJob), edge(copyJob, "PRODUCES", out), colEdge(po, out, copyJob, ordersCols...),
		edge(po, "CONSUMES", ctOrders), edge(ctOrders, "PRODUCES", duckTable("orders")), colEdge(po, duckTable("orders"), ctOrders, ordersCols...),
		edge(pc, "CONSUMES", ctCustomers), edge(ctCustomers, "PRODUCES", duckTable("customers")), colEdge(pc, duckTable("customers"), ctCustomers, same("id", "name", "region")...),
		edge(csv, "CONSUMES", ctRegions), edge(ctRegions, "PRODUCES", duckTable("regions")), colEdge(csv, duckTable("regions"), ctRegions, same("id", "label", "region")...),
		edge(duckTable("orders"), "CONSUMES", ctRevenue), edge(duckTable("customers"), "CONSUMES", ctRevenue), edge(duckTable("regions"), "CONSUMES", ctRevenue),
		edge(ctRevenue, "PRODUCES", duckTable("revenue_by_region")), colEdge(duckTable("orders"), duckTable("revenue_by_region"), ctRevenue, "total => revenue"),
		edge(out, "CONSUMES", insOrders), edge(insOrders, "PRODUCES", duckTable("orders")), colEdge(out, duckTable("orders"), insOrders, ordersCols...),
		edge(duckTable("revenue_by_region"), "CONSUMES", ctTop), edge(ctTop, "PRODUCES", duckTable("best_regions")),
		colEdge(duckTable("revenue_by_region"), duckTable("best_regions"), ctTop, same("region", "revenue")...),
		edge(alter, "PRODUCES", duckTable("best_regions")),
		edge(duckTable("orders"), "CONSUMES", ctView), edge(ctView, "PRODUCES", view),
		edge(ctUniq, "PRODUCES", duckTable("uniq")),
		edge(duckTable("orders"), "CONSUMES", insUniq), edge(insUniq, "PRODUCES", duckTable("uniq")), colEdge(duckTable("orders"), duckTable("uniq"), insUniq, same("id")...),
	}, edges)

	// The plugins' assets are the ones lineage lands on, so nothing is a stub except the two files no plugin catalogues.
	for m, a := range nodes {
		wantStub := m == out || m == csv
		if a.IsStub != wantStub {
			t.Fatalf("%s stub: got %v, want %v", m, a.IsStub, wantStub)
		}
	}
	if _, ok := e.Resolve(t, "mrn://asset/table/duckdb/shopdb.main.scratch"); ok {
		t.Fatalf("scratch was dropped, yet mrn://asset/table/duckdb/shopdb.main.scratch still resolves")
	}
	moved, ok := e.Resolve(t, "mrn://asset/table/duckdb/shopdb.main.top_regions")
	if !ok {
		t.Fatalf("mrn://asset/table/duckdb/shopdb.main.top_regions does not resolve")
	}
	if want := duckTable("best_regions"); moved.MRN != want {
		t.Fatalf("the renamed table answers to its old name: got %s, want %s", moved.MRN, want)
	}
}

func dbtTable(schema, name string) string {
	return "mrn://asset/table/duckdb/shop." + schema + "." + name
}
func dbtModel(namespace, name string) string {
	return "mrn://asset/model/dbt/" + namespace + ".shop.main.shop." + name
}

// dbtModels is the shop project's DAG, written from dbt/models and dbt/seeds rather than read from the manifest the run produces: each model built by dbt run (broken_orders is disabled unless the failure scenario asks for it) and the relations it reads.
var dbtModels = map[string][]string{
	"stg_customers":   {dbtTable("main", "raw_customers")},
	"stg_orders":      {dbtTable("raw", "orders")},
	"customer_orders": {dbtTable("main", "stg_customers"), dbtTable("main", "stg_orders")},
}

// TestDbt runs dbt-ol and checks that dbt built the checked-in DAG and that Marmot's lineage from this run's events matches it, that the failing model's FAIL event is recorded as a failed run whose table is no more than a stub, and that every model's run is recorded.
func TestDbt(t *testing.T) {
	e := lineage.Load(t)
	ns, work := lineage.Namespace("dbt-shop"), t.TempDir()
	e.Run(t, "./dbt/run.sh", "DBT_OL_FAIL=1", "OPENLINEAGE_NAMESPACE="+ns, "DBT_WORK_DIR="+work)

	raw, err := os.ReadFile(filepath.Join(work, "target", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Nodes map[string]struct {
			ResourceType string `json:"resource_type"`
			Database     string `json:"database"`
			Schema       string `json:"schema"`
			Alias        string `json:"alias"`
			Name         string `json:"name"`
			DependsOn    struct {
				Nodes []string `json:"nodes"`
			} `json:"depends_on"`
		} `json:"nodes"`
		Sources map[string]struct {
			Database   string `json:"database"`
			Schema     string `json:"schema"`
			Identifier string `json:"identifier"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	relation := func(id string) string {
		if n, ok := manifest.Nodes[id]; ok {
			return dbtTable(n.Schema, n.Alias)
		}
		s := manifest.Sources[id]
		return dbtTable(s.Schema, s.Identifier)
	}

	// dbt itself must have planned exactly the checked-in DAG, so a project that builds fewer models cannot pass.
	planned := map[string][]string{}
	for _, n := range manifest.Nodes {
		if n.ResourceType != "model" {
			continue
		}
		var deps []string
		for _, dep := range n.DependsOn.Nodes {
			deps = append(deps, relation(dep))
		}
		sort.Strings(deps)
		planned[n.Name] = deps
	}
	want := map[string][]string{}
	for name, deps := range dbtModels {
		d := append([]string(nil), deps...)
		sort.Strings(d)
		want[name] = d
	}
	if !reflect.DeepEqual(planned, want) {
		t.Fatalf("dbt planned models %v, want the checked-in DAG %v", planned, want)
	}

	var models []string
	for name := range dbtModels {
		models = append(models, name)
	}
	sort.Strings(models)
	var jobs []string
	for _, name := range models {
		jobs = append(jobs, dbtModel(ns, name))
	}
	_, edges := e.OpenLineageGraph(t, ns, jobs)

	// Every dependency of a model is upstream of the model's table in Marmot, through the model job or a column-level edge, and nothing else is.
	for _, name := range models {
		table, job := dbtTable("main", name), dbtModel(ns, name)
		got := map[string]bool{}
		for _, s := range edges {
			if strings.HasSuffix(s, " -[CONSUMES]-> "+job) {
				got[strings.SplitN(s, " ", 2)[0]] = true
			}
			if strings.Contains(s, " -[DIRECT]-> "+table+" via "+job) {
				got[strings.SplitN(s, " ", 2)[0]] = true
			}
		}
		var have []string
		for k := range got {
			have = append(have, k)
		}
		sort.Strings(have)
		if !reflect.DeepEqual(want[name], have) {
			t.Fatalf("upstream of %s: got %q, want %q", name, have, want[name])
		}
		if p := edge(job, "PRODUCES", table); !slices.Contains(edges, p) {
			t.Fatalf("edges do not contain %s", p)
		}
		if st := latestRun(t, e, job); st != "COMPLETE" {
			t.Errorf("%s: latest run is %q, want COMPLETE", job, st)
		}
	}

	project := "mrn://asset/project/dbt/" + ns + ".dbt-run-shop"
	ref, ok := e.Resolve(t, project)
	if !ok {
		t.Fatalf("%s does not resolve", project)
	}
	var resp lineage.LineageResp
	if code := e.Get(t, "/api/v1/lineage/assets/"+ref.ID+"?limit=1&direction=downstream", &resp); code != http.StatusOK {
		t.Fatalf("project lineage: status %d, want %d", code, http.StatusOK)
	}
	contained := map[string]bool{}
	for _, ed := range resp.Edges {
		if ed.Type == "CONTAINS" && ed.Source == project {
			contained[ed.Target] = true
		}
	}
	for _, j := range jobs {
		if !contained[j] {
			t.Fatalf("the project does not contain %s", j)
		}
	}

	// The failure scenario's FAIL event: broken_orders is recorded as a failed run (web/docs/docs/open-lineage.md: dbt-ol sends no error message with it), and the table it never built is at most a stub, the way any dataset an event names first is added.
	broken := dbtModel(ns, "broken_orders")
	if st := latestRun(t, e, broken); st != "FAIL" {
		t.Errorf("%s: latest run is %q, want FAIL", broken, st)
	}
	if ref, ok := e.Resolve(t, dbtTable("main", "broken_orders")); ok {
		var a lineage.AssetRef
		if code := e.Get(t, "/api/v1/assets/"+ref.ID, &a); code != http.StatusOK {
			t.Fatalf("asset %s: status %d", ref.ID, code)
		}
		if !a.IsStub {
			t.Errorf("%s is a catalogued asset, but the model failed and built nothing", dbtTable("main", "broken_orders"))
		}
	}
}

// latestRun returns the status of the newest run Marmot recorded for a job, or "" when the job has none or does not resolve.
func latestRun(t *testing.T, e *lineage.Env, job string) string {
	t.Helper()
	ref, ok := e.Resolve(t, job)
	if !ok {
		return ""
	}
	var page struct {
		RunHistory []struct {
			Status string `json:"status"`
		} `json:"run_history"`
	}
	if code := e.Get(t, "/api/v1/assets/run-history/"+ref.ID, &page); code != http.StatusOK {
		t.Fatalf("run history of %s: status %d, want %d", job, code, http.StatusOK)
	}
	if len(page.RunHistory) == 0 {
		return ""
	}
	return page.RunHistory[0].Status
}
