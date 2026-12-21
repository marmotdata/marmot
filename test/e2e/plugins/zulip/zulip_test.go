//go:build e2e

// Package zulip runs the zulip plugin through Marmot against a WireMock fake of the Zulip REST API v1, built from Zulip's published OpenAPI description and reached through the stack's fail-closed HTTPS proxy at https://acme.zulipchat.com. It checks what lands against expected.json, that discovery never reads a message (the fixture maps no message endpoint, so a read would hit the proxy's catch-all) and that no email address, phone number or subscriber list reaches the catalog, that a second run changes nothing, that send_message and delete_message plan and execute over the plugin protocol with fixture/toolcall and a direct message is never deleted, that a run with Zulip unreachable withdraws nothing and that a channel the bot leaves is removed.
package zulip

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-zulip")

var fx = harness.NewFixture("zulip")

const (
	host   = "acme.zulipchat.com"
	email  = "marmot-bot@acme.zulipchat.com"
	apiKey = "e2e-zulip-api-key"
)

// traps are values the fixture's answers carry that the plugin must drop; none may reach the catalog.
var traps = []string{"e2e-trap@private.example", "7946 0000", "Europe/London", "America/New_York", "E2E-TRAP-DM", "subscribers", "#e79ab5"}

func pipelineConfig() map[string]any {
	return map[string]any{"url": "https://" + host, "email": email, "api_key": apiKey, "include_private": true}
}

func TestZulip(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	cfg := pipelineConfig()
	cfg["zone"], cfg["tags"] = zone, []string{"e2e"}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-zulip"), "zulip", cfg)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, first, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	assertNoTraps(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	t.Run("Tools", func(t *testing.T) { testTools(t, px) })

	// Source down: with Zulip unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: the bot leaves doomed; its asset goes with its edge, and the organization stays.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := `mrn://asset/channel/zulip@` + zone + `/"` + host + `".18`
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after the bot left a channel deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}

// assertNoTraps reads every expected asset as Marmot serves it and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		r := c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reading asset %s: status %d", a.MRN, r.Status)
		}
		for _, trap := range traps {
			if strings.Contains(string(r.Body), trap) {
				t.Errorf("asset %s carries %q, which the plugin must drop", a.MRN, trap)
			}
		}
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-zulip")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/zulip")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		Precondition string          `json:"precondition"`
		Warnings     []string        `json:"warnings"`
	} `json:"plan"`
	Result *struct {
		After json.RawMessage `json:"after"`
		Undo  *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call runs one plugin call through fixture/toolcall, with the plugin reaching the fake through the stack's proxy.
func call(t *testing.T, px *harness.Proxy, binary string, config map[string]any, op string, request any) toolAnswer {
	t.Helper()
	env := map[string]string{"HTTPS_PROXY": px.URL, "https_proxy": px.URL, "SSL_CERT_FILE": px.CAFile}
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "env": env, "op": op, "request": request})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = fx.Path("fixture/toolcall")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture/toolcall %s: %v\n%s", op, err, stderr.String())
	}
	var a toolAnswer
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("fixture/toolcall %s answered %s: %v", op, out, err)
	}
	return a
}

func toolRequest(tool string, params map[string]any, precondition string) map[string]any {
	return map[string]any{"tool": tool, "params": params, "identity": "e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

// receipt is the plugin's delete receipt for a plain message, written out again here so the test can show that even a valid receipt never deletes a direct message.
func receipt(channelID, messageID string) string {
	k := hmac.New(sha256.New, []byte(apiKey))
	k.Write([]byte("marmot-plugin-zulip message receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte("plain\x00" + channelID + "\x00" + messageID))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// testTools refuses a post outside tools.channels, plans and executes send_message against the fake (whose mapping checks the form the post sends, with the wildcard mention broken and the footer added), refuses a stale plan, deletes the message through the undo it returned and gets the text back as the delete's undo, and refuses to delete a direct message the bot sent. The fake maps no delete of the direct message, so an attempt would also fail RequireAllMatched.
func testTools(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	config := pipelineConfig()
	config["tools"] = map[string]any{"channels": []string{"#sales"}}
	params := map[string]any{"channel": "#sales", "topic": "Daily sales", "text": "Figures are in, @**all**"}

	denied := call(t, px, binary, config, "plan", toolRequest("send_message", map[string]any{"channel": "#leadership", "text": "x"}, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("send_message outside tools.channels answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	plan := call(t, px, binary, config, "plan", toolRequest("send_message", params, ""))
	if plan.Error != "" {
		t.Fatalf("planning send_message: %s", plan.Error)
	}
	if plan.Plan.Target != "#sales" || plan.Plan.Precondition != "channel:12:sales" {
		t.Errorf("plan target %q precondition %q, want #sales and channel:12:sales", plan.Plan.Target, plan.Plan.Precondition)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("send_message", params, "channel:99:sales"))
	if stale.Code != "FailedPrecondition" {
		t.Errorf("send_message on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	sent := call(t, px, binary, config, "execute", toolRequest("send_message", params, plan.Plan.Precondition))
	if sent.Error != "" {
		t.Fatalf("send_message: %s", sent.Error)
	}
	if string(sent.Result.After) != `{"channel_id":"12","message_id":"7001"}` {
		t.Errorf("send_message after %s, want the channel and message IDs", sent.Result.After)
	}
	undo := sent.Result.Undo
	if undo == nil || undo.Tool != "delete_message" || undo.Params["message_id"] != "7001" || undo.Params["receipt"] != receipt("12", "7001") {
		t.Fatalf("send_message undo %+v, want delete_message of 7001 with its receipt", undo)
	}

	delPlan := call(t, px, binary, config, "plan", toolRequest(undo.Tool, undo.Params, ""))
	if delPlan.Error != "" {
		t.Fatalf("planning delete_message: %s", delPlan.Error)
	}
	if len(delPlan.Plan.Warnings) != 0 || string(delPlan.Plan.Before) != `{"text":"Figures are in, @**all**"}` {
		t.Errorf("delete plan before %s warnings %v, want the text and no warning", delPlan.Plan.Before, delPlan.Plan.Warnings)
	}
	deleted := call(t, px, binary, config, "execute", toolRequest(undo.Tool, undo.Params, delPlan.Plan.Precondition))
	if deleted.Error != "" {
		t.Fatalf("delete_message: %s", deleted.Error)
	}
	if u := deleted.Result.Undo; u == nil || u.Tool != "send_message" || u.Params["text"] != "Figures are in, @**all**" || u.Params["topic"] != "Daily sales" || u.Params["channel"] != "#sales" {
		t.Errorf("delete_message undo %+v, want the message posted again", deleted.Result.Undo)
	}

	dm := call(t, px, binary, config, "plan", toolRequest("delete_message", map[string]any{"channel_id": "12", "message_id": "7002", "receipt": receipt("12", "7002")}, ""))
	if dm.Code != "PermissionDenied" {
		t.Errorf("delete_message of a direct message answered %q (%s), want PermissionDenied", dm.Code, dm.Error)
	}
	if strings.Contains(dm.Error, "E2E-TRAP-DM") {
		t.Errorf("the refusal carries the direct message's text: %s", dm.Error)
	}
	px.RequireAllMatched(t, host)
}
