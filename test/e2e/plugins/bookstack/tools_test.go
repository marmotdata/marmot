//go:build e2e

package bookstack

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

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. They search and read the handbook, replace the overview's text and put it back through the undo, create a page in the runbooks chapter and delete it through its undo, are refused in the office book, on the deleted wifi page, on a page only editors may see, on the draft and with a forged receipt, and watch the handbook while a page is saved. Each change is checked through the REST API.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-bookstack")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/bookstack")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Summary      string   `json:"summary"`
		Precondition string   `json:"precondition"`
		Warnings     []string `json:"warnings"`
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

type pageState struct {
	Name      string `json:"name"`
	ChapterID int64  `json:"chapter_id"`
	RawHTML   string `json:"raw_html"`
	Markdown  string `json:"markdown"`
}

func readPage(t *testing.T, a wikiAPI, id int64) pageState {
	t.Helper()
	var p pageState
	a.call(t, http.MethodGet, fmt.Sprintf("/api/pages/%d", id), nil, &p)
	return p
}

func testTools(t *testing.T, a wikiAPI, s seeded) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"url": a.base, "token_id": tokenID, "token_secret": tokenSecret, "tools": map[string]any{"books": []any{"engineering-handbook"}}}

	search := call(t, binary, config, "execute", toolRequest("search_pages", map[string]any{"query": "orders {type:book}"}, ""))
	if search.Result == nil || !search.Result.Untrusted || !strings.Contains(string(search.Result.Output), `"Deploying the orders service"`) || strings.Contains(string(search.Result.Output), "Guest wifi") {
		t.Errorf("search_pages answered %+v", search)
	}
	read := call(t, binary, config, "execute", toolRequest("read_page", map[string]any{"page_id": s["DEPLOY"]}, ""))
	if read.Result == nil || !read.Result.Untrusted || !strings.Contains(string(read.Result.Output), "## Rollback") || strings.Contains(string(read.Result.Output), trapComment) {
		t.Errorf("read_page answered %+v", read)
	}

	rota := call(t, binary, config, "execute", toolRequest("search_pages", map[string]any{"query": "rota"}, ""))
	if rota.Result == nil || strings.Contains(string(rota.Result.Output), "rota") {
		t.Errorf("search_pages for a page only editors may see answered %+v", rota)
	}

	for _, refused := range []struct {
		op, tool string
		params   map[string]any
		code     string
	}{
		{"execute", "search_pages", map[string]any{"query": "wifi", "book": "office"}, "PermissionDenied"},
		{"execute", "read_page", map[string]any{"page_id": s["WIFI"]}, "NotFound"},
		{"execute", "read_page", map[string]any{"page_id": s["ROTA"]}, "NotFound"},
		{"plan", "update_page", map[string]any{"page_id": s["ROTA"], "content": "Never written to a page only some may see."}, "NotFound"},
		{"plan", "create_page", map[string]any{"book": "office", "name": "Not allowed", "content": "Office is not in tools.books."}, "PermissionDenied"},
		{"plan", "update_page", map[string]any{"page_id": s["DRAFT"], "content": "Never written to a draft."}, "PermissionDenied"},
		{"plan", "delete_created_page", map[string]any{"page_id": s["OVERVIEW"], "receipt": strings.Repeat("0", 32)}, "PermissionDenied"},
	} {
		a := call(t, binary, config, refused.op, toolRequest(refused.tool, refused.params, ""))
		if a.Code != refused.code {
			t.Errorf("%s %v answered %q (%s), want %s", refused.tool, refused.params, a.Code, a.Error, refused.code)
		}
	}

	// The overview's text replaced with Markdown, then its HTML put back through the undo.
	before := readPage(t, a, s["OVERVIEW"])
	updated := write(t, binary, config, "update_page", map[string]any{"page_id": s["OVERVIEW"], "content": "The orders service moved to the new cluster."})
	if got := readPage(t, a, s["OVERVIEW"]); got.Markdown != "The orders service moved to the new cluster." {
		t.Errorf("after update_page the overview is %+v", got)
	}
	if updated.Result.Undo == nil || updated.Result.Undo.Tool != "update_page" {
		t.Fatalf("update_page gave undo %+v", updated.Result.Undo)
	}
	write(t, binary, config, updated.Result.Undo.Tool, updated.Result.Undo.Params)
	if got := readPage(t, a, s["OVERVIEW"]); got.RawHTML != before.RawHTML || got.Markdown != "" || got.Name != before.Name {
		t.Errorf("after the undo the overview is %+v, want %+v", got, before)
	}

	// A page created in the runbooks chapter, read back, then deleted through its undo.
	made := write(t, binary, config, "create_page", map[string]any{"book": "engineering-handbook", "chapter": "runbooks", "name": "Restarting the queue", "content": "Restart the queue worker."})
	var after struct {
		PageID int64 `json:"page_id"`
	}
	if err := json.Unmarshal(made.Result.After, &after); err != nil || after.PageID == 0 {
		t.Fatalf("create_page returned %s", made.Result.After)
	}
	if got := readPage(t, a, after.PageID); got.ChapterID != s["RUNBOOKS"] || got.Markdown != "Restart the queue worker.\n\n_Created by a Marmot task (run e2e)_" {
		t.Errorf("the created page is %+v", got)
	}
	if made.Result.Undo == nil || made.Result.Undo.Tool != "delete_created_page" {
		t.Fatalf("create_page gave undo %+v, want delete_created_page", made.Result.Undo)
	}
	write(t, binary, config, made.Result.Undo.Tool, made.Result.Undo.Params)
	if code := a.try(t, http.MethodGet, fmt.Sprintf("/api/pages/%d", after.PageID), nil, nil); code != http.StatusNotFound {
		t.Errorf("after delete_created_page reading the page answered %d, want 404", code)
	}

	// The trigger reports a save of the runbook, with its name only as detail.
	w := startWatch(t, binary, config, map[string]any{"books": []any{"engineering-handbook"}, "poll_seconds": 15})
	deploy := readPage(t, a, s["DEPLOY"])
	a.call(t, http.MethodPut, fmt.Sprintf("/api/pages/%d", s["DEPLOY"]), map[string]any{"markdown": deploy.Markdown + "\n\nChecked again."}, nil)
	// The watch counts saves from a few seconds before it starts, so the overview's undo just above may come first.
	ev := w.next(t)
	if ev.Event != nil && ev.Event.Target.Name == strconv.FormatInt(s["OVERVIEW"], 10) {
		ev = w.next(t)
	}
	if ev.Event == nil {
		t.Fatalf("the watch answered %+v", ev)
	}
	if ev.Event.Target.Name != strconv.FormatInt(s["DEPLOY"], 10) || ev.Event.Detail != "Deploying the orders service" || ev.Event.Facts["book"] != "engineering-handbook" {
		t.Errorf("page_updated reported %+v", ev.Event)
	}
}

type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

func startWatch(t *testing.T, binary string, config map[string]any, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "page_updated", "params": params, "timeout_seconds": 120, "events": 2})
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
