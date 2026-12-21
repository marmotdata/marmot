//go:build e2e

package sns

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The read tool runs over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for it. get_topic_subscriptions lists e2e-order-events' three subscriptions, never returns the email address, and is refused without tools.topics and for a topic it does not list.

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-sns")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/sns")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Summary      string          `json:"summary"`
		Before       json.RawMessage `json:"before"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Target string          `json:"target"`
		Output json.RawMessage `json:"output"`
		After  json.RawMessage `json:"after"`
	} `json:"result"`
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

// read executes a read tool and decodes its output.
func read(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) map[string]any {
	t.Helper()
	a := call(t, binary, config, "execute", toolRequest(tool, params, ""))
	if a.Error != "" {
		t.Fatalf("%s: %s (%s)", tool, a.Error, a.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(a.Result.Output, &out); err != nil {
		t.Fatalf("%s output %s: %v", tool, a.Result.Output, err)
	}
	return out
}

func testTools(t *testing.T, endpoint string) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"credentials": map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}}
	params := map[string]any{"topic": "e2e-order-events"}

	denied := call(t, binary, config, "execute", toolRequest("get_topic_subscriptions", params, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("get_topic_subscriptions without tools.topics answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"topics": []any{"e2e-order-*"}}
	denied = call(t, binary, config, "execute", toolRequest("get_topic_subscriptions", map[string]any{"topic": "e2e-alerts"}, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("get_topic_subscriptions of a topic tools.topics does not list answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	out := read(t, binary, config, "get_topic_subscriptions", params)
	if out["topic_arn"] != "arn:aws:sns:us-east-1:123456789012:e2e-order-events" || out["truncated"] != false {
		t.Errorf("get_topic_subscriptions answered %v, want e2e-order-events, not truncated", out)
	}
	byProtocol, _ := out["by_protocol"].(map[string]any)
	if len(byProtocol) != 3 || byProtocol["sqs"] != 1.0 || byProtocol["lambda"] != 1.0 || byProtocol["email"] != 1.0 {
		t.Errorf("by_protocol is %v, want one sqs, one lambda and one email subscription", out["by_protocol"])
	}
	endpoints := map[string]any{}
	subs, _ := out["subscriptions"].([]any)
	for _, s := range subs {
		sub, _ := s.(map[string]any)
		endpoints[sub["protocol"].(string)] = sub["endpoint"]
	}
	want := map[string]any{
		"sqs":    "arn:aws:sqs:us-east-1:123456789012:e2e-order-events-sub",
		"lambda": "arn:aws:lambda:us-east-1:123456789012:function:e2e-order-handler",
		"email":  nil,
	}
	for protocol, endpoint := range want {
		if got, ok := endpoints[protocol]; !ok || got != endpoint {
			t.Errorf("the %s subscription's endpoint is %v, want %v", protocol, got, endpoint)
		}
	}
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), "e2e@example.com") {
		t.Errorf("get_topic_subscriptions returned the email address: %s", raw)
	}
}
