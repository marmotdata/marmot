//go:build e2e

package discourse

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. They search, create a topic and withdraw it through its undo, set and restore a topic's tags, reply to the welcome, are refused outside tools.categories and on the private message, and watch Engineering while Ada creates a topic. Each change is checked through the REST API.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-discourse")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/discourse")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Summary      string `json:"summary"`
		Precondition string `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		After     json.RawMessage `json:"after"`
		Output    json.RawMessage `json:"output"`
		Untrusted bool            `json:"untrusted"`
		Undo      *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Event *struct {
		Target struct {
			Name string `json:"name"`
		} `json:"target"`
		Facts  map[string]any `json:"facts"`
		Detail string         `json:"detail"`
	} `json:"event"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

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
	if plan.Plan == nil {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition))
	if done.Result == nil {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return done
}

type topicState struct {
	Visible    bool `json:"visible"`
	Closed     bool `json:"closed"`
	PostsCount int  `json:"posts_count"`
	Tags       []struct {
		Name string `json:"name"`
	} `json:"tags"`
	PostStream struct {
		Posts []struct {
			ID int64 `json:"id"`
		} `json:"posts"`
	} `json:"post_stream"`
}

func (s topicState) tagNames() string {
	var names []string
	for _, t := range s.Tags {
		names = append(names, t.Name)
	}
	return strings.Join(names, ",")
}

func readTopic(t *testing.T, a forumAPI, id int64) topicState {
	t.Helper()
	var s topicState
	a.call(t, http.MethodGet, fmt.Sprintf("/t/%d.json", id), "marmot", nil, &s)
	return s
}

func testTools(t *testing.T, a forumAPI, s seeded) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"url": a.base, "api_key": adminKey, "api_username": "marmot", "tools": map[string]any{"categories": []any{"engineering"}}}

	search := call(t, binary, config, "execute", toolRequest("search_topics", map[string]any{"query": "handbook in:personal"}, ""))
	if search.Result == nil || !search.Result.Untrusted || !strings.Contains(string(search.Result.Output), `"Orders service handbook"`) || strings.Contains(string(search.Result.Output), "Salary") {
		t.Errorf("search_topics answered %+v", search)
	}

	for _, refused := range []struct {
		tool   string
		params map[string]any
		want   string
	}{
		{"create_topic", map[string]any{"category": "engineering/runbooks", "title": "Not allowed in runbooks", "text": "Runbooks are not in tools.categories."}, "PermissionDenied"},
		{"reply_to_topic", map[string]any{"topic_id": s.ids["PM"], "text": "Never posted to a private message."}, "NotFound"},
		{"set_topic_tags", map[string]any{"topic_id": s.ids["PLANNING"], "tags": "x"}, "NotFound"},
	} {
		a := call(t, binary, config, "plan", toolRequest(refused.tool, refused.params, ""))
		if a.Code != refused.want {
			t.Errorf("%s %v answered %q (%s), want %s", refused.tool, refused.params, a.Code, a.Error, refused.want)
		}
	}

	// A topic, read back through the API, then closed and unlisted through its undo.
	made := write(t, binary, config, "create_topic", map[string]any{"category": "engineering", "title": "Orders service moved warehouses", "text": "The orders service moved. Ask @ada for details.", "tags": "orders"})
	var after struct {
		TopicID int64 `json:"topic_id"`
		PostID  int64 `json:"post_id"`
	}
	if err := json.Unmarshal(made.Result.After, &after); err != nil || after.TopicID == 0 {
		t.Fatalf("create_topic returned %s", made.Result.After)
	}
	var p post
	a.call(t, http.MethodGet, fmt.Sprintf("/posts/%d.json", after.PostID), "marmot", nil, &p)
	if p.Raw != "The orders service moved. Ask @\u2060ada for details.\n\n_Posted by a Marmot task (run e2e)_" {
		t.Errorf("the created topic's first post is %q", p.Raw)
	}
	if got := readTopic(t, a, after.TopicID); !got.Visible || got.Closed || got.tagNames() != "orders" {
		t.Errorf("the created topic is %+v", got)
	}
	if made.Result.Undo == nil || made.Result.Undo.Tool != "withdraw_topic" {
		t.Fatalf("create_topic gave undo %+v, want withdraw_topic", made.Result.Undo)
	}
	write(t, binary, config, made.Result.Undo.Tool, made.Result.Undo.Params)
	if got := readTopic(t, a, after.TopicID); got.Visible || !got.Closed {
		t.Errorf("after withdraw_topic the topic is %+v, want closed and unlisted", got)
	}

	// Tags set on the lunch topic, then restored through the undo.
	tagged := write(t, binary, config, "set_topic_tags", map[string]any{"topic_id": s.ids["LUNCH"], "tags": "payments"})
	if got := readTopic(t, a, s.ids["LUNCH"]).tagNames(); got != "payments" {
		t.Errorf("after set_topic_tags the lunch topic has tags %q", got)
	}
	write(t, binary, config, tagged.Result.Undo.Tool, tagged.Result.Undo.Params)
	if got := readTopic(t, a, s.ids["LUNCH"]).tagNames(); got != "" {
		t.Errorf("after the undo the lunch topic has tags %q, want none", got)
	}

	before := readTopic(t, a, s.ids["WELCOME"]).PostsCount
	write(t, binary, config, "reply_to_topic", map[string]any{"topic_id": s.ids["WELCOME"], "text": "Thanks, everyone: the welcome is up to date."})
	if got := readTopic(t, a, s.ids["WELCOME"]).PostsCount; got != before+1 {
		t.Errorf("after reply_to_topic the welcome has %d posts, want %d", got, before+1)
	}

	// The trigger reports Ada's new topic, with its title only as detail.
	w := startWatch(t, binary, config, map[string]any{"categories": []any{"engineering"}, "poll_seconds": 15})
	created := a.post(t, "ada", map[string]any{"title": "Question about the orders queue", "category": s.ids["ENGINEERING"], "raw": "Why does the orders queue back up on Mondays?"})
	ev := w.next(t)
	if ev.Event == nil {
		t.Fatalf("the watch answered %+v", ev)
	}
	if ev.Event.Target.Name != strconv.FormatInt(created.TopicID, 10) || ev.Event.Detail != "Question about the orders queue" || ev.Event.Facts["category"] != "engineering" {
		t.Errorf("topic_created reported %+v", ev.Event)
	}
}

type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

func startWatch(t *testing.T, binary string, config map[string]any, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "topic_created", "params": params, "timeout_seconds": 120})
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
