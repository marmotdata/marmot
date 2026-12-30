//go:build e2e

// Package proxmox runs the proxmox plugin through Marmot against a fake of the Proxmox VE API that this test serves from fixture/api.json over HTTPS, with a certificate nothing trusts. It checks that the fingerprint has to be confirmed first, what lands against expected.json, that no planted secret does, that a second run changes nothing, that a node that is off and a removed guest are handled as the README says, that a guest is linked once its Docker host exists, that the tools read what the fake says and change what they are asked to, and that the watcher tells of a guest that goes down.
package proxmox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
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
	// canary is what fixture/api.json plants in notes, cloud-init settings, environments, serial numbers and task errors.
	canary = "MARMOT_CANARY"
	secret = "11111111-2222-3333-4444-555555555555"
	// toolsToken may start and stop guests and read nothing.
	toolsToken = "root@pam!marmot-tools=99999999-2222-3333-4444-555555555555"
)

var zone = harness.UniqueName("e2e-proxmox")

var fx = harness.NewFixture("proxmox")

type fake struct {
	*httptest.Server
	mu sync.Mutex
	// posts are the changes made.
	posts []string
	data  map[string]json.RawMessage
}

func serve(t *testing.T) *fake {
	t.Helper()
	f := &fake{data: map[string]json.RawMessage{}}
	f.load(t, "fixture/api.json")
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Header.Get("Authorization") == "PVEAPIToken="+toolsToken {
			f.change(t, w, r, path)
			return
		}
		data, ok := f.data[path]
		switch {
		case r.Header.Get("Authorization") != "PVEAPIToken=root@pam!marmot="+secret:
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method != http.MethodGet || !ok:
			t.Errorf("the plugin asked for %s %s, which the fixture does not have", r.Method, r.URL)
			w.WriteHeader(http.StatusNotImplemented)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		}
	}))
	f.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.StartTLS()
	t.Cleanup(f.Close)
	return f
}

// change answers the token for changes: what it may do, the change itself and how its task ended.
func (f *fake) change(t *testing.T, w http.ResponseWriter, r *http.Request, path string) {
	reply := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
	guest, call, isChange := strings.Cut(path, "/status/")
	switch {
	case r.Method == http.MethodGet && path == "/access/permissions":
		where := r.URL.Query().Get("path")
		if where != "/vms/102" {
			reply(map[string]any{})
			return
		}
		reply(map[string]any{where: map[string]int{"VM.PowerMgmt": 1}})
	case r.Method == http.MethodGet && strings.Contains(path, "/tasks/UPID:"):
		reply(map[string]string{"status": "stopped", "exitstatus": "OK"})
	case r.Method == http.MethodPost && isChange && guest == "/nodes/pve1/lxc/102" && (call == "start" || call == "shutdown"):
		f.posts = append(f.posts, call)
		f.setState(t, map[string]string{"start": "running", "shutdown": "stopped"}[call])
		reply("UPID:pve1:0001:0002:6949:vz" + call + ":102:root@pam!marmot-tools:")
	default:
		t.Errorf("the plugin used the token for changes on %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusForbidden)
	}
}

// setState starts or stops the container 102, as its own state and the list of guests give it.
func (f *fake) setState(t testing.TB, state string) {
	f.data["/nodes/pve1/lxc/102/status/current"] = json.RawMessage(`{"status":"` + state + `","uptime":0,"ha":{"managed":0}}`)
	var list []map[string]any
	if err := json.Unmarshal(f.data["/cluster/resources"], &list); err != nil {
		t.Error(err)
	}
	for _, r := range list {
		if r["id"] == "lxc/102" {
			r["status"] = state
		}
	}
	f.data["/cluster/resources"], _ = json.Marshal(list)
}

// load lays a fixture file over what is served and returns how to put back what was there.
func (f *fake) load(t testing.TB, file string) func() {
	t.Helper()
	more := map[string]json.RawMessage{}
	if err := json.Unmarshal(fx.File(t, file), &more); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return f.lay(more)
}

func (f *fake) lay(more map[string]json.RawMessage) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := maps.Clone(f.data)
	maps.Copy(f.data, more)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.data = before
	}
}

