//go:build e2e

package rocketchat

import (
	"bufio"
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
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. They post to sales as the bot, check each post through the REST API as Ada, delete it through the undo the post returned, refuse to delete a direct message, and watch sales for a keyword while Ada posts.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-rocketchat")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/rocketchat")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string   `json:"target"`
		Summary      string   `json:"summary"`
		Precondition string   `json:"precondition"`
		Warnings     []string `json:"warnings"`
	} `json:"plan"`
	Result *struct {
		Target  string          `json:"target"`
		Summary string          `json:"summary"`
		After   json.RawMessage `json:"after"`
		Undo    *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Event *struct {
		Trigger string `json:"trigger"`
		Target  struct {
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

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request})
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

// write plans a write tool and executes it against the plan's precondition.
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) toolAnswer {
	t.Helper()
	plan := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if plan.Error != "" {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return done
}

// watcher is a message_posted watch running in fixture/toolcall.
type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

// startWatch starts the trigger and returns once the plugin has accepted it.
func startWatch(t *testing.T, binary string, config map[string]any, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "message_posted", "params": params, "timeout_seconds": 120})
	if err != nil {
		t.Fatal(err)
	}
	w := &watcher{cmd: exec.Command(toolcallBin)}
	w.cmd.Stdin = bytes.NewReader(in)
	w.cmd.Stderr = &w.stderr
	pipe, err := w.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.cmd.Start(); err != nil {
		t.Fatalf("starting the watch: %v", err)
	}
	t.Cleanup(func() { _ = w.cmd.Process.Kill(); _ = w.cmd.Wait() })
	w.stdout = bufio.NewReader(pipe)
	line, err := w.stdout.ReadString('\n')
	if err != nil || !strings.Contains(line, `"watching"`) {
		t.Fatalf("the watch did not start: %q %v\n%s", line, err, w.stderr.String())
	}
	return w
}

// next waits for the watch's answer: its first event, or the error it ended with.
func (w *watcher) next(t *testing.T) toolAnswer {
	t.Helper()
	line, err := w.stdout.ReadString('\n')
	if err != nil {
		t.Fatalf("the watch ended without an answer: %v\n%s", err, w.stderr.String())
	}
	var a toolAnswer
	if err := json.Unmarshal([]byte(line), &a); err != nil {
		t.Fatalf("the watch answered %s: %v", line, err)
	}
	return a
}

