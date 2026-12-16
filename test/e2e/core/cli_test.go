//go:build e2e

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/harness/infra"
)

// cli runs the target's marmot binary with the target's API key, an empty home and config directory and a working directory of its own, so nothing on this machine's own Marmot config leaks in.
type cli struct {
	bin, dir string
	env      []string
}

func newCLI(t *testing.T, c *harness.Client) *cli {
	t.Helper()
	bin := c.T.Bin
	if bin == "" {
		t.Skipf("%s the target env file has no MARMOT_BIN to run", harness.InfraPrefix)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("%s MARMOT_BIN %s: %v", harness.InfraPrefix, bin, err)
	}
	if c.T.APIKey == "" {
		t.Fatal("the CLI journeys need MARMOT_API_KEY in the target env file")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	plugins := filepath.Join(dir, "plugins")
	for _, d := range []string{home, plugins} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"MARMOT_HOST=" + c.T.URL, "MARMOT_API_KEY=" + c.T.APIKey, "MARMOT_PLUGINS_DIR=" + plugins,
		// Without this the CLI downloads every core plugin from the public registry before ingesting.
		"MARMOT_PLUGINS_AUTOINSTALL=false", "NO_COLOR=1",
	}
	return &cli{bin: bin, dir: dir, env: env}
}

// run executes the CLI and returns stdout, stderr and the exit code.
func (x *cli) run(t *testing.T, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, x.bin, args...)
	cmd.Dir = x.dir
	cmd.Env = append(append([]string(nil), x.env...), extraEnv...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("running marmot %v: %v", args, err)
	}
	if ctx.Err() != nil {
		t.Fatalf("marmot %v did not finish in time\nstdout: %s\nstderr: %s", args, out.String(), errb.String())
	}
	return out.String(), errb.String(), code
}

// ok runs the CLI, requires exit 0 and returns stdout.
func (x *cli) ok(t *testing.T, args ...string) string {
	t.Helper()
	out, errOut, code := x.run(t, nil, args...)
	if code != 0 {
		t.Fatalf("marmot %v exited %d\nstdout: %s\nstderr: %s", args, code, out, errOut)
	}
	return out
}

// json runs the CLI with -o json and decodes stdout into v.
func (x *cli) json(t *testing.T, v any, args ...string) {
	t.Helper()
	out := x.ok(t, append(args, "-o", "json")...)
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("marmot %v -o json printed something that is not JSON: %v\n%s", args, err, out)
	}
}

