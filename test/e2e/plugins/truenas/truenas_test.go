//go:build e2e

// Package truenas runs the truenas plugin through Marmot against a fake of TrueNAS's API that this test serves from fixture/nas.json. It checks what lands against expected.json, that no planted secret does, that a second run changes nothing, that a part the key may not read, a stopped apps service and an offline pool give a warning and remove nothing, that an unknown certificate is refused before the key is sent, that an app is linked to its Docker project once that is described and that the tools read what the fake says.
package truenas

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

const (
	// canary is what the fixture plants in serial numbers, descriptions, notes, app settings, a display password and errors.
	canary = "MARMOT_CANARY"
	apiKey = "1-MARMOTKEYabcdefghijklmnopqrstuvwxyz"
)

var zone = harness.UniqueName("e2e-truenas")

var fx = harness.NewFixture("truenas")

type fake struct {
	*httptest.Server
	mu      sync.Mutex
	answers map[string]json.RawMessage
	refused string
	calls   int
}

func (f *fake) set(method, answer string) (restore func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := f.answers[method]
	f.answers[method] = json.RawMessage(answer)
	return func() { f.set(method, string(before)) }
}

func (f *fake) refuse(method string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused = method
}

func (f *fake) seen() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func serve(t *testing.T) *fake {
	t.Helper()
	f := &fake{}
	if err := json.Unmarshal(fx.File(t, "fixture/nas.json"), &f.answers); err != nil {
		t.Fatal(err)
	}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/current" {
			t.Errorf("the plugin opened %s", r.URL.Path)
			return
		}
		conn, err := upgrade(w, r)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		signedIn := false
		for {
			text, err := conn.read()
			if err != nil {
				return
			}
			var call struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(text, &call); err != nil {
				t.Errorf("the plugin sent %s", text)
				return
			}
			reply := map[string]any{"jsonrpc": "2.0", "id": call.ID}
			f.mu.Lock()
			f.calls++
			answer, known := f.answers[call.Method]
			switch {
			case call.Method == "auth.login_ex":
				signedIn = strings.Contains(string(call.Params), `"`+apiKey+`"`) && strings.Contains(string(call.Params), `"API_KEY_PLAIN"`)
				reply["result"] = map[string]any{"response_type": map[bool]string{true: "SUCCESS", false: "AUTH_ERR"}[signedIn], "user_info": map[string]any{"attributes": canary, "privilege": map[string]any{"roles": []string{"READONLY_ADMIN"}}}}
			case !signedIn || call.Method == f.refused:
				reply["error"] = map[string]any{"code": -32001, "message": "Method call error", "data": map[string]any{"errname": "EACCES", "reason": canary}}
			case known:
				reply["result"] = answer
			default:
				t.Errorf("the plugin called %s, which it may not", call.Method)
				reply["error"] = map[string]any{"code": -32601, "message": canary}
			}
			f.mu.Unlock()
			out, err := json.Marshal(reply)
			if err != nil || conn.write(out) != nil {
				return
			}
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestTrueNAS(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	f := serve(t)
	if harness.Breaking() {
		f.set("sharing.smb.query", `[]`)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	sum := sha256.Sum256(f.Certificate().Raw)
	fingerprint := hex.EncodeToString(sum[:])
	config := map[string]any{"host": f.URL, "api_key": apiKey, "certificate_fingerprint": fingerprint, "zone": zone, "tags": []string{"e2e"}}

	t.Run("UnknownCertificate", func(t *testing.T) {
		p := c.CreatePipeline(t, harness.UniqueName("e2e-truenas-cert"), "truenas", map[string]any{"host": f.URL, "api_key": apiKey, "zone": zone})
		defer c.DeletePipeline(t, p.ID)
		r := c.RunPipeline(t, p.ID, 2*time.Minute)
		if r.Status != "failed" || r.ErrorMessage == nil || !strings.Contains(strings.ToLower(strings.ReplaceAll(*r.ErrorMessage, ":", "")), fingerprint) {
			t.Errorf("a run with an unknown certificate ended %s and doesn't show the fingerprint: %v", r.Status, r.ErrorMessage)
		}
		if n := f.seen(); n != 0 {
			t.Errorf("the plugin sent %d calls to a server it doesn't know", n)
		}
	})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-truenas"), "truenas", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := func() *harness.JobRun {
		t.Helper()
		r := c.RunPipeline(t, p.ID, 2*time.Minute)
		harness.RequireSucceeded(t, r)
		return r
	}
	first := run()
	harness.AssertRunAssets(t, c, first, want)
	if first.AssetsCreated != *want.Run.AssetsCreated || first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d assets and %d edges, want %d and %d", first.AssetsCreated, first.LineageCreated, *want.Run.AssetsCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	for _, mrn := range want.MRNs() {
		if text := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, mrn), nil).Body); strings.Contains(text, canary) || strings.Contains(text, "MARMOTKEY") {
			t.Errorf("a planted secret is in the catalog on %s", mrn)
		}
	}
	if t.Failed() {
		return
	}

	again := run()
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertCatalog(t, c, want)

	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	t.Run("NotRead", func(t *testing.T) {
		warns := func(says string) {
			t.Helper()
			r := run()
			var got struct {
				Warnings []string `json:"warnings"`
			}
			c.JSON(t, http.MethodGet, "/api/v1/ingestion/runs/"+r.ID, nil, http.StatusOK, &got)
			if text := strings.Join(got.Warnings, " "); !strings.Contains(text, says) || strings.Contains(text, canary) {
				t.Errorf("the run doesn't warn %q: %s", says, text)
			}
			if r.AssetsDeleted != 0 {
				t.Errorf("a run that could not read everything deleted %d assets", r.AssetsDeleted)
			}
		}
		f.refuse("vm.query")
		warns("Marmot can't read the virtual machines")
		harness.AssertCatalog(t, c, want)
		f.refuse("")
		restore, empty := f.set("docker.status", `{"status": "STOPPED"}`), f.set("app.query", `[]`)
		warns("the apps service of TrueNAS isn't running")
		harness.AssertCatalog(t, c, want)
		restore()
		empty()
		restore, empty = f.set("pool.query", `[{"name": "tank", "status": "OFFLINE", "healthy": false, "path": "/mnt/tank", "topology": null}]`), f.set("pool.dataset.query", `[]`)
		warns("because the pool is offline")
		for _, name := range []string{"nas.tank.media", "nas.tank.home-assistant"} {
			c.Resolve(t, "mrn://asset/dataset/truenas@"+zone+"/"+name)
		}
		restore()
		empty()
		run()
		harness.AssertCatalog(t, c, want)
	})

	t.Run("Tools", func(t *testing.T) {
		testTools(t, map[string]any{"host": f.URL, "api_key": apiKey, "certificate_fingerprint": fingerprint})
	})

	restore := f.set("sharing.smb.query", `[]`)
	gone := "mrn://asset/share/truenas@" + zone + "/nas.smb.media"
	if r := run(); r.AssetsDeleted != 1 {
		t.Errorf("run after removing a share deleted %d assets, want 1", r.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	restore()

	// Once the Docker plugin describes the project of an app, the next run links the two.
	project, app := "mrn://asset/compose-project/docker@"+zone+`/"nas.example.com".ix-jellyfin`, "mrn://asset/app/truenas@"+zone+"/nas.jellyfin"
	c.JSON(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": "ix-jellyfin", "mrn": project, "type": "Compose Project", "providers": []string{"Docker"}}, http.StatusCreated, nil)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+c.Resolve(t, project), nil) })
	run()
	if !slices.ContainsFunc(c.Lineage(t, c.Resolve(t, project), 1).Edges, func(e harness.LineageEdge) bool {
		return e.Source == app && e.Target == project && e.Type == "CONTAINS"
	}) {
		t.Errorf("%s is not linked to %s once that exists", app, project)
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
func testTools(t *testing.T, config map[string]any) {
	plugin, toolcall := build(t, "../../../../plugins/truenas", "marmot-plugin-truenas"), build(t, "../lambda/fixture/toolcall", "toolcall")
	has := func(tool, name string, parts ...string) {
		t.Helper()
		params := map[string]any{}
		if name != "" {
			params["name"] = name
		}
		in, err := json.Marshal(map[string]any{
			"binary": plugin, "config": config, "op": "execute",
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
		if bytes.Contains(raw, []byte(canary)) || bytes.Contains(raw, []byte("MARMOTKEY")) {
			t.Errorf("%s shows a planted secret: %s", tool, raw)
		}
		var answer struct {
			Result struct{ Output json.RawMessage }
			Error  string
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Error != "" {
			t.Fatalf("%s answered %s (%v)", tool, raw, err)
		}
		for _, p := range parts {
			if !strings.Contains(string(answer.Result.Output), p) {
				t.Errorf("%s lacks %s: %s", tool, p, answer.Result.Output)
			}
		}
	}
	has("nas_health", "", `"text":"Disk sdb has errors"`, `"problem":"can be updated from 1.2.0 to 1.3.0"`, `"items":["tank/home assistant"]`)
	has("pool_status", "tank", `"percent_full":90`, `"celsius":48`, `"checksum_errors":7`)
	has("dataset_usage", "/mnt/tank/media", `"snapshot_bytes":2000`, `"snapshots":14`, `"App jellyfin"`, `"Share Media"`)
	has("app_status", "jellyfin", `"state":"RUNNING"`, `"listens":["30013/tcp"]`)
}