// postID reads the message_id a post returned.
func postID(t *testing.T, a toolAnswer) string {
	t.Helper()
	var after struct {
		ChannelID string `json:"channel_id"`
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(a.Result.After, &after); err != nil || after.MessageID == "" {
		t.Fatalf("the post returned %s, want a message_id", a.Result.After)
	}
	return after.MessageID
}

// receipt is the plugin's delete receipt for a message, made here from the bot's token, so the test can point delete_message at a message the tools did not post.
func receipt(token, kind, channelID, messageID string) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte("marmot-plugin-rocketchat message receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(kind + "\x00" + channelID + "\x00" + messageID))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// testTools posts a message and a report to sales and undoes both, checks the channels the tools refuse and that a direct message is never deleted, and watches sales for a keyword.
func testTools(t *testing.T, base string, s seeded) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"url": base, "user_id": s.bot.user, "token": s.bot.token, "include_private": true}
	sales := s.ids["SALES"]

	// Without tools.channels nothing is planned.
	denied := call(t, binary, config, "plan", toolRequest("send_message", map[string]any{"channel": "#sales", "text": "x"}, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("send_message without tools.channels answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"channels": []any{"#sales", "#secrets", "#lobby", "#old-launch"}}
	for ref, code := range map[string]string{
		"#secrets":    "NotFound",         // private, and the bot is not in it
		"#lobby":      "NotFound",         // public, and the bot is not in it
		"#old-launch": "PermissionDenied", // archived
		"#doomed":     "PermissionDenied", // catalogued, but not in tools.channels
	} {
		a := call(t, binary, config, "plan", toolRequest("send_message", map[string]any{"channel": ref, "text": "x"}, ""))
		if a.Code != code {
			t.Errorf("send_message to %s answered %q (%s), want %s", ref, a.Code, a.Error, code)
		}
	}

	// A message, read back as Ada, then deleted through its undo.
	sent := write(t, binary, config, "send_message", map[string]any{"channel": "#sales", "text": "Daily figures are in, @all"})
	msgID := postID(t, sent)
	got := apiObject(t, base, s.ada, http.MethodGet, "/chat.getMessage?msgId="+msgID, nil)["message"].(map[string]any)
	msg, _ := got["msg"].(string)
	author, _ := got["u"].(map[string]any)
	mentions, _ := got["mentions"].([]any)
	if author["_id"] != s.bot.user || got["rid"] != sales || !strings.Contains(msg, "@\u2060all") || strings.Contains(msg, "@all") || len(mentions) != 0 || !strings.Contains(msg, "Sent by a Marmot task (run e2e)") {
		t.Errorf("the posted message reads %+v, want the bot's message in sales with its mention broken, no mentions and a footer naming run e2e", got)
	}
	if sent.Result.Undo == nil || sent.Result.Undo.Tool != "delete_message" {
		t.Fatalf("send_message undo %+v, want delete_message", sent.Result.Undo)
	}
	deleted := write(t, binary, config, sent.Result.Undo.Tool, sent.Result.Undo.Params)
	if status, _ := api(t, base, s.ada, http.MethodGet, "/chat.getMessage?msgId="+msgID, nil); status < 400 {
		t.Errorf("reading the message after its delete answered %d, want an error", status)
	}
	if deleted.Result.Undo == nil || deleted.Result.Undo.Tool != "send_message" || deleted.Result.Undo.Params["channel"] != "#sales" || deleted.Result.Undo.Params["text"] != "Daily figures are in, @all" {
		t.Errorf("delete_message undo %+v, want send_message of the same text to #sales", deleted.Result.Undo)
	}
	again := call(t, binary, config, "plan", toolRequest(sent.Result.Undo.Tool, sent.Result.Undo.Params, ""))
	if again.Code != "NotFound" {
		t.Errorf("deleting the message again answered %q (%s), want NotFound", again.Code, again.Error)
	}

	// A report, posted as an attachment with its fields, then deleted.
	report := write(t, binary, config, "post_report", map[string]any{"channel": "#sales", "title": "Sales, 4 December", "body": "Up on last week.", "fields": "Orders: 1,204\nRevenue: 50k"})
	rid := postID(t, report)
	got = apiObject(t, base, s.ada, http.MethodGet, "/chat.getMessage?msgId="+rid, nil)["message"].(map[string]any)
	atts, _ := got["attachments"].([]any)
	if len(atts) != 1 {
		t.Fatalf("the report is %+v, want one attachment", got)
	}
	att, _ := atts[0].(map[string]any)
	fields, _ := att["fields"].([]any)
	if att["title"] != "Sales, 4 December" || att["text"] != "Up on last week." || len(fields) != 2 || !strings.Contains(got["msg"].(string), "run e2e") {
		t.Errorf("the report is %+v, want the title, body, two fields and the run's footer", got)
	}
	write(t, binary, config, report.Result.Undo.Tool, report.Result.Undo.Params)
	if status, _ := api(t, base, s.ada, http.MethodGet, "/chat.getMessage?msgId="+rid, nil); status < 400 {
		t.Errorf("reading the report after its delete answered %d, want an error", status)
	}

	// A direct message the bot wrote is never deleted, even with a receipt made from its token.
	dm := id(t, apiObject(t, base, s.bot, http.MethodPost, "/chat.postMessage", map[string]any{"roomId": s.dm, "text": "a direct reply"}), "message")
	refused := call(t, binary, config, "plan", toolRequest("delete_message", map[string]any{"channel_id": s.dm, "message_id": dm, "receipt": receipt(s.bot.token, "plain", s.dm, dm)}, ""))
	if refused.Code != "PermissionDenied" {
		t.Errorf("deleting a direct message answered %q (%s), want PermissionDenied", refused.Code, refused.Error)
	}
	if status, _ := api(t, base, s.ada, http.MethodGet, "/chat.getMessage?msgId="+dm, nil); status != http.StatusOK {
		t.Errorf("the direct message is gone (%d)", status)
	}

	// Watch sales for "outage": Ada's message fires, the bot's own does not.
	w := startWatch(t, binary, config, map[string]any{"channels": []any{"#sales"}, "keywords": []any{"outage"}, "poll_seconds": 15})
	// The plugin's watch marks its start once it has resolved the channel; give it a moment so the posts land after it.
	time.Sleep(5 * time.Second)
	write(t, binary, config, "send_message", map[string]any{"channel": "#sales", "text": "No outage from the bot's side"})
	ada := id(t, apiObject(t, base, s.ada, http.MethodPost, "/chat.postMessage", map[string]any{"roomId": sales, "text": "Is there an outage on orders?"}), "message")
	ev := w.next(t)
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("message_posted: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Target.Kind != "rocketchat/message" || ev.Event.Target.Namespace != "sales" || ev.Event.Target.Name != ada ||
		ev.Event.Facts["condition"] != "keyword" || ev.Event.Facts["keyword"] != "outage" || ev.Event.Facts["author"] != "Ada Lovelace" || ev.Event.Detail != "Is there an outage on orders?" {
		t.Errorf("message_posted event %+v, want Ada's message %s in sales matching outage", ev.Event, ada)
	}
}
