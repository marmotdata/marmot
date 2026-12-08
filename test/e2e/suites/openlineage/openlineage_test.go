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

var fx = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "openlineage"), Project: "e2e-suite-openlineage"}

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

func duckJob(name string) string { return "mrn://asset/job/duckdb/duckdb." + name }

// TestDuckLineageWithPlugins is the issue 377 flow: the Postgres plugin catalogues the source, DuckDB copies and transforms it with duck_lineage sending events, then the DuckDB plugin catalogues the DuckDB file. Every table must be one asset, the plugins' own, with OpenLineage's lineage on it and no merging by hand.
func TestDuckLineageWithPlugins(t *testing.T) {
	e := lineage.Load(t)
	source(t, e)
	e.Ingest(t, "postgres", fmt.Sprintf("name: it-postgres\nruns:\n  - postgresql:\n      host: %s\n      port: %s\n      user: shop\n      password: shop\n", e.PGHost, e.PGPort))
	e.Run(t, "./duck_lineage/run.sh")
	dbFile, err := filepath.Abs("duck_lineage/work/shopdb.duckdb")
	if err != nil {
		t.Fatal(err)
	}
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
	copyJob, ctOrders, ctCustomers := duckJob("copy_orders_8aff966c"), duckJob("create_table_orders_orders_80b43dc7"), duckJob("create_table_customers_customers_4a7e8f3f")
	ctRegions, ctRevenue, insOrders := duckJob("create_table_regions_bcdfbfd7"), duckJob("create_table_revenue_by_region_orders_customers_dd011b2b"), duckJob("insert_orders_7bdd2724")
	ctTop, alter, ctView := duckJob("create_table_top_regions_revenue_by_region_07987a7e"), duckJob("alter_70dd2edf"), duckJob("create_view_bf84bdbb")
	ctUniq, insUniq := duckJob("create_table_uniq_e002db6f"), duckJob("insert_uniq_orders_orders_1da94a62")
	jobs := []string{copyJob, ctOrders, ctCustomers, ctRegions, ctRevenue, insOrders, ctTop, alter, ctView, ctUniq, insUniq}

	nodes, edges := e.OpenLineageGraph(t, jobs)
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
func dbtModel(name string) string { return "mrn://asset/model/dbt/dbt-shop.shop.main.shop." + name }

// TestDbt runs dbt-ol and checks Marmot's lineage against dbt's own DAG in manifest.json.
func TestDbt(t *testing.T) {
	e := lineage.Load(t)
	e.Run(t, "./dbt/run.sh", "DBT_OL_FAIL=1")

	raw, err := os.ReadFile("dbt/target/manifest.json")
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

	var models []string
	for id, n := range manifest.Nodes {
		if n.ResourceType == "model" {
			models = append(models, id)
		}
	}
	sort.Strings(models)
	var jobs []string
	for _, id := range models {
		jobs = append(jobs, dbtModel(manifest.Nodes[id].Name))
	}
	_, edges := e.OpenLineageGraph(t, jobs)

	// Every dependency dbt records for a model is upstream of the model's table in Marmot, through the model job or a column-level edge, and nothing else is.
	for _, id := range models {
		n := manifest.Nodes[id]
		table, job := dbtTable(n.Schema, n.Alias), dbtModel(n.Name)
		var want []string
		for _, dep := range n.DependsOn.Nodes {
			want = append(want, relation(dep))
		}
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
		sort.Strings(want)
		sort.Strings(have)
		if !reflect.DeepEqual(want, have) {
			t.Fatalf("upstream of %s: got %q, want %q", n.Name, have, want)
		}
		if p := edge(job, "PRODUCES", table); !slices.Contains(edges, p) {
			t.Fatalf("edges do not contain %s", p)
		}
	}
	project, ok := e.Resolve(t, "mrn://asset/project/dbt/dbt-shop.dbt-run-shop")
	if !ok {
		t.Fatalf("mrn://asset/project/dbt/dbt-shop.dbt-run-shop does not resolve")
	}
	var resp lineage.LineageResp
	if code := e.Get(t, "/api/v1/lineage/assets/"+project.ID+"?limit=1&direction=downstream", &resp); code != http.StatusOK {
		t.Fatalf("project lineage: status %d, want %d", code, http.StatusOK)
	}
	contained := map[string]bool{}
	for _, ed := range resp.Edges {
		if ed.Type == "CONTAINS" && ed.Source == "mrn://asset/project/dbt/dbt-shop.dbt-run-shop" {
			contained[ed.Target] = true
		}
	}
	for _, j := range jobs {
		if !contained[j] {
			t.Fatalf("the project contains %s", j)
		}
	}
}