// TestCLIJourneys drives the catalog with the marmot binary: assets, search, tags, lineage, glossary and authentication.
func TestCLIJourneys(t *testing.T) {
	c := harness.NewClient(t)
	x := newCLI(t, c)
	word := uniq("cliqx")

	if out := x.ok(t, "version"); strings.TrimSpace(out) == "" {
		t.Error("marmot version printed nothing")
	}

	tableMRN := "mrn://asset/table/e2e/" + word + "_orders"
	dashMRN := "mrn://asset/dashboard/e2e/" + word + "_board"
	var table, dash struct {
		ID          string   `json:"id"`
		MRN         string   `json:"mrn"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
	}
	x.json(t, &table, "assets", "upsert", tableMRN, "--type", "Table", "--description", "Orders from the CLI", "--tags", "e2e-cli")
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+table.ID, nil) })
	x.json(t, &dash, "assets", "upsert", dashMRN, "--type", "Dashboard")
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+dash.ID, nil) })
	if table.ID == "" || table.MRN != tableMRN || dash.MRN != dashMRN {
		t.Fatalf("upsert returned %+v and %+v", table, dash)
	}
	got := c.Asset(t, table.ID)
	if deref(got.Name) != word+"_orders" || got.Type != "Table" || deref(got.Description) != "Orders from the CLI" || !slices.Equal(got.Tags, []string{"e2e-cli"}) {
		t.Errorf("the API reads the upserted table as name %q type %q description %q tags %v", deref(got.Name), got.Type, deref(got.Description), got.Tags)
	}

	// Upserting again with a new description updates the same asset rather than making another.
	var again struct {
		ID string `json:"id"`
	}
	// Upsert restates what the CLI says about the asset, so tags it leaves out are withdrawn; it repeats the tag to keep it.
	x.json(t, &again, "assets", "upsert", tableMRN, "--type", "Table", "--description", "Orders, revised", "--tags", "e2e-cli")
	if again.ID != table.ID {
		t.Errorf("second upsert of %s returned id %s, want %s", tableMRN, again.ID, table.ID)
	}
	var read struct {
		ID          string `json:"id"`
		Description string `json:"description"`
	}
	x.json(t, &read, "assets", "get", table.ID)
	if read.ID != table.ID || read.Description != "Orders, revised" {
		t.Errorf("assets get after the second upsert = %+v", read)
	}

	var found struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	x.json(t, &found, "search", word, "--types", "asset")
	var foundIDs []string
	for _, r := range found.Results {
		foundIDs = append(foundIDs, r.ID)
	}
	if !slices.Equal(sorted(foundIDs), sorted([]string{table.ID, dash.ID})) {
		t.Errorf("marmot search %s found %v, want the two assets", word, foundIDs)
	}

	x.ok(t, "assets", "tags", "add", table.ID, "e2e-cli-added")
	if tags := sorted(c.Asset(t, table.ID).Tags); !slices.Equal(tags, []string{"e2e-cli", "e2e-cli-added"}) {
		t.Errorf("tags after marmot assets tags add = %v", tags)
	}

	c.JSON(t, http.MethodPost, "/api/v1/lineage/direct", map[string]any{"source": tableMRN, "target": dashMRN, "type": "DIRECT"}, http.StatusOK, nil)
	var lin struct {
		Edges []struct {
			Source string `json:"source"`
			Target string `json:"target"`
		} `json:"edges"`
	}
	x.json(t, &lin, "lineage", "get", table.ID)
	if len(lin.Edges) != 1 || lin.Edges[0].Source != tableMRN || lin.Edges[0].Target != dashMRN {
		t.Errorf("marmot lineage get %s edges = %+v, want one edge to %s", table.ID, lin.Edges, dashMRN)
	}

	termName := word + " order"
	out := x.ok(t, "glossary", "create", "--name", termName, "--definition", "A purchase made from the CLI.")
	m := regexp.MustCompile(`ID: ([0-9a-f-]{36})`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("glossary create printed no id: %s", out)
	}
	termID := m[1]
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/glossary/"+termID, nil) })
	var term struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Definition string `json:"definition"`
	}
	x.json(t, &term, "glossary", "get", termID)
	if term.ID != termID || term.Name != termName || term.Definition != "A purchase made from the CLI." {
		t.Errorf("glossary get = %+v", term)
	}
	if out := x.ok(t, "glossary", "search", word); !strings.Contains(out, termName) {
		t.Errorf("glossary search %s does not list %q:\n%s", word, termName, out)
	}
	x.ok(t, "glossary", "delete", termID, "--yes")
	if r := c.Do(t, http.MethodGet, "/api/v1/glossary/"+termID, nil); r.Status != http.StatusNotFound {
		t.Errorf("term deleted with the CLI still answers %d", r.Status)
	}

	x.ok(t, "assets", "delete", dash.ID, "--yes")
	if id := c.Resolve(t, dashMRN); id != "" {
		t.Errorf("asset deleted with the CLI still resolves to %s", id)
	}

	if _, _, code := x.run(t, []string{"MARMOT_API_KEY=not-a-key"}, "assets", "get", table.ID); code == 0 {
		t.Error("marmot assets get with a wrong API key exited 0")
	}
	if out, errOut, code := x.run(t, nil, "--read-only", "assets", "delete", table.ID, "--yes"); code == 0 {
		t.Errorf("--read-only assets delete exited 0: %s %s", out, errOut)
	}
	if c.Resolve(t, tableMRN) == "" {
		t.Error("--read-only assets delete removed the asset")
	}
}

// TestCLIIngest builds the OpenAPI plugin, ingests a two-endpoint spec with marmot ingest, checks the service and endpoints and the run, ingests again to check nothing changes, then drops one endpoint and checks the next run removes it.
func TestCLIIngest(t *testing.T) {
	c := harness.NewClient(t)
	x := newCLI(t, c)
	word := uniq("cliingqx")

	plugins := filepath.Join(x.dir, "plugins")
	build := exec.Command("go", "build", "-o", filepath.Join(plugins, "marmot-plugin-openapi"), ".")
	build.Dir = filepath.Join(harness.Root(), "..", "..", "plugins", "openapi")
	build.Env = append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		// Only a module download that could not reach the network is infrastructure; a compile error is a regression in the plugin.
		if infra.Is(string(out)) {
			t.Skipf("%s building the openapi plugin: %v\n%s", harness.InfraPrefix, err, out)
		}
		t.Fatalf("building the openapi plugin: %v\n%s", err, out)
	}

	specs := filepath.Join(x.dir, "specs")
	writeSpec := func(withPost bool) {
		t.Helper()
		spec := fmt.Sprintf("openapi: 3.0.3\ninfo:\n  title: %s\n  version: \"1.0\"\n  description: Orders service\npaths:\n  /orders:\n    get:\n      summary: List orders\n      responses:\n        \"200\":\n          description: ok\n", word)
		if withPost {
			spec += "    post:\n      summary: Create an order\n      responses:\n        \"201\":\n          description: created\n"
		}
		if err := os.MkdirAll(specs, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(specs, "orders.yaml"), []byte(spec), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pipeline := word + "-pipeline"
	cfg := filepath.Join(x.dir, "pipeline.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf("name: %s\nruns:\n  - openapi:\n      spec_path: %s\n", pipeline, specs)), 0o600); err != nil {
		t.Fatal(err)
	}

	// Traced from plugins/openapi/openapi/source.go (serviceMRN, endpointMRN, typeService, typeEndpoint) and the MRNs its mrn_test.go pins: the title names the service and each "METHOD path" becomes <title>.<method>--<path>.
	service := "mrn://asset/service/openapi/" + word
	get := "mrn://asset/endpoint/openapi/" + word + ".get--orders"
	post := "mrn://asset/endpoint/openapi/" + word + ".post--orders"
	t.Cleanup(func() {
		for _, m := range []string{service, get, post} {
			if id := c.Resolve(t, m); id != "" {
				c.Do(t, http.MethodDelete, "/api/v1/assets/"+id, nil)
			}
		}
	})

	writeSpec(true)
	out := x.ok(t, "ingest", "-c", cfg)
	if !strings.Contains(out, "3 created, 0 updated, 0 deleted") {
		t.Errorf("first ingest did not report 3 created:\n%s", out)
	}
	for m, typ := range map[string]string{service: "Service", get: "Endpoint", post: "Endpoint"} {
		a := c.AssetByMRN(t, m)
		if a == nil {
			t.Errorf("after ingest %s is not in the catalog", m)
			continue
		}
		if a.Type != typ || !slices.Equal(a.Providers, []string{"OpenAPI"}) {
			t.Errorf("%s has type %q providers %v, want %s from OpenAPI", m, a.Type, a.Providers, typ)
		}
	}
	if a := c.AssetByMRN(t, service); a != nil && deref(a.Description) != "Orders service" {
		t.Errorf("service description = %q", deref(a.Description))
	}

	var runs struct {
		Runs []struct {
			ID           string `json:"id"`
			PipelineName string `json:"pipeline_name"`
			SourceName   string `json:"source_name"`
			Status       string `json:"status"`
		} `json:"runs"`
	}
	x.json(t, &runs, "runs", "list", "--pipelines", pipeline)
	if len(runs.Runs) != 1 || runs.Runs[0].Status != "completed" || runs.Runs[0].SourceName != "openapi" {
		t.Errorf("marmot runs list --pipelines %s = %+v, want one completed openapi run", pipeline, runs.Runs)
	}

	out = x.ok(t, "ingest", "-c", cfg)
	if !strings.Contains(out, "0 created, 0 updated, 3 unchanged, 0 deleted") {
		t.Errorf("second ingest of the same spec changed something:\n%s", out)
	}

	writeSpec(false)
	out = x.ok(t, "ingest", "-c", cfg)
	if id := c.Resolve(t, post); id != "" {
		t.Errorf("endpoint dropped from the spec is still in the catalog as %s\n%s", id, out)
	}
	for _, m := range []string{service, get} {
		if c.Resolve(t, m) == "" {
			t.Errorf("%s went missing after the third ingest", m)
		}
	}
	x.json(t, &runs, "runs", "list", "--pipelines", pipeline)
	if len(runs.Runs) != 3 {
		t.Errorf("after three ingests runs list shows %d runs", len(runs.Runs))
	}
}
