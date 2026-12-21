//go:build e2e

package grafana

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tools and the trigger run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. With an Editor service account and tools.folders naming Sales, they watch Sales until the Orders present rule fires, read its state, silence it and expire the silence through the undo, annotate the Warehouse orders dashboard and delete the annotation through its receipt, checking each change through Grafana's API as the admin, and refuse what tools.folders leaves out and a forged receipt.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-grafana")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/grafana")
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
		Output  json.RawMessage `json:"output"`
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

// watcher is an alert_firing watch running in fixture/toolcall.
type watcher struct {
	cmd    *exec.Cmd
	stdout *bufio.Reader
	stderr bytes.Buffer
}

// startWatch starts the trigger and returns once the plugin has accepted it.
func startWatch(t *testing.T, binary string, config map[string]any, params map[string]any) *watcher {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "alert_firing", "params": params, "timeout_seconds": 150})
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

// testTools drives the alerting tools and the alert_firing trigger against the seeded Grafana.
func testTools(t *testing.T, base, editorToken string) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"host": base, "api_key": editorToken}
	silence := map[string]any{"rule_uid": "orders-present", "duration_minutes": 10, "comment": "e2e"}

	// Without tools.folders nothing is planned.
	if a := call(t, binary, config, "plan", toolRequest("silence_alert", silence, "")); a.Code != "PermissionDenied" {
		t.Fatalf("silence_alert without tools.folders answered %q (%s), want PermissionDenied", a.Code, a.Error)
	}
	config["tools"] = map[string]any{"folders": []any{"sales"}}
	// Platform health is at the root, which tools.folders does not list.
	if a := call(t, binary, config, "plan", toolRequest("annotate_dashboard", map[string]any{"dashboard_uid": "platform-health", "text": "x"}, "")); a.Code != "PermissionDenied" {
		t.Errorf("annotate_dashboard on a root dashboard answered %q (%s), want PermissionDenied", a.Code, a.Error)
	}

	// The rule's constant query is above 0, so it fires at its first evaluation and the watch reports it.
	w := startWatch(t, binary, config, map[string]any{"folders": []any{"sales"}, "poll_seconds": 10})
	ev := w.next(t)
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("alert_firing: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Target.Kind != "grafana/alertrule" || ev.Event.Target.Name != "orders-present" || ev.Event.Target.Namespace != "Sales" ||
		ev.Event.Facts["condition"] != "firing" || ev.Event.Facts["rule_uid"] != "orders-present" || ev.Event.Facts["alertname"] != "Orders present" ||
		ev.Event.Facts["folder"] != "Sales" || ev.Event.Facts["label_team"] != "sales" || ev.Event.Detail != "The warehouse holds orders" {
		t.Errorf("alert_firing event %+v, want Orders present firing in Sales with its team label and summary", ev.Event)
	}

	// get_alert_state reads the rule firing, as untrusted output.
	st := call(t, binary, config, "execute", toolRequest("get_alert_state", map[string]any{"rule_uid": "orders-present"}, ""))
	if st.Error != "" || st.Result == nil {
		t.Fatalf("get_alert_state: %s (%s)", st.Error, st.Code)
	}
	var state struct {
		State string `json:"state"`
		Rule  struct {
			Title string `json:"title"`
		} `json:"rule"`
		Alerts []json.RawMessage `json:"alerts"`
	}
	if err := json.Unmarshal(st.Result.Output, &state); err != nil || state.State != "firing" || state.Rule.Title != "Orders present" || len(state.Alerts) != 1 {
		t.Errorf("get_alert_state returned %s (%v), want Orders present firing with one alert", st.Result.Output, err)
	}

	// A silence of the rule, read back as the admin, then expired through its undo.
	sil := write(t, binary, config, "silence_alert", silence)
	var made struct {
		SilenceID string `json:"silence_id"`
	}
	if err := json.Unmarshal(sil.Result.After, &made); err != nil || made.SilenceID == "" {
		t.Fatalf("silence_alert returned %s, want a silence_id", sil.Result.After)
	}
	var got struct {
		Matchers []struct {
			Name    string `json:"name"`
			Value   string `json:"value"`
			IsRegex bool   `json:"isRegex"`
		} `json:"matchers"`
		Comment string `json:"comment"`
		Status  struct {
			State string `json:"state"`
		} `json:"status"`
	}
	api(t, base, http.MethodGet, "/api/alertmanager/grafana/api/v2/silence/"+made.SilenceID, nil, &got)
	if got.Status.State != "active" || len(got.Matchers) != 1 || got.Matchers[0].Name != "__alert_rule_uid__" || got.Matchers[0].Value != "orders-present" || got.Matchers[0].IsRegex || !strings.Contains(got.Comment, "run e2e") {
		t.Errorf("the silence reads %+v, want an active silence matching only the rule's uid, naming run e2e", got)
	}
	if sil.Result.Undo == nil || sil.Result.Undo.Tool != "expire_silence" {
		t.Fatalf("silence_alert undo %+v, want expire_silence", sil.Result.Undo)
	}
	expired := write(t, binary, config, sil.Result.Undo.Tool, sil.Result.Undo.Params)
	api(t, base, http.MethodGet, "/api/alertmanager/grafana/api/v2/silence/"+made.SilenceID, nil, &got)
	if got.Status.State != "expired" {
		t.Errorf("the silence is %q after its undo, want expired", got.Status.State)
	}
	if expired.Result.Undo == nil || expired.Result.Undo.Tool != "silence_alert" || expired.Result.Undo.Params["rule_uid"] != "orders-present" {
		t.Errorf("expire_silence undo %+v, want silence_alert of orders-present", expired.Result.Undo)
	}

	// An annotation on the Warehouse orders panel, read back as the admin, then deleted through its receipt.
	ann := write(t, binary, config, "annotate_dashboard", map[string]any{"dashboard_uid": "warehouse-orders", "text": "Orders checked by e2e", "panel_id": 1})
	var added struct {
		AnnotationID int64 `json:"annotation_id"`
	}
	if err := json.Unmarshal(ann.Result.After, &added); err != nil || added.AnnotationID == 0 {
		t.Fatalf("annotate_dashboard returned %s, want an annotation_id", ann.Result.After)
	}
	find := func() map[string]any {
		var list []map[string]any
		api(t, base, http.MethodGet, "/api/annotations?dashboardUID=warehouse-orders", nil, &list)
		for _, a := range list {
			if fmt.Sprint(a["id"]) == fmt.Sprint(added.AnnotationID) {
				return a
			}
		}
		return nil
	}
	a := find()
	if a == nil || a["text"] != "Orders checked by e2e\n\nAdded by a Marmot task (run e2e)" || fmt.Sprint(a["panelId"]) != "1" || fmt.Sprint(a["tags"]) != "[marmot]" {
		t.Errorf("the annotation reads %+v, want the text with the run's footer on panel 1, tagged marmot", a)
	}
	if ann.Result.Undo == nil || ann.Result.Undo.Tool != "delete_annotation" {
		t.Fatalf("annotate_dashboard undo %+v, want delete_annotation", ann.Result.Undo)
	}
	forged := map[string]any{"dashboard_uid": "warehouse-orders", "annotation_id": added.AnnotationID, "receipt": strings.Repeat("0", 32)}
	if r := call(t, binary, config, "plan", toolRequest("delete_annotation", forged, "")); r.Code != "PermissionDenied" {
		t.Errorf("delete_annotation with a forged receipt answered %q (%s), want PermissionDenied", r.Code, r.Error)
	}
	deleted := write(t, binary, config, ann.Result.Undo.Tool, ann.Result.Undo.Params)
	if find() != nil {
		t.Errorf("the annotation is still there after its undo")
	}
	if deleted.Result.Undo == nil || deleted.Result.Undo.Tool != "annotate_dashboard" || deleted.Result.Undo.Params["text"] != "Orders checked by e2e" {
		t.Errorf("delete_annotation undo %+v, want annotate_dashboard of the same text", deleted.Result.Undo)
	}
}
