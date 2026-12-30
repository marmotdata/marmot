//go:build e2e

package wikijs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. With the full-access key and tools limited to engineering (reads) and engineering/runbooks (writes), they read and search pages, are refused outside those paths and on the unpublished draft, find nothing at the page only administrators see, update the runbooks page and restore it through the undo, refuse a second execution of the same plan as stale, create a page and delete it through its undo, and watch engineering while the runbooks page changes. Each change is checked through the GraphQL API.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-wikijs")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/wikijs")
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
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) (toolAnswer, string) {
	t.Helper()
	plan := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if plan.Plan == nil {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition))
	if done.Result == nil {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return done, plan.Plan.Precondition
}

type storedPage struct {
	ID      int    `json:"id"`
	Title   string `json:"title"`
	Content string `json:"content"`
	Tags    []struct {
		Tag string `json:"tag"`
	} `json:"tags"`
}

// readPage reads a page by path with the full-access key, or returns nil when there is none.
func (w wiki) readPage(t *testing.T, key, path string) *storedPage {
	t.Helper()
	var out struct {
		Pages struct {
			List []struct {
				ID   int    `json:"id"`
				Path string `json:"path"`
			} `json:"list"`
		} `json:"pages"`
	}
	w.gql(t, key, `{ pages { list { id path } } }`, nil, &out)
	for _, p := range out.Pages.List {
		if p.Path == path {
			var one struct {
				Pages struct {
					Single storedPage `json:"single"`
				} `json:"pages"`
			}
			w.gql(t, key, `query($id: Int!) { pages { single(id: $id) { id title content tags { tag } } } }`, map[string]any{"id": p.ID}, &one)
			return &one.Pages.Single
		}
	}
	return nil
}

func testTools(t *testing.T, w wiki, s seeded) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"url": w.base, "api_key": s.fullKey, "tools": map[string]any{"paths": []any{"engineering", "drafts", "people"}, "write_paths": []any{"engineering/runbooks"}}}
	const path = "engineering/runbooks"
	original := w.readPage(t, s.fullKey, path)

	read := call(t, binary, config, "execute", toolRequest("read_page", map[string]any{"locale": "en", "path": path}, ""))
	if read.Result == nil || !read.Result.Untrusted || !strings.Contains(string(read.Result.Output), "Ship with the [deploy runbook]") {
		t.Errorf("read_page %s answered %+v", path, read)
	}
	for _, refused := range []string{"home", "drafts/salary-review"} {
		a := call(t, binary, config, "execute", toolRequest("read_page", map[string]any{"locale": "en", "path": refused}, ""))
		if a.Code != "PermissionDenied" {
			t.Errorf("read_page %s answered %q (%s), want PermissionDenied", refused, a.Code, a.Error)
		}
	}
	if a := call(t, binary, config, "execute", toolRequest("read_page", map[string]any{"locale": "en", "path": "people/pay-bands"}, "")); a.Code != "NotFound" {
		t.Errorf("read_page on a page only administrators see answered %q (%s), want NotFound", a.Code, a.Error)
	}
	search := call(t, binary, config, "execute", toolRequest("search_pages", map[string]any{"query": "runbook"}, ""))
	if search.Result == nil || !search.Result.Untrusted || !strings.Contains(string(search.Result.Output), `"path":"engineering/runbooks"`) || strings.Contains(string(search.Result.Output), "salary") || strings.Contains(string(search.Result.Output), `"path":"home"`) {
		t.Errorf("search_pages answered %+v", search)
	}

	// An update, refused when executed a second time against the same plan, then undone.
	edited := "# Runbooks\n\nThe deploy runbook moved to the platform team."
	params := map[string]any{"locale": "en", "path": path, "content": edited, "title": "Runbooks (moved)"}
	res, precondition := write(t, binary, config, "update_page", params)
	if got := w.readPage(t, s.fullKey, path); got.Content != edited || got.Title != "Runbooks (moved)" || len(got.Tags) != 2 {
		t.Errorf("after update_page the page is %+v", got)
	}
	again := call(t, binary, config, "execute", toolRequest("update_page", params, precondition))
	if again.Code != "FailedPrecondition" {
		t.Errorf("executing the same plan again answered %q (%s), want FailedPrecondition", again.Code, again.Error)
	}
	if res.Result.Undo == nil || res.Result.Undo.Tool != "update_page" {
		t.Fatalf("update_page gave undo %+v", res.Result.Undo)
	}
	write(t, binary, config, res.Result.Undo.Tool, res.Result.Undo.Params)
	if got := w.readPage(t, s.fullKey, path); got.Content != original.Content || got.Title != original.Title || len(got.Tags) != 2 {
		t.Errorf("after the undo the page is %+v, want %+v", got, original)
	}
	refused := call(t, binary, config, "plan", toolRequest("update_page", map[string]any{"locale": "en", "path": "home", "content": "x"}, ""))
	if refused.Code != "PermissionDenied" {
		t.Errorf("update_page on home answered %q (%s), want PermissionDenied", refused.Code, refused.Error)
	}

	// A page created and deleted through its undo.
	made, _ := write(t, binary, config, "create_page", map[string]any{"locale": "en", "path": "engineering/runbooks/rollback", "title": "Rollback", "content": "Roll back with `make rollback`.", "tags": "runbook"})
	if got := w.readPage(t, s.fullKey, "engineering/runbooks/rollback"); got == nil || got.Content != "Roll back with `make rollback`." {
		t.Fatalf("after create_page the page is %+v", got)
	}
	if made.Result.Undo == nil || made.Result.Undo.Tool != "delete_created_page" {
		t.Fatalf("create_page gave undo %+v", made.Result.Undo)
	}
	notOurs := call(t, binary, config, "plan", toolRequest("delete_created_page", map[string]any{"page_id": mustInt(t, s.ids["RUNBOOKS"]), "receipt": made.Result.Undo.Params["receipt"]}, ""))
	if notOurs.Code != "PermissionDenied" {
		t.Errorf("delete_created_page on the runbooks page answered %q (%s), want PermissionDenied", notOurs.Code, notOurs.Error)
	}
	write(t, binary, config, made.Result.Undo.Tool, made.Result.Undo.Params)
	if got := w.readPage(t, s.fullKey, "engineering/runbooks/rollback"); got != nil {
		t.Errorf("after the undo the created page is still there: %+v", got)
	}

	// The trigger reports the runbooks page changing, with its title only as detail. The wait keeps the tool writes above out of the watch's start slack.
	time.Sleep(7 * time.Second)
	wt := startWatch(t, binary, config, map[string]any{"paths": []any{"engineering"}, "poll_seconds": 15})
	w.mutate(t, s.fullKey, "editing the runbooks page", `mutation($id: Int!, $c: String!) { pages { update(id: $id, content: $c, title: "Runbooks", description: "Every runbook we keep", isPublished: true, isPrivate: false, locale: "en", path: "engineering/runbooks", tags: ["ops", "runbook"]) { responseResult { succeeded errorCode message } } } }`,
		map[string]any{"id": mustInt(t, s.ids["RUNBOOKS"]), "c": original.Content + "\n\nReviewed."})
	ev := wt.next(t)
	if ev.Event == nil {
		t.Fatalf("the watch answered %+v", ev)
	}
	if ev.Event.Target.Name != s.ids["RUNBOOKS"] || ev.Event.Detail != "Runbooks" || ev.Event.Facts["path"] != path || ev.Event.Facts["created"] != false {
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
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "page_updated", "params": params, "timeout_seconds": 120})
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
