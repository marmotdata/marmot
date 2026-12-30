//go:build e2e

// Package datacontract tests the datacontract plugin over the contract and data product files in fixture/contracts, against a PostgreSQL warehouse the postgresql plugin catalogs first in the same zone. A contract names its warehouse server by host and port, so its datasets must land on the tables and view the postgresql plugin already holds, with the contract's owners, tags and service levels merged on and no second asset, while a contract on a technology Marmot has no plugin for makes no asset for its dataset, and a contract for a PostgreSQL table the warehouse does not hold is written without creating that table: its dataset is sent attach-only and the run skips it. It then checks that a second run changes nothing, that a run with the folder gone fails and changes nothing, that a malformed contract fails a run with its line unless lenient is set, that removing a contract file removes the contract and withdraws what it added to its table, and the break step.
package datacontract

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone   = harness.UniqueName("e2e-dc")
	run    = harness.UniqueName("dc")
	badRun = harness.UniqueName("dcbad")
	fx     = harness.NewFixture("datacontract")
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// workDir makes a directory this run owns under the stack's files directory, the one path stack.sh lists in plugins.allowed_file_paths.
func workDir(t *testing.T, name string) string {
	t.Helper()
	root := filepath.Join(filepath.Dir(harness.EnvPath()), "files")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("%s the stack has no files directory for plugins to read (%v)", harness.InfraPrefix, err)
	}
	dir, err := os.MkdirTemp(root, name+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// copyFixture writes a fixture file into dir with vars in place of ${NAME}.
func copyFixture(t *testing.T, src, dir string, vars map[string]string) {
	t.Helper()
	body := os.Expand(string(fx.File(t, src)), func(k string) string {
		if v, ok := vars[k]; ok {
			return v
		}
		return "${" + k + "}"
	})
	if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runExpectation is want with only the edges this plugin sends, the ones with a contract or data product at an end: AssertCatalog checks every edge touching an expected asset, the postgresql pipeline's included, while the run's own lineage entities are only this plugin's.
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

func ours(mrn string) bool {
	return strings.HasPrefix(mrn, "mrn://asset/datacontract/odcs/") || strings.HasPrefix(mrn, "mrn://asset/dataproduct/odps/")
}

type contribution struct {
	Writer string `json:"writer"`
	Role   string `json:"role"`
	Fields struct {
		Description *string        `json:"description"`
		Metadata    map[string]any `json:"metadata"`
	} `json:"fields"`
	WriterInfo *struct {
		Source string `json:"source"`
	} `json:"writer_info"`
}

// contractContribution returns what the datacontract pipeline contributed to an asset, or nil.
func contractContribution(t *testing.T, c *harness.Client, mrn string) *contribution {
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
		if ct.WriterInfo != nil && ct.WriterInfo.Source == "datacontract" {
			return &out.Contributions[i]
		}
	}
	return nil
}

func TestDataContract(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	pgPort := fx.Port(t, "postgres", 5432)

	// The warehouse's own pipeline, in its own zone; it binds 127.0.0.1:<port> to the zone, which the contracts' host hint resolves through.
	wh := c.CreatePipeline(t, harness.UniqueName("e2e-dc-warehouse"), "postgresql", map[string]any{
		"host": "127.0.0.1", "port": mustAtoi(t, pgPort), "user": "shop", "password": "shop", "ssl_mode": "disable", "zone": zone,
		"enable_metrics": false, "filter": map[string]any{"exclude": []string{"^postgres$"}},
	})
	t.Cleanup(func() { c.DeletePipeline(t, wh.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, wh.ID, 3*time.Minute))

	vars := map[string]string{"RUN": run, "PG_PORT": pgPort}
	dir := workDir(t, "datacontract")
	for _, name := range []string{"orders.odcs.yaml", "customers.odcs.yaml", "archive.odcs.yaml", "refunds.odcs.yaml", "customer-360.odps.yaml", "notes.yaml"} {
		copyFixture(t, "fixture/contracts/"+name, dir, vars)
	}
	if harness.Breaking() {
		copyFixture(t, "fixture/break.odcs.yaml", dir, vars)
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "RUN": run, "HOST": "127.0.0.1", "PORT": pgPort})
	runWant := runExpectation(want)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-datacontract"), "datacontract", map[string]any{"path": dir})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, runWant)
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	// No stand-in: the Vertica dataset has no Marmot plugin, so nothing is created for it, under any zone or host.
	harness.AssertCatalog(t, c, want, "mrn://asset/table/vertica/archive.sales.orders_2019", "mrn://asset/table/postgresql/dcshop.sales.orders")

	// No stand-in for a table the warehouse does not hold either: the contract's dataset is attach-only, so the run records it as skipped and creates nothing, under the zone or without one.
	refunds := "mrn://asset/table/postgresql@" + zone + "/dcshop.sales.refunds"
	harness.AssertCatalog(t, c, want, refunds, "mrn://asset/table/postgresql/dcshop.sales.refunds")
	status := ""
	for _, ent := range c.RunEntities(t, first.ID) {
		if ent.EntityType == "asset" && ent.EntityMRN == refunds {
			status = ent.Status
		}
	}
	if status != "skipped" {
		t.Errorf("run %s recorded the refunds table as %q, want skipped", first.ID, status)
	}

	// The contract's description of a table is on its own contribution, and the asset shows it, since the table has no comment in PostgreSQL.
	orders := contractContribution(t, c, "mrn://asset/table/postgresql@"+zone+"/dcshop.sales.orders")
	switch {
	case orders == nil:
		t.Errorf("the orders table has no contribution from the datacontract pipeline")
	case orders.Role != "federated":
		t.Errorf("the datacontract contribution to the orders table has role %q, want federated", orders.Role)
	case orders.Fields.Description == nil || *orders.Fields.Description != "One row per order.":
		t.Errorf("the datacontract contribution to the orders table has description %v, want the contract's", orders.Fields.Description)
	}
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, first, again, runWant)
	harness.AssertCatalog(t, c, want)

	t.Run("SourceDown", func(t *testing.T) {
		aside := dir + ".hidden"
		if err := os.Rename(dir, aside); err != nil {
			t.Fatal(err)
		}
		down := c.RunPipeline(t, p.ID, 2*time.Minute)
		if err := os.Rename(aside, dir); err != nil {
			t.Fatal(err)
		}
		if down.Status != "failed" {
			t.Errorf("run with the folder gone ended %q, want \"failed\"", down.Status)
		}
		harness.AssertCatalog(t, c, want)
	})

	t.Run("MalformedContract", func(t *testing.T) {
		bad := workDir(t, "datacontract-bad")
		badVars := map[string]string{"RUN": badRun, "PG_PORT": pgPort}
		copyFixture(t, "fixture/break.odcs.yaml", bad, badVars)
		copyFixture(t, "fixture/contracts/archive.odcs.yaml", bad, badVars)
		strict := c.CreatePipeline(t, harness.UniqueName("e2e-datacontract-strict"), "datacontract", map[string]any{"path": bad})
		t.Cleanup(func() { c.DeletePipeline(t, strict.ID) })
		r := c.RunPipeline(t, strict.ID, 2*time.Minute)
		msg := ""
		if r.ErrorMessage != nil {
			msg = *r.ErrorMessage
		}
		if r.Status != "failed" || !strings.Contains(msg, "break.odcs.yaml line 11: /servers/0/port does not match the ODCS v3.1.0 schema") {
			t.Errorf("run over a malformed contract ended %q with %q, want failed naming break.odcs.yaml line 11", r.Status, msg)
		}
		if id := c.Resolve(t, "mrn://asset/datacontract/odcs/archive-"+badRun); id != "" {
			t.Errorf("a failed run wrote the valid contract next to the malformed one")
		}

		lenient := c.CreatePipeline(t, harness.UniqueName("e2e-datacontract-lenient"), "datacontract", map[string]any{"path": bad, "lenient": true})
		t.Cleanup(func() { c.DeletePipeline(t, lenient.ID) })
		harness.RequireSucceeded(t, c.RunPipeline(t, lenient.ID, 2*time.Minute))
		if c.Resolve(t, "mrn://asset/datacontract/odcs/archive-"+badRun) == "" {
			t.Errorf("a lenient run did not write the valid contract")
		}
		if c.Resolve(t, "mrn://asset/datacontract/odcs/broken-"+badRun) != "" {
			t.Errorf("a lenient run wrote the malformed contract")
		}
	})

	// Removal: deleting a contract file removes its contract, withdraws what it added to its table and leaves the table, which the postgresql pipeline still describes.
	t.Run("Removal", func(t *testing.T) {
		gone := "mrn://asset/datacontract/odcs/customers-" + run
		table := "mrn://asset/table/postgresql@" + zone + "/dcshop.sales.customers"
		if err := os.Remove(filepath.Join(dir, "customers.odcs.yaml")); err != nil {
			t.Fatal(err)
		}
		r := c.RunPipeline(t, p.ID, 2*time.Minute)
		harness.RequireSucceeded(t, r)
		if r.AssetsDeleted != 1 {
			t.Errorf("run after removing a contract file deleted %d assets, want 1", r.AssetsDeleted)
		}
		rest := want.Without(gone, table)
		harness.AssertCatalog(t, c, rest, gone)
		a := c.AssetByMRN(t, table)
		if a == nil {
			t.Fatalf("%s went when its contract was removed; the postgresql pipeline still describes it", table)
		}
		for _, k := range []string{"owners", "data_contract", "data_contract_version", "data_contract_status", "data_contract_file"} {
			if v, ok := a.Metadata[k]; ok {
				t.Errorf("%s still has metadata.%s = %v after its contract was removed", table, k, v)
			}
		}
		if ct := contractContribution(t, c, table); ct != nil {
			t.Errorf("%s still has a contribution from the datacontract pipeline: %s", table, ct.Writer)
		}
	})
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("port %q is not a number", s)
	}
	return n
}
