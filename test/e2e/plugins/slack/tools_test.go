//go:build e2e

package slack

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. The plugin reaches the fake through the stack's proxy, whose fixture/tools mappings match the exact post and delete Slack would receive.

const wordJoiner = "\u2060"

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-slack")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/slack")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

// toolcallBin is fixture/toolcall built by testTools, run directly so a watch that is stopped leaves no go run behind.
var toolcallBin string

func buildToolcall(t *testing.T) {
	t.Helper()
	toolcallBin = filepath.Join(t.TempDir(), "toolcall")
	cmd := exec.Command("go", "build", "-o", toolcallBin, ".")
	cmd.Dir = fx.Path("fixture/toolcall")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building fixture/toolcall: %v\n%s", err, b)
	}
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Before       json.RawMessage `json:"before"`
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
	Event *struct {
		Target struct {
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"target"`
		Facts  map[string]any `json:"facts"`
		Detail string         `json:"detail"`
	} `json:"event"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

func proxyEnv(px *harness.Proxy) map[string]string {
	return map[string]string{"HTTPS_PROXY": px.URL, "https_proxy": px.URL, "SSL_CERT_FILE": px.CAFile}
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, px *harness.Proxy, binary string, config map[string]any, op string, request map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "env": proxyEnv(px), "op": op, "request": request})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(toolcallBin)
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
	return map[string]any{"tool": tool, "params": params, "identity": "user:e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

// watch runs message_posted in fixture/toolcall and returns its first answer.
func watch(t *testing.T, px *harness.Proxy, binary string, config, params map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "env": proxyEnv(px), "op": "watch", "trigger": "message_posted", "params": params, "timeout_seconds": 90})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(toolcallBin)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the watch: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	r := bufio.NewReader(pipe)
	var a toolAnswer
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("the watch ended without an answer: %v\n%s", err, stderr.String())
		}
		if strings.Contains(line, `"watching"`) {
			continue
		}
		if err := json.Unmarshal([]byte(line), &a); err != nil {
			t.Fatalf("the watch answered %s: %v", line, err)
		}
		return a
	}
}

