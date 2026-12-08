//go:build e2e

// Package lineage is what the OpenLineage suites share: running a producer's run.sh against the target, running a plugin through the CLI and reading back the lineage OpenLineage events built in Marmot so it can be compared with lineage written out by hand.
package lineage

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// InfraExit is the exit code a run.sh uses when something it needs from outside could not be fetched or started (a download, a package install, an image pull), so the test reports SKIP-INFRA instead of a failure.
const InfraExit = 75

// Env is the target plus the source Postgres the producers and plugins read.
type Env struct {
	C                *harness.Client
	SourcePG         string
	PGHost, PGPort   string
	marmotBin, url   string
	apiKey           string
	pluginsDirectory string
}

// Load reads the target through the harness. Producers authenticate with the target's API key, so a target without one cannot run these tests.
func Load(t *testing.T) *Env {
	t.Helper()
	c := harness.NewClient(t)
	if c.T.APIKey == "" {
		t.Fatalf("the OpenLineage suites send events with an API key; the target env file %s has no MARMOT_API_KEY", harness.EnvPath())
	}
	e := &Env{C: c, url: c.T.URL, apiKey: c.T.APIKey, marmotBin: c.T.Bin}
	if e.marmotBin != "" {
		e.pluginsDirectory = filepath.Join(filepath.Dir(e.marmotBin), "plugins")
	}
	return e
}

// WithSource sets the source Postgres the producers attach and the plugins catalogue.
func (e *Env) WithSource(host, port string) {
	e.PGHost, e.PGPort = host, port
	e.SourcePG = fmt.Sprintf("host=%s port=%s dbname=shop user=shop password=shop", host, port)
}

// Get calls the API and decodes a 200 response into out, returning the status.
func (e *Env) Get(t *testing.T, path string, out any) int {
	t.Helper()
	r := e.C.Do(t, http.MethodGet, path, nil)
	if r.Status == http.StatusOK && out != nil {
		r.Decode(t, out)
	}
	return r.Status
}

// Run executes a producer's run.sh with the Marmot endpoint in its environment.
func (e *Env) Run(t *testing.T, script string, extra ...string) {
	t.Helper()
	cmd := exec.Command(script)
	cmd.Env = append(os.Environ(), "OPENLINEAGE_URL="+e.url, "OPENLINEAGE_API_KEY="+e.apiKey, "SOURCE_PG="+e.SourcePG)
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == InfraExit {
		t.Skipf("%s %s could not fetch or start what it needs:\n%s", harness.InfraPrefix, script, tail(out, 20))
	}
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", script, err, out)
	}
}

// Ingest runs a plugin through the CLI, as a scheduled pipeline would.
func (e *Env) Ingest(t *testing.T, name, config string) {
	t.Helper()
	harness.RequireLocal(t, e.C.T)
	if e.marmotBin == "" {
		t.Fatalf("MARMOT_BIN is needed to run plugins")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "pipeline.yaml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	cmd := exec.Command(e.marmotBin, "--host", e.url, "ingest", "-c", path)
	// An empty home keeps the CLI from reading a saved context that points somewhere else.
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_CONFIG_HOME="+dir, "MARMOT_HOST="+e.url, "MARMOT_API_KEY="+e.apiKey, "MARMOT_PLUGINS_DIR="+e.pluginsDirectory, "MARMOT_PLUGINS_AUTOINSTALL=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ingest %s failed: %v\n%s", name, err, out)
	}
}

// AssetRef is the part of an asset the comparisons read.
type AssetRef struct {
	ID     string `json:"id"`
	MRN    string `json:"mrn"`
	IsStub bool   `json:"is_stub"`
}

// LineageResp is the lineage API's answer for one asset.
type LineageResp struct {
	Nodes []struct {
		Asset AssetRef `json:"asset"`
	} `json:"nodes"`
	Edges []struct {
		Source        string `json:"source"`
		Target        string `json:"target"`
		Type          string `json:"type"`
		JobMRN        string `json:"job_mrn"`
		ColumnLineage []struct {
			From      []string `json:"from_columns"`
			To        string   `json:"to_column"`
			Transform string   `json:"transform"`
		} `json:"column_lineage"`
	} `json:"edges"`
}

