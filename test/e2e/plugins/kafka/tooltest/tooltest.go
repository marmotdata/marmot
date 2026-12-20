//go:build e2e

// Package tooltest runs the tools and the consumer_lag_high trigger that the kafka, confluent and redpanda plugins share against a real broker, over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for them. Each plugin's test seeds a topic and an empty consumer group behind on it, then calls Run after its discovery checks, so nothing a tool changes reaches the discovery expectations.
package tooltest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Env is what Run needs from a plugin's fixture.
type Env struct {
	// PluginDir is the plugin's module directory, which Run builds.
	PluginDir string
	// ToolcallDir is test/e2e/plugins/kafka/fixture/toolcall.
	ToolcallDir string
	// ProcessEnv is added to the plugin process's environment, such as SSL_CERT_DIR for a broker with a test CA.
	ProcessEnv []string
	// Config is the pipeline config without tools.
	Config map[string]any
	// Topic has a topic-level retention.ms and Partitions partitions; Group is an empty group whose committed offsets leave it Lag messages behind on Topic and on no other topic.
	Topic      string
	Partitions int
	Group      string
	Lag        int64
	// Retention reads the topic's retention.ms from the broker itself, and PartitionCount its partition count.
	Retention      func(t *testing.T) string
	PartitionCount func(t *testing.T) int
	// Registry, when set, is the Schema Registry's URL, which Config also points at, and Subject a subject in it without a subject-level compatibility.
	Registry string
	Subject  string
}

// Answer is fixture/toolcall's answer to one call.
type Answer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Summary      string          `json:"summary"`
		Precondition string          `json:"precondition"`
		Before       json.RawMessage `json:"before"`
		Warnings     []string        `json:"warnings"`
	} `json:"plan"`
	Result *struct {
		Summary string          `json:"summary"`
		Output  json.RawMessage `json:"output"`
		Undo    *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Event *struct {
		Trigger string `json:"trigger"`
		Target  struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"target"`
		Facts map[string]any `json:"facts"`
	} `json:"event"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

type runner struct {
	env     Env
	binary  string
	toolcal string
}

func build(t *testing.T, dir, out string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", dir, err, b)
	}
}

func (r *runner) cmd() *exec.Cmd {
	cmd := exec.Command(r.toolcal)
	cmd.Env = append(os.Environ(), r.env.ProcessEnv...)
	return cmd
}

func request(tool string, params map[string]any, precondition string) map[string]any {
	return map[string]any{"tool": tool, "params": params, "identity": "user:e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

func (r *runner) call(t *testing.T, config map[string]any, op string, req map[string]any) Answer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": r.binary, "config": config, "op": op, "request": req})
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.cmd()
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture/toolcall %s: %v\n%s", op, err, stderr.String())
	}
	var a Answer
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("fixture/toolcall %s answered %s: %v", op, out, err)
	}
	return a
}

func (r *runner) read(t *testing.T, config map[string]any, tool string, params map[string]any, into any) {
	t.Helper()
	a := r.call(t, config, "execute", request(tool, params, ""))
	if a.Error != "" {
		t.Fatalf("%s: %s (%s)", tool, a.Error, a.Code)
	}
	if err := json.Unmarshal(a.Result.Output, into); err != nil {
		t.Fatalf("%s returned %s: %v", tool, a.Result.Output, err)
	}
}

