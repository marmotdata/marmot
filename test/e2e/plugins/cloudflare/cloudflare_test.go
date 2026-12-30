//go:build e2e

// Package cloudflare runs the cloudflare plugin through Marmot against a fake of Cloudflare's API that this test serves from fixture/api.json. It checks what lands against expected.json, that no planted secret does, that a second run changes nothing, that a run without a permission warns and keeps what was known of that part, that a part left out needs no permission, that a name no longer published goes and that both tools answer.
package cloudflare

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

const (
	// canary is what fixture/api.json plants as tunnel tokens, application secrets, passwords in addresses, people and notes.
	canary = "MARMOT_CANARY"
	token  = "cfut_0123456789abcdefghijABCDEFGHIJ0123456789e2e"
	access = "/accounts/699d98642c564d2e855e9661899b7252/access/apps"
	home   = "c1744f8b-faa1-48a4-9e5c-02ac921467fa"
	routes = "/accounts/699d98642c564d2e855e9661899b7252/cfd_tunnel/" + home + "/configurations"
)

var zone = harness.UniqueName("e2e-cloudflare")

var fx = harness.NewFixture("cloudflare")

type fake struct {
	*httptest.Server
	mu   sync.Mutex
	data map[string]json.RawMessage
	// refused is the path the token has no permission for.
	refused string
}

func serve(t *testing.T) *fake {
	t.Helper()
	f := &fake{data: map[string]json.RawMessage{}}
	f.load(t, "fixture/api.json")
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		data, ok := f.data[r.URL.Path]
		if r.Method != http.MethodGet || !ok {
			t.Errorf("the plugin asked for %s %s, which the fixture does not have", r.Method, r.URL)
		}
		if !ok || r.URL.Path == f.refused || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error ` + canary + `"}],"messages":[],"result":null}`))
			return
		}
		answer := map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": data}
		var items []json.RawMessage
		if json.Unmarshal(data, &items) == nil {
			answer["result_info"] = map[string]int{"page": 1, "per_page": 50, "count": len(items), "total_count": len(items)}
		}
		_ = json.NewEncoder(w).Encode(answer)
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

func (f *fake) refuse(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused = path
}

