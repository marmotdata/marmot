//go:build e2e

// Package unraid runs the unraid plugin through Marmot against a fake of Unraid's API that this test serves from fixture/server.json. It checks what lands against expected.json, that no planted secret does, that a second run changes nothing, that a run warns about a service that is off and keeps what was known of it, that a part left out isn't needed, that the server is linked to its Docker host once that exists, that a removed container goes and that the tools answer.
package unraid

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

const (
	// canary is what fixture/server.json plants as commands, labels, comments, serial numbers and tokens.
	canary = "MARMOT_CANARY"
	key    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

var zone = harness.UniqueName("e2e-unraid")

var fx = harness.NewFixture("unraid")

var question = regexp.MustCompile(`^query (\w+) \{`)

type fake struct {
	*httptest.Server
	mu   sync.Mutex
	data map[string]json.RawMessage
	// off are the questions whose service isn't running.
	off []string
}

func serve(t *testing.T) *fake {
	t.Helper()
	f := &fake{data: map[string]json.RawMessage{}}
	f.load(t, "fixture/server.json")
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		m := question.FindStringSubmatch(body.Query)
		if r.Method != http.MethodPost || r.URL.Path != "/graphql" || m == nil || f.data[m[1]] == nil {
			t.Errorf("the plugin asked for %s %s %s, which the fixture does not have", r.Method, r.URL, body.Query)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Header.Get("x-api-key") != key:
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"API key validation failed","extensions":{"code":"UNAUTHENTICATED"}}]}`))
		case slices.Contains(f.off, m[1]):
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"Failed to retrieve VM domains: VMs are not available","path":["` + canary + `"]}]}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": f.data[m[1]]})
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// load lays a fixture file over what is served.
func (f *fake) load(t testing.TB, file string) {
	t.Helper()
	more := map[string]json.RawMessage{}
	if err := json.Unmarshal(fx.File(t, file), &more); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.Copy(f.data, more)
}

func (f *fake) turnOff(questions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.off = questions
}

func TestUnraid(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	f := serve(t)
	if harness.Breaking() {
		f.load(t, "fixture/break.json")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	config := map[string]any{"host": f.URL, "api_key": key, "zone": zone, "tags": []string{"e2e"}}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-unraid"), "unraid", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	if first.AssetsCreated != *want.Run.AssetsCreated || first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d assets and %d edges, want %d and %d", first.AssetsCreated, first.LineageCreated, *want.Run.AssetsCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	for _, mrn := range want.MRNs() {
		if body := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, mrn), nil).Body); strings.Contains(body, canary) || strings.Contains(body, key) {
			t.Errorf("a planted secret is in the catalog on %s", mrn)
		}
	}
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertCatalog(t, c, want)

	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	t.Run("ServiceOff", func(t *testing.T) {
		defer f.turnOff()
		for _, tc := range []struct {
			off  []string
			says []string
		}{
			{[]string{"MarmotVMs"}, []string{"VM Manager isn't running"}},
			{[]string{"MarmotShares", "MarmotContainers"}, []string{"The shares can't be read", "The containers can't be read"}},
		} {
			f.turnOff(tc.off...)
			run := c.RunPipeline(t, p.ID, 2*time.Minute)
			harness.RequireSucceeded(t, run)
			said := strings.Join(run.Warnings, "\n")
			for _, s := range tc.says {
				if !strings.Contains(said, s) {
					t.Errorf("a run with %v off warned %q, want %q in it", tc.off, said, s)
				}
			}
			if run.AssetsCreated != 0 || run.AssetsDeleted != 0 || strings.Contains(said, canary) {
				t.Errorf("a run with %v off created %d and removed %d and warned %q", tc.off, run.AssetsCreated, run.AssetsDeleted, said)
			}
			harness.AssertCatalog(t, c, want)
		}

		f.turnOff("MarmotVMs")
		less := maps.Clone(config)
		less["leave_out"], less["zone"] = []string{"vms"}, zone+"-less"
		q := c.CreatePipeline(t, harness.UniqueName("e2e-unraid-less"), "unraid", less)
		defer c.DeletePipeline(t, q.ID)
		without := c.RunPipeline(t, q.ID, 2*time.Minute)
		harness.RequireSucceeded(t, without)
		if len(without.Warnings) != 0 {
			t.Errorf("a run that leaves virtual machines out warned %q", without.Warnings)
		}
		if without.AssetsCreated != len(want.Assets)-1 {
			t.Errorf("a run that leaves virtual machines out created %d assets, want %d", without.AssetsCreated, len(want.Assets)-1)
		}
	})

	t.Run("Tools", func(t *testing.T) { testTools(t, f) })

	f.load(t, "fixture/remove.json")
	gone := "mrn://asset/container/docker@" + zone + "/tower.backup"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a container deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)

	// Once something describes the machine as a Docker host, the next run links the two.
	host := "mrn://asset/host/docker@" + zone + "/tower"
	c.JSON(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": "Tower", "mrn": host, "type": "Host", "providers": []string{"Docker"}}, http.StatusCreated, nil)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+c.Resolve(t, host), nil) })
	linked := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, linked)
	server := "mrn://asset/server/unraid@" + zone + "/tower"
	if !slices.ContainsFunc(c.Lineage(t, c.Resolve(t, host), 1).Edges, func(e harness.LineageEdge) bool {
		return e.Source == server && e.Target == host && e.Type == "CONTAINS"
	}) {
		t.Errorf("%s is not linked to %s once that exists", server, host)
	}
}

func build(t *testing.T, dir, name string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path(dir)
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", name, err, b)
	}
	return out
}

// testTools reads through the plugin protocol with the lambda fixture's toolcall, which drives any plugin binary, because the OSS server has no endpoint for a tool.
func testTools(t *testing.T, f *fake) {
	plugin, toolcall := build(t, "../../../../plugins/unraid", "marmot-plugin-unraid"), build(t, "../lambda/fixture/toolcall", "toolcall")
	for _, tc := range []struct {
		tool, summary string
		params        map[string]any
	}{
		{"array_status", "disk1 has 4 errors", nil},
		{"container_status", "1 of 2 containers are running, 1 with an update. backup starts by itself with the server but is exited now", nil},
		{"container_status", "plex is running, healthy", map[string]any{"name": "plex"}},
		{"share_usage", "Nothing is nearly full", nil},
		{"share_usage", "media has 2.0 TB free, and the disks it may use are 50% full", map[string]any{"name": "media"}},
	} {
		in, err := json.Marshal(map[string]any{
			"binary": plugin, "op": "execute", "config": map[string]any{"host": f.URL, "api_key": key},
			"request": map[string]any{"tool": tc.tool, "params": tc.params, "identity": "user:e2e@example.com", "origin": "task_run:e2e"},
		})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolcall)
		cmd.Stdin = bytes.NewReader(in)
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("toolcall %s: %v", tc.tool, err)
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("an answer shows a planted secret: %s", raw)
		}
		var answer struct {
			Result struct{ Summary string }
			Error  string
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Error != "" || answer.Result.Summary != tc.summary {
			t.Errorf("%s answered %s: %v, want %q", tc.tool, raw, err, tc.summary)
		}
	}
}