func TestProxmox(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	f := serve(t)
	if harness.Breaking() {
		f.load(t, "fixture/break.json")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	config := map[string]any{"host": f.URL, "token": secret, "zone": zone, "tags": []string{"e2e"}}

	// The first connection test shows the fingerprint, and nothing works before it is confirmed.
	type answer struct {
		Result struct {
			Succeeded bool   `json:"succeeded"`
			Error     string `json:"error"`
			Assets    int    `json:"assets"`
		} `json:"result"`
	}
	test := func() answer {
		var out answer
		c.JSON(t, http.MethodPost, "/api/v1/ingestion/test-connection", map[string]any{"plugin_id": "proxmox", "config": config}, http.StatusOK, &out)
		return out
	}
	shown := test().Result
	fingerprint := regexp.MustCompile(`([0-9A-F]{2}:){31}[0-9A-F]{2}`).FindString(shown.Error)
	if shown.Succeeded || fingerprint == "" {
		t.Fatalf("a connection test without a fingerprint answered %+v", shown)
	}
	config["certificate_fingerprint"] = fingerprint
	if got := test().Result; !got.Succeeded || got.Assets != len(want.Assets) {
		t.Fatalf("a connection test with the fingerprint it showed answered %+v", got)
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-proxmox"), "proxmox", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	if first.AssetsCreated != *want.Run.AssetsCreated || first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d assets and %d edges, want %d and %d", first.AssetsCreated, first.LineageCreated, *want.Run.AssetsCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	for _, mrn := range want.MRNs() {
		if body := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, mrn), nil).Body); strings.Contains(body, canary) {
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
	t.Run("NodeOff", func(t *testing.T) {
		// The container 102 has moved to the node since the last run, which only Proxmox's own list tells.
		var list []map[string]any
		if err := json.Unmarshal(f.data["/cluster/resources"], &list); err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			if r["id"] == "lxc/102" {
				r["node"], r["status"] = "pve2", "unknown"
			}
		}
		moved, err := json.Marshal(list)
		if err != nil {
			t.Fatal(err)
		}
		defer f.lay(map[string]json.RawMessage{
			"/cluster/resources": moved,
			"/cluster/status":    json.RawMessage(`[{"type":"cluster","name":"home"},{"type":"node","name":"pve1","online":1},{"type":"node","name":"pve2","online":0}]`),
		})()
		run := c.RunPipeline(t, p.ID, 2*time.Minute)
		harness.RequireSucceeded(t, run)
		if run.AssetsDeleted != 0 || len(run.Warnings) != 1 || !strings.Contains(run.Warnings[0], "The node pve2 is off or out of reach.") {
			t.Errorf("a run while a node is off deleted %d assets and warned %q", run.AssetsDeleted, run.Warnings)
		}
		harness.AssertCatalog(t, c, want)
	})

	t.Run("Tools", func(t *testing.T) {
		testTools(t, f, map[string]any{"host": f.URL, "token": secret, "certificate_fingerprint": fingerprint})
	})

	f.load(t, "fixture/remove.json")
	gone := "mrn://asset/virtual-machine/proxmox@" + zone + "/home.105"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a guest deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)

	// Once something describes the Docker host in the guest, the next run links the two.
	host := "mrn://asset/host/docker@" + zone + "/media"
	c.JSON(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": "media", "mrn": host, "type": "Host", "providers": []string{"Docker"}}, http.StatusCreated, nil)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+c.Resolve(t, host), nil) })
	linked := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, linked)
	guest := "mrn://asset/virtual-machine/proxmox@" + zone + "/home.101"
	if !slices.ContainsFunc(c.Lineage(t, c.Resolve(t, host), 1).Edges, func(e harness.LineageEdge) bool {
		return e.Source == guest && e.Target == host && e.Type == "CONTAINS"
	}) {
		t.Errorf("%s is not linked to %s once that exists", guest, host)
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
func testTools(t *testing.T, f *fake, config map[string]any) {
	plugin, toolcall := build(t, "../../../../plugins/proxmox", "marmot-plugin-proxmox"), build(t, "../lambda/fixture/toolcall", "toolcall")
	type answer struct {
		Plan   *struct{ Precondition string }
		Result struct {
			Output  map[string]any
			Summary string
			Undo    *struct{ Tool string }
		}
		Event *struct {
			Target struct{ Kind, Name string }
			Facts  map[string]any
		}
		Error string
	}
	// call sends one request to a fresh plugin process and returns the answer, whose error is the refusal if there is one.
	call := func(request map[string]any) answer {
		t.Helper()
		request["binary"], request["config"] = plugin, config
		in, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolcall)
		cmd.Stdin = bytes.NewReader(in)
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("toolcall %v: %v", request, err)
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("an answer shows a planted secret: %s", raw)
		}
		var out answer
		if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte("{\"watching\": true}\n")), &out); err != nil {
			t.Fatalf("toolcall answered %s: %v", raw, err)
		}
		return out
	}
	request := func(tool string, params map[string]any, precondition string) map[string]any {
		return map[string]any{"tool": tool, "params": params, "precondition": precondition, "identity": "user:e2e@example.com", "origin": "task_run:e2e"}
	}
	read := func(tool string, params map[string]any) map[string]any {
		t.Helper()
		got := call(map[string]any{"op": "execute", "request": request(tool, params, "")})
		if got.Error != "" {
			t.Fatalf("%s: %s", tool, got.Error)
		}
		return got.Result.Output
	}

	guest := read("guest_status", map[string]any{"name": "docker"})
	inJob, _ := guest["in_backup_job"].(bool)
	if guest["state"] != "running" || guest["host_name"] != "media" || guest["guest_agent"] != "answers" || !inJob || !strings.Contains(fmt.Sprint(guest["not_read"]), "the backups themselves") {
		t.Errorf("guest_status: %v", guest)
	}
	node := read("node_status", map[string]any{"name": "pve1"})
	if problems, _ := json.Marshal(node["problems"]); string(problems) != `["pve1: the storage nas is 95% full","pve1: the ZFS pool rpool is DEGRADED"]` {
		t.Errorf("node_status problems: %s", problems)
	}
	tasks, _ := read("recent_tasks", nil)["tasks"].([]any)
	if len(tasks) != 1 || tasks[0].(map[string]any)["about"] != "dns (102)" || tasks[0].(map[string]any)["problem"] != "something took too long to answer or was in use" {
		t.Errorf("recent_tasks: %v", tasks)
	}

	// Without a second token nothing can be changed, and with one only what Proxmox lets it.
	defer f.lay(nil)()
	plan := func(tool, name string) answer {
		return call(map[string]any{"op": "plan", "request": request(tool, map[string]any{"name": name}, "")})
	}
	if got := plan("stop_guest", "102"); !strings.Contains(got.Error, "need a second API token") {
		t.Errorf("a change without a token for it gives %+v", got)
	}
	// Where the test runs is no guest of this Proxmox, which the plugin can't always tell.
	config["tools"] = map[string]any{"token": toolsToken, "marmot_guest": "-"}
	if got := plan("stop_guest", "docker"); !strings.Contains(got.Error, "may not change docker (101)") {
		t.Errorf("a change the token has no right to gives %+v", got)
	}
	for _, step := range [][3]string{{"stop_guest", "is shut down", "start_guest"}, {"start_guest", "runs", "stop_guest"}} {
		p := plan(step[0], "102")
		if p.Error != "" {
			t.Fatalf("planning %s: %s", step[0], p.Error)
		}
		got := call(map[string]any{"op": "execute", "request": request(step[0], map[string]any{"name": "102"}, p.Plan.Precondition)})
		if got.Error != "" || !strings.Contains(got.Result.Summary, step[1]) || got.Result.Undo == nil || got.Result.Undo.Tool != step[2] {
			t.Errorf("%s: %+v", step[0], got)
		}
	}
	if !slices.Equal(f.posts, []string{"shutdown", "start"}) {
		t.Errorf("Proxmox was asked for %v", f.posts)
	}

	// The container goes down under the watch and no task says why.
	stop := time.AfterFunc(15*time.Second, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.setState(t, "stopped")
	})
	defer stop.Stop()
	got := call(map[string]any{"op": "watch", "trigger": "guest_trouble", "params": map[string]any{"for_minutes": 1}, "timeout_seconds": 150})
	if got.Event == nil || got.Event.Target.Kind != "proxmox/guest" || got.Event.Target.Name != "102" || got.Event.Facts["condition"] != "stopped" || got.Event.Facts["guest"] != "dns" {
		t.Errorf("the watcher says %+v", got)
	}
}