func TestCloudflare(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	f := serve(t)
	if harness.Breaking() {
		f.load(t, "fixture/break.json")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	config := map[string]any{"api_token": token, "api_url": f.URL, "zone": zone, "tags": []string{"e2e"}}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-cloudflare"), "cloudflare", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	if first.AssetsCreated != *want.Run.AssetsCreated || first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d assets and %d edges, want %d and %d", first.AssetsCreated, first.LineageCreated, *want.Run.AssetsCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	for _, mrn := range want.MRNs() {
		if body := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, mrn), nil).Body); strings.Contains(body, canary) || strings.Contains(body, token) {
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

	t.Run("MissingPermission", func(t *testing.T) {
		defer f.refuse("")
		for path, says := range map[string]string{access: "Access: Apps and Policies Read", routes: "Cloudflare Tunnel Read"} {
			f.refuse(path)
			run := c.RunPipeline(t, p.ID, 2*time.Minute)
			harness.RequireSucceeded(t, run)
			if run.AssetsCreated != 0 || run.AssetsDeleted != 0 || len(run.Warnings) != 1 || !strings.Contains(run.Warnings[0], says) || strings.Contains(run.Warnings[0], canary) {
				t.Errorf("a run without %s created %d and removed %d and warned %q", says, run.AssetsCreated, run.AssetsDeleted, run.Warnings)
			}
			for _, mrn := range want.MRNs() {
				c.Resolve(t, mrn)
			}
			f.refuse("")
			back := c.RunPipeline(t, p.ID, 2*time.Minute)
			harness.RequireSucceeded(t, back)
			if back.AssetsCreated != 0 || back.LineageCreated != 0 || len(back.Warnings) != 0 {
				t.Errorf("the run after one without %s created %d assets and %d edges and warned %q, so something was not kept", says, back.AssetsCreated, back.LineageCreated, back.Warnings)
			}
			harness.AssertCatalog(t, c, want)
		}

		f.refuse(access)
		less := maps.Clone(config)
		less["leave_out"], less["zone"] = []string{"access"}, zone+"-less"
		q := c.CreatePipeline(t, harness.UniqueName("e2e-cloudflare-less"), "cloudflare", less)
		defer c.DeletePipeline(t, q.ID)
		without := c.RunPipeline(t, q.ID, 2*time.Minute)
		harness.RequireSucceeded(t, without)
		if without.AssetsCreated != len(want.Assets)-1 {
			t.Errorf("a run that leaves Access out created %d assets, want %d", without.AssetsCreated, len(want.Assets)-1)
		}
	})

	t.Run("Tools", func(t *testing.T) { testTools(t, f) })

	f.load(t, "fixture/remove.json")
	gone := []string{"mrn://asset/tunnel-route/cloudflare@" + zone + "/" + home + ".\"books.example.com\"", "mrn://asset/dns-record/cloudflare@" + zone + "/\"example.com\".\"books.example.com\".cname"}
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after a name was unpublished deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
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
	plugin, toolcall := build(t, "../../../../plugins/cloudflare", "marmot-plugin-cloudflare"), build(t, "../lambda/fixture/toolcall", "toolcall")
	read := func(tool string, params map[string]any, out any) string {
		t.Helper()
		in, err := json.Marshal(map[string]any{
			"binary": plugin, "op": "execute", "config": map[string]any{"api_token": token, "api_url": f.URL},
			"request": map[string]any{"tool": tool, "params": params, "identity": "user:e2e@example.com", "origin": "task_run:e2e"},
		})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolcall)
		cmd.Stdin = bytes.NewReader(in)
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("toolcall %s: %v", tool, err)
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("an answer shows a planted secret: %s", raw)
		}
		var answer struct {
			Result struct {
				Output  json.RawMessage
				Summary string
			}
			Error string
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Error != "" {
			t.Fatalf("%s answered %s: %v", tool, raw, err)
		}
		if err := json.Unmarshal(answer.Result.Output, out); err != nil {
			t.Fatalf("%s returned %s: %v", tool, answer.Result.Output, err)
		}
		return answer.Result.Summary
	}

	var name struct {
		Who    string `json:"who_can_reach"`
		Tunnel struct {
			Name    string   `json:"name"`
			State   string   `json:"state"`
			LeadsTo []string `json:"leads_to"`
		} `json:"tunnel"`
	}
	read("name_status", map[string]any{"name": "https://photos.example.com/"}, &name)
	if name.Who != "only who Access lets in" || name.Tunnel.Name != "home" || name.Tunnel.State != "healthy" || len(name.Tunnel.LeadsTo) != 1 || name.Tunnel.LeadsTo[0] != "http://immich:2283" {
		t.Errorf("name_status: %+v", name)
	}

	var all struct {
		Names []struct {
			Name string `json:"name"`
			Who  string `json:"who_can_reach"`
			Note string `json:"note"`
		} `json:"names"`
		Problems []string `json:"problems"`
		NotRead  []string `json:"not_read"`
	}
	summary := read("exposure", nil, &all)
	if summary != "3 of 4 names are open to anyone, in full or in part" || len(all.Names) != 4 || all.Names[3].Name != "photos.example.com" || all.Names[2].Note == "" || len(all.Problems) != 1 || len(all.NotRead) != 0 {
		t.Errorf("exposure: %s %+v", summary, all)
	}

	f.refuse(access)
	defer f.refuse("")
	read("exposure", nil, &all)
	if len(all.NotRead) != 1 || !strings.Contains(all.NotRead[0], "Access: Apps and Policies Read") {
		t.Errorf("exposure without the permission to read Access: %+v", all)
	}
}