// journalBodies returns the bodies of the requests the proxy received for a Slack method since a time, so the test can read what Slack would have been sent.
func journalBodies(t *testing.T, px *harness.Proxy, since time.Time, method string) []map[string]any {
	t.Helper()
	resp, err := http.Get(px.URL + "/__admin/requests?since=" + url.QueryEscape(since.UTC().Format(time.RFC3339)))
	if err != nil {
		t.Fatalf("reading the proxy journal: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Requests []struct {
			Request struct {
				URL  string `json:"url"`
				Host string `json:"host"`
				Body string `json:"body"`
			} `json:"request"`
		} `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	var bodies []map[string]any
	for _, r := range out.Requests {
		if strings.EqualFold(r.Request.Host, host) && r.Request.URL == "/api/"+method {
			var b map[string]any
			if err := json.Unmarshal([]byte(r.Request.Body), &b); err != nil {
				t.Fatalf("the journal holds a %s body that is not JSON: %q", method, r.Request.Body)
			}
			bodies = append(bodies, b)
		}
	}
	return bodies
}

// testTools refuses posts outside tools.channels and to a channel the pipeline excludes, plans and executes send_message to #general, checks the post the fake received has its mentions broken and the run's footer, deletes it through its undo and gets the text back as the delete's undo, then watches #general for a keyword.
func testTools(t *testing.T, px *harness.Proxy) {
	start := time.Now().Add(-time.Second)
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"token": "xoxb-e2e-token", "exclude_channels": []string{"random"}}

	// Without tools.channels nothing is planned.
	denied := call(t, px, binary, config, "plan", toolRequest("send_message", map[string]any{"channel": "#general", "text": "x"}, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("send_message without tools.channels answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"channels": []string{"#general", "#random"}}
	for ref, code := range map[string]string{
		"#data-eng": "PermissionDenied", // catalogued, but not in tools.channels
		"#random":   "PermissionDenied", // in tools.channels, but the pipeline excludes it
		"#nowhere":  "NotFound",
	} {
		a := call(t, px, binary, config, "plan", toolRequest("send_message", map[string]any{"channel": ref, "text": "x"}, ""))
		if a.Code != code {
			t.Errorf("send_message to %s answered %q (%s), want %s", ref, a.Code, a.Error, code)
		}
	}

	text := "Figures are in, @here <!channel>"
	params := map[string]any{"channel": "#general", "text": text}
	plan := call(t, px, binary, config, "plan", toolRequest("send_message", params, ""))
	if plan.Error != "" {
		t.Fatalf("planning send_message: %s", plan.Error)
	}
	if plan.Plan.Target != "#general" || plan.Plan.Precondition != "channel:C0GENERAL:general" {
		t.Errorf("plan target %q precondition %q, want #general and channel:C0GENERAL:general", plan.Plan.Target, plan.Plan.Precondition)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("send_message", params, "channel:C0OTHER:general"))
	if stale.Code != "FailedPrecondition" {
		t.Errorf("send_message on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	sent := call(t, px, binary, config, "execute", toolRequest("send_message", params, plan.Plan.Precondition))
	if sent.Error != "" {
		t.Fatalf("send_message: %s (%s)", sent.Error, sent.Code)
	}
	if string(sent.Result.After) != `{"channel_id":"C0GENERAL","message_id":"1733300100.000100"}` {
		t.Errorf("send_message after %s, want the channel and message ids", sent.Result.After)
	}

	posts := journalBodies(t, px, start, "chat.postMessage")
	if len(posts) != 1 {
		t.Fatalf("the fake received %d chat.postMessage requests, want 1 (the stale plan must post nothing)", len(posts))
	}
	raw, _ := json.Marshal(posts[0]["blocks"])
	blocks := string(raw)
	shown := posts[0]["text"].(string) + " " + blocks
	if strings.Contains(shown, " @here") || strings.Contains(shown, "<!channel>") || !strings.Contains(shown, "@"+wordJoiner+"here") || !strings.Contains(shown, "&lt;!channel&gt;") {
		t.Errorf("the post Slack received shows %s, want @here broken by a word joiner and <!channel> escaped", shown)
	}
	if !strings.Contains(blocks, "Sent by a Marmot task (run e2e)") {
		t.Errorf("the post Slack received has blocks %s, want the run's footer", blocks)
	}

	undo := sent.Result.Undo
	if undo == nil || undo.Tool != "delete_message" || undo.Params["message_id"] != "1733300100.000100" || undo.Params["channel_id"] != "C0GENERAL" {
		t.Fatalf("send_message undo %+v, want delete_message of the post", undo)
	}
	forged := call(t, px, binary, config, "plan", toolRequest("delete_message", map[string]any{"channel_id": "C0GENERAL", "message_id": "1733300100.000100", "receipt": strings.Repeat("0", 32)}, ""))
	if forged.Code != "PermissionDenied" {
		t.Errorf("delete_message with a forged receipt answered %q (%s), want PermissionDenied", forged.Code, forged.Error)
	}
	delPlan := call(t, px, binary, config, "plan", toolRequest(undo.Tool, undo.Params, ""))
	if delPlan.Error != "" {
		t.Fatalf("planning delete_message: %s", delPlan.Error)
	}
	var before struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(delPlan.Plan.Before, &before) // a missing or bad before leaves the text empty, which fails below
	if len(delPlan.Plan.Warnings) != 0 || before.Text != text {
		t.Errorf("delete plan before %s warnings %v, want the text as written and no warning", delPlan.Plan.Before, delPlan.Plan.Warnings)
	}
	deleted := call(t, px, binary, config, "execute", toolRequest(undo.Tool, undo.Params, delPlan.Plan.Precondition))
	if deleted.Error != "" {
		t.Fatalf("delete_message: %s", deleted.Error)
	}
	if u := deleted.Result.Undo; u == nil || u.Tool != "send_message" || u.Params["text"] != text || u.Params["channel"] != "#general" {
		t.Errorf("delete_message undo %+v, want the message posted again", deleted.Result.Undo)
	}
	if dels := journalBodies(t, px, start, "chat.delete"); len(dels) != 1 || dels[0]["channel"] != "C0GENERAL" || dels[0]["ts"] != "1733300100.000100" {
		t.Errorf("the fake received chat.delete %v, want one delete of the post (the forged receipt must delete nothing)", dels)
	}

	// The trigger needs no tools.channels: it only reads.
	ev := watch(t, px, binary, map[string]any{"token": "xoxb-e2e-token", "exclude_channels": []string{"random"}}, map[string]any{"channels": []string{"#general"}, "keywords": []string{"outage"}, "poll_seconds": 15})
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("message_posted: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Target.Kind != "slack/message" || ev.Event.Target.Namespace != "general" || ev.Event.Target.Name != "1733300002.000100" ||
		ev.Event.Facts["condition"] != "keyword" || ev.Event.Facts["keyword"] != "outage" || ev.Event.Facts["author"] != "Ada" || ev.Event.Facts["channel"] != "#general" || ev.Event.Detail != "Is there an outage on orders?" {
		t.Errorf("message_posted event %+v, want Ada's message 1733300002.000100 in #general matching outage", ev.Event)
	}
	px.RequireAllMatched(t, host)
}