// Resolve looks an MRN up and reports whether it resolved.
func (e *Env) Resolve(t *testing.T, m string) (AssetRef, bool) {
	t.Helper()
	var r AssetRef
	code := e.Get(t, "/api/v1/mrn/resolve?mrn="+url.QueryEscape(m), &r)
	return r, code == http.StatusOK
}

// OpenLineageGraph gathers what OpenLineage events put in the catalog around a set of jobs: each job's neighbours, each of those datasets' neighbours, and every edge among them, which takes in column edges from datasets no job lists as an input. Plugin edges, which name no job and are neither CONSUMES nor PRODUCES, are left out so the comparison is about OpenLineage alone.
func (e *Env) OpenLineageGraph(t *testing.T, jobs []string) (nodes map[string]AssetRef, edges []string) {
	t.Helper()
	nodes = map[string]AssetRef{}
	seen := map[string]bool{}
	var queue []string
	jobSet := map[string]bool{}
	for _, j := range jobs {
		ref, ok := e.Resolve(t, j)
		if !ok {
			t.Fatalf("job %s is not in the catalog", j)
		}
		queue = append(queue, ref.ID)
		jobSet[ref.ID] = true
	}
	visited := map[string]bool{}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if visited[id] {
			continue
		}
		visited[id] = true
		var resp LineageResp
		if code := e.Get(t, "/api/v1/lineage/assets/"+id+"?limit=1&direction=both", &resp); code != http.StatusOK {
			t.Fatalf("lineage of %s: status %d, want %d", id, code, http.StatusOK)
		}
		for _, n := range resp.Nodes {
			nodes[n.Asset.MRN] = n.Asset
			if jobSet[id] && !visited[n.Asset.ID] {
				queue = append(queue, n.Asset.ID)
			}
		}
		for _, ed := range resp.Edges {
			if ed.JobMRN == "" && ed.Type != "CONSUMES" && ed.Type != "PRODUCES" {
				continue
			}
			s := fmt.Sprintf("%s -[%s]-> %s", ed.Source, ed.Type, ed.Target)
			if ed.JobMRN != "" {
				s += " via " + ed.JobMRN
			}
			var cols []string
			for _, c := range ed.ColumnLineage {
				from := append([]string(nil), c.From...)
				sort.Strings(from)
				c := strings.Join(from, ",") + " => " + c.To
				cols = append(cols, c)
			}
			sort.Strings(cols)
			if len(cols) > 0 {
				s += " {" + strings.Join(cols, "; ") + "}"
			}
			if !seen[s] {
				seen[s] = true
				edges = append(edges, s)
			}
		}
	}
	sort.Strings(edges)
	return nodes, edges
}

// Edge is a job-level edge as OpenLineageGraph writes it.
func Edge(source, typ, target string) string {
	return fmt.Sprintf("%s -[%s]-> %s", source, typ, target)
}

// ColEdge is a column-level edge as OpenLineageGraph writes it.
func ColEdge(source, target, job string, columns ...string) string {
	sort.Strings(columns)
	return fmt.Sprintf("%s -[DIRECT]-> %s via %s {%s}", source, target, job, strings.Join(columns, "; "))
}

// Same maps each column to itself.
func Same(cols ...string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = c + " => " + c
	}
	return out
}

// RequireEdges fails unless got holds exactly the edges in want.
func RequireEdges(t *testing.T, want, got []string) {
	t.Helper()
	sort.Strings(want)
	missing, extra := diff(want, got), diff(got, want)
	if len(missing) > 0 {
		t.Fatalf("edges missing from Marmot:\n  %s", strings.Join(missing, "\n  "))
	}
	if len(extra) > 0 {
		t.Fatalf("edges Marmot has that the events do not describe:\n  %s", strings.Join(extra, "\n  "))
	}
}

func diff(a, b []string) []string {
	in := map[string]bool{}
	for _, s := range b {
		in[s] = true
	}
	var out []string
	for _, s := range a {
		if !in[s] {
			out = append(out, s)
		}
	}
	return out
}

func tail(b []byte, n int) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