// write plans a write tool and executes it against the plan's precondition.
func (r *runner) write(t *testing.T, config map[string]any, tool string, params map[string]any) Answer {
	t.Helper()
	plan := r.call(t, config, "plan", request(tool, params, ""))
	if plan.Error != "" {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := r.call(t, config, "execute", request(tool, params, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return done
}

// watchFirst starts consumer_lag_high and returns its first event.
func (r *runner) watchFirst(t *testing.T, config map[string]any, params map[string]any) Answer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": r.binary, "config": config, "op": "watch", "trigger": "consumer_lag_high", "params": params, "timeout_seconds": 120})
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.cmd()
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
	out := bufio.NewReader(pipe)
	line, err := out.ReadString('\n')
	if err != nil || !strings.Contains(line, `"watching"`) {
		t.Fatalf("the watch did not start: %q %v\n%s", line, err, stderr.String())
	}
	line, err = out.ReadString('\n')
	if err != nil {
		t.Fatalf("the watch ended without an answer: %v\n%s", err, stderr.String())
	}
	var a Answer
	if err := json.Unmarshal([]byte(line), &a); err != nil {
		t.Fatalf("the watch answered %s: %v", line, err)
	}
	return a
}

func withTools(config map[string]any, tools map[string]any) map[string]any {
	out := make(map[string]any, len(config)+1)
	for k, v := range config {
		out[k] = v
	}
	out["tools"] = tools
	return out
}

type lagOutput struct {
	State    string `json:"state"`
	Members  int    `json:"members"`
	TotalLag int64  `json:"total_lag"`
	Topics   []struct {
		Topic string `json:"topic"`
	} `json:"topics"`
}

// Run checks, against the real broker: writes refused without a tools entry; the topic config and group lag reads; a consumer_lag_high event for the group; a retention change and its undo; an offset reset to the latest offset that clears the lag; and adding a partition up to the configured limit. With a registry it also reads and changes a subject's compatibility and undoes that.
func Run(t *testing.T, env Env) {
	t.Helper()
	dir := t.TempDir()
	r := &runner{env: env, binary: filepath.Join(dir, "plugin"), toolcal: filepath.Join(dir, "toolcall")}
	build(t, env.PluginDir, r.binary)
	build(t, env.ToolcallDir, r.toolcal)
	base := env.Config

	// Without a tools entry nothing is planned, while reads need none.
	denied := r.call(t, base, "plan", request("set_topic_retention", map[string]any{"topic": env.Topic, "retention_ms": 7200000}, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("set_topic_retention without tools.topics answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	var cfgOut struct {
		Partitions int `json:"partitions"`
		Configs    []struct {
			Name   string `json:"name"`
			Value  string `json:"value"`
			Source string `json:"source"`
		} `json:"configs"`
	}
	r.read(t, base, "get_topic_config", map[string]any{"topic": env.Topic}, &cfgOut)
	original := env.Retention(t)
	if cfgOut.Partitions != env.Partitions {
		t.Errorf("get_topic_config partitions = %d, want %d", cfgOut.Partitions, env.Partitions)
	}
	found := false
	for _, c := range cfgOut.Configs {
		if c.Name == "retention.ms" {
			found = true
			if c.Value != original || c.Source != "topic" {
				t.Errorf("get_topic_config retention.ms = %q from %s, want %q set on the topic", c.Value, c.Source, original)
			}
		}
	}
	if !found {
		t.Errorf("get_topic_config returned no retention.ms: %+v", cfgOut.Configs)
	}

	var lag lagOutput
	r.read(t, base, "get_consumer_group_lag", map[string]any{"group": env.Group}, &lag)
	if lag.State != "Empty" || lag.Members != 0 || lag.TotalLag != env.Lag || len(lag.Topics) != 1 || lag.Topics[0].Topic != env.Topic {
		t.Errorf("get_consumer_group_lag = %+v, want group Empty with no members, %d behind on %s only", lag, env.Lag, env.Topic)
	}

	// The trigger polls at once when it starts, so the group's lag fires without waiting for an interval.
	ev := r.watchFirst(t, base, map[string]any{"groups": []any{env.Group}, "threshold": env.Lag - 1, "interval_minutes": 1})
	if ev.Error != "" || ev.Event == nil {
		t.Fatalf("consumer_lag_high: %s (%s)", ev.Error, ev.Code)
	}
	if ev.Event.Target.Kind != "kafka/consumergroup" || ev.Event.Target.Name != env.Group || ev.Event.Facts["total_lag"] != float64(env.Lag) || ev.Event.Facts["most_lagging_topic"] != env.Topic {
		t.Errorf("consumer_lag_high event %+v, want group %s with total lag %d on %s", ev.Event, env.Group, env.Lag, env.Topic)
	}

	tools := map[string]any{"topics": []any{env.Topic}, "consumer_groups": []any{env.Group}, "allow_offset_resets": true, "max_partitions": env.Partitions + 1}
	if env.Subject != "" {
		tools["subjects"] = []any{env.Subject}
	}
	config := withTools(base, tools)

	// Retention: set, check on the broker, and undo back to the original override.
	set := r.write(t, config, "set_topic_retention", map[string]any{"topic": env.Topic, "retention_ms": 7200000})
	if got := env.Retention(t); got != "7200000" {
		t.Errorf("retention.ms after set_topic_retention = %q, want 7200000", got)
	}
	if set.Result.Undo == nil || set.Result.Undo.Tool != "set_topic_retention" {
		t.Fatalf("set_topic_retention undo %+v, want set_topic_retention", set.Result.Undo)
	}
	r.write(t, config, set.Result.Undo.Tool, set.Result.Undo.Params)
	if got := env.Retention(t); got != original {
		t.Errorf("retention.ms after the undo = %q, want %q", got, original)
	}

	// Offsets: reset the empty group to the latest offset, which leaves it nothing to read.
	r.write(t, config, "reset_consumer_group_offsets", map[string]any{"group": env.Group, "topic": env.Topic, "to": "latest"})
	r.read(t, base, "get_consumer_group_lag", map[string]any{"group": env.Group}, &lag)
	if lag.TotalLag != 0 {
		t.Errorf("lag after resetting to latest = %d, want 0", lag.TotalLag)
	}

	// Partitions: one more is allowed, two more is past tools.max_partitions.
	over := r.call(t, config, "plan", request("add_partitions", map[string]any{"topic": env.Topic, "partitions": env.Partitions + 2}, ""))
	if over.Code != "PermissionDenied" {
		t.Errorf("add_partitions past max_partitions answered %q (%s), want PermissionDenied", over.Code, over.Error)
	}
	r.write(t, config, "add_partitions", map[string]any{"topic": env.Topic, "partitions": env.Partitions + 1})
	if got := env.PartitionCount(t); got != env.Partitions+1 {
		t.Errorf("partitions after add_partitions = %d, want %d", got, env.Partitions+1)
	}

	if env.Subject == "" {
		return
	}
	var compat struct {
		Compatibility string `json:"compatibility"`
		Source        string `json:"source"`
		Versions      int    `json:"versions"`
	}
	r.read(t, config, "get_subject_compatibility", map[string]any{"subject": env.Subject}, &compat)
	if compat.Source != "global" || compat.Versions < 1 {
		t.Errorf("get_subject_compatibility = %+v, want the global level on a subject with versions", compat)
	}
	level := "FULL"
	if compat.Compatibility == "FULL" {
		level = "FORWARD"
	}
	changed := r.write(t, config, "set_subject_compatibility", map[string]any{"subject": env.Subject, "level": level})
	if got, ok := subjectLevel(t, env.Registry, env.Subject); !ok || got != level {
		t.Errorf("registry level of %s = %q (set %v), want %s", env.Subject, got, ok, level)
	}
	if changed.Result.Undo == nil || changed.Result.Undo.Params["use_global_default"] != true {
		t.Fatalf("set_subject_compatibility undo %+v, want use_global_default", changed.Result.Undo)
	}
	r.write(t, config, changed.Result.Undo.Tool, changed.Result.Undo.Params)
	if got, ok := subjectLevel(t, env.Registry, env.Subject); ok {
		t.Errorf("registry level of %s after the undo = %q, want none so the global level applies", env.Subject, got)
	}
}

// subjectLevel reads a subject's own compatibility level from the registry, and whether it has one.
func subjectLevel(t *testing.T, registry, subject string) (string, bool) {
	t.Helper()
	resp, err := http.Get(registry + "/config/" + subject)
	if err != nil {
		t.Fatalf("reading the compatibility of %s: %v", subject, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return "", false
	}
	var c struct {
		CompatibilityLevel string `json:"compatibilityLevel"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &c) != nil {
		t.Fatalf("reading the compatibility of %s: status %d: %s", subject, resp.StatusCode, body)
	}
	return c.CompatibilityLevel, true
}
