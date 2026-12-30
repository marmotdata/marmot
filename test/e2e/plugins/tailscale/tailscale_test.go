//go:build e2e

// Package tailscale runs the tailscale plugin through Marmot against a fake of the Tailscale API that this test serves from fixture/. It checks what lands against expected.json, that no planted secret does, that a second run changes nothing, that a credential with too few or too many rights is handled as the README says, that a device is linked once its machine is described and that the tools read what the fake says without changing anything.
package tailscale

import (
	"bytes"
	"encoding/json"
	"io"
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
	// canary is what the fixture plants in device keys, serial numbers, comments, application settings and errors.
	canary = "MARMOT_CANARY"
	secret = "tskey-client-kTEST1CNTRL-secret"
	bearer = "tskey-api-kTEST2CNTRL-token"
	scopes = "devices:core:read devices:posture_attributes:read policy_file:read"
)

var zone = harness.UniqueName("e2e-tailscale")

var fx = harness.NewFixture("tailscale")

type fake struct {
	*httptest.Server
	mu      sync.Mutex
	devices []byte
	scope   string
}

func (f *fake) set(devices []byte, scope string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices, f.scope = devices, scope
}

func serve(t *testing.T) *fake {
	t.Helper()
	f := &fake{devices: fx.File(t, "fixture/devices.json"), scope: scopes}
	policy := fx.File(t, "fixture/policy.hujson")
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		call := r.Method + " " + strings.TrimPrefix(r.URL.RequestURI(), "/api/v2/")
		answer := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		if call == "POST oauth/token" {
			if !strings.Contains(string(body), "client_id=kTEST1CNTRL&client_secret="+secret) {
				answer(http.StatusUnauthorized, map[string]string{"message": canary})
				return
			}
			answer(http.StatusOK, map[string]any{"access_token": bearer, "token_type": "Bearer", "expires_in": 3600, "scope": f.scope})
			return
		}
		mayPolicy := f.scope == "all" || strings.Contains(f.scope, "policy_file:read")
		switch {
		case r.Header.Get("Authorization") != "Bearer "+bearer:
			answer(http.StatusUnauthorized, map[string]string{"message": canary})
		case call == "GET tailnet/-/devices?fields=all":
			answer(http.StatusOK, map[string]any{"devices": json.RawMessage(f.devices)})
		case strings.HasPrefix(r.URL.Path, "/api/v2/tailnet/-/acl") && !mayPolicy:
			answer(http.StatusForbidden, map[string]string{"message": canary})
		case call == "GET tailnet/-/acl":
			w.Header().Set("Etag", `"e0b2816b418b3f26"`)
			_, _ = w.Write(policy)
		case call == "GET tailnet/-/settings":
			answer(http.StatusOK, map[string]any{"aclsExternallyManagedOn": false, "aclsExternalLink": ""})
		case call == "POST tailnet/-/acl/validate":
			// Of the two people only Ada may reach the server on 443.
			if text := string(body); strings.HasPrefix(text, "[") && !strings.Contains(text, "ada@example.com") || strings.Contains(text, "tag:server:9999") {
				answer(http.StatusOK, map[string]any{"message": "test(s) failed", "data": []any{map[string]any{"user": "ada@example.com", "errors": []string{`address "tag:server:9999": want: Accept, got: Drop`}}}})
			}
		default:
			t.Errorf("the plugin asked for %s, which it may not", call)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestTailscale(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	f := serve(t)
	all := f.devices
	if harness.Breaking() {
		f.set(fx.File(t, "fixture/break.json"), scopes)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	config := map[string]any{"client_id": "kTEST1CNTRL", "client_secret": secret, "api_url": f.URL, "zone": zone, "tags": []string{"e2e"}}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-tailscale"), "tailscale", config)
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
	body := func(mrn string) string {
		return string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, mrn), nil).Body)
	}
	for _, mrn := range want.MRNs() {
		if text := body(mrn); strings.Contains(text, canary) || strings.Contains(text, "tskey-") {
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

	tailnet := "mrn://asset/tailnet/tailscale@" + zone + "/tail1a2b3c.ts.net"
	t.Run("Rights", func(t *testing.T) {
		defer func() { f.set(all, scopes); run() }()
		f.set(all, "devices:core:read")
		r := run()
		if r.AssetsDeleted != 0 {
			t.Errorf("a run without the right to the policy removed %d assets", r.AssetsDeleted)
		}
		var got struct {
			Warnings []string `json:"warnings"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/ingestion/runs/"+r.ID, nil, http.StatusOK, &got)
		if text := strings.Join(got.Warnings, " "); !strings.Contains(text, "lacks the scope policy_file:read") {
			t.Errorf("the run doesn't warn which right is missing: %s", text)
		}
		harness.AssertCatalog(t, c, want)
		f.set(all, "all")
		run()
		if text := body(tailnet); !strings.Contains(text, "can change your tailnet (all)") {
			t.Errorf("the tailnet doesn't warn of too many rights: %s", text)
		}
	})

	t.Run("Tools", func(t *testing.T) {
		testTools(t, map[string]any{"client_id": "kTEST1CNTRL", "client_secret": secret, "api_url": f.URL})
	})

	f.set(fx.File(t, "fixture/remove.json"), scopes)
	gone := "mrn://asset/device/tailscale@" + zone + "/nlaptop1cntrl"
	if r := run(); r.AssetsDeleted != 1 {
		t.Errorf("run after removing a device deleted %d assets, want 1", r.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)

	// Once something describes the machine a device runs on, the next run links the two.
	host, device := "mrn://asset/host/docker@"+zone+"/media", "mrn://asset/device/tailscale@"+zone+"/nnas1cntrl"
	c.JSON(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": "media", "mrn": host, "type": "Host", "providers": []string{"Docker"}}, http.StatusCreated, nil)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+c.Resolve(t, host), nil) })
	run()
	if !slices.ContainsFunc(c.Lineage(t, c.Resolve(t, host), 1).Edges, func(e harness.LineageEdge) bool {
		return e.Source == host && e.Target == device && e.Type == "DEPENDS_ON"
	}) {
		t.Errorf("%s is not linked to %s once that exists", device, host)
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
	plugin, toolcall := build(t, "../../../../plugins/tailscale", "marmot-plugin-tailscale"), build(t, "../lambda/fixture/toolcall", "toolcall")
	read := func(tool string, params map[string]any) string {
		t.Helper()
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
		if bytes.Contains(raw, []byte(canary)) || bytes.Contains(raw, []byte("tskey-")) {
			t.Errorf("%s shows a planted secret: %s", tool, raw)
		}
		var answer struct {
			Result struct{ Output json.RawMessage }
			Error  string
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Error != "" {
			t.Fatalf("%s answered %s (%v)", tool, raw, err)
		}
		return string(answer.Result.Output)
	}
	has := func(what, answer string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(answer, p) {
				t.Errorf("%s lacks %s: %s", what, p, answer)
			}
		}
	}

	has("device_status", read("device_status", map[string]any{"name": "nas", "from": "phone", "port": 443}), `"state":"online"`, `"key_expires":"never"`, `"allowed":"yes"`)
	has("device_status", read("device_status", map[string]any{"name": "nas", "from": "laptop", "port": 443}), `"allowed":"no"`)
	has("tailnet_health", read("tailnet_health", nil), `"keys_expired":{"count":1,"devices":[{"name":"phone"`, `"need_an_update":{"count":1`, `"routes_waiting":{"count":1`)
	policy := string(fx.File(t, "fixture/policy.hujson"))
	has("check_policy_change", read("check_policy_change", map[string]any{"policy": strings.Replace(policy, `, "printer:631"`, "", 1)}), `"result":"accepted"`, `"added_rules":["group:family can reach tag:server:443"]`)
	has("check_policy_change", read("check_policy_change", map[string]any{"policy": strings.Replace(policy, `"tag:server:443"]}],`, `"tag:server:9999"]}],`, 1)}), `"result":"refused"`, "a test says ada@example.com must reach tag:server:9999, and it can't")
}
