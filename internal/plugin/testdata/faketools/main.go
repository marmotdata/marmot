// Command faketools is a minimal tool-capable plugin used by the ToolHost tests, after the plugin SDK's plugintest/testdata/toolplugin. It keeps a counter in the file its config names, since a test needs to see from outside whether a tool ran.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	StateFile string `json:"state_file" validate:"required"`
	Password  string `json:"password,omitempty" sensitive:"true"`
	// EnvFile, when set, is where each call writes the names of the variables the plugin can see.
	EnvFile string `json:"env_file,omitempty"`
	// Say is what the plugin says beside the point: plan is added to a plan's summary, error is what an execute fails with instead of running and log goes to its standard error on each call. {password} stands for the password, {token} for the call's token of Marmot's identity and {long} for 70 KB of text.
	Say map[string]string `json:"say,omitempty"`
	// EventsDir is where the file_added trigger looks. It takes each file away and reports it, so that a file is one event whatever happens to the plugin after.
	EventsDir string `json:"events_dir,omitempty"`
	// HoldFile, while it exists, holds up every execute in the middle. The execute says it got there by making the file's name with .reached after it.
	HoldFile string `json:"hold_file,omitempty"`
	// TokenFile, when set, is where each call adds a line with the token of Marmot's identity it was given.
	TokenFile string `json:"token_file,omitempty"`
	// Owner, Connection and Token are what the GitHub plugin has, for the build that stands in for it.
	Owner      string `json:"owner,omitempty"`
	Connection string `json:"connection,omitempty" sensitive:"true"`
	Token      string `json:"token,omitempty" sensitive:"true"`
}

// id is github in the build that stands in for the GitHub plugin, set with -ldflags.
var id = "faketools"

// readFile is the one tool of that build. It adds the token it was given to the file token_file names and then does what its path says, with the token in it.
func readFile(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	token, _ := raw["token"].(string)
	if connection, _ := raw["connection"].(string); connection != "" || token == "" {
		return nil, errors.New("the plugin needs a token and no connection")
	}
	f, err := os.OpenFile(raw["token_file"].(string), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	switch path := req.StringParam("path"); path {
	case "error":
		return nil, errors.New("401 for Bearer " + token)
	case "panic":
		panic("no way to read with " + token)
	case "http":
		fmt.Fprintf(stderr, "[ERROR] GET /repos/acme/a HTTP/1.1\r\nAuthorization: Bearer %s\r\n\r\nhttp dumped\n", token)
	case "cut":
		// Marmot shows so much of a line, and the token is where that ends. Then one so long that it is read in pieces, with the token where two of them meet.
		for _, before := range []int{1000 - len(token)/2, 64<<10 - len(token)/2} {
			fmt.Fprintf(stderr, "{\"level\":\"error\",\"message\":%q}\n", "cut "+strings.Repeat("x", before-5)+" "+token)
		}
	case "hold":
		if err := hold(ctx, raw); err != nil {
			return nil, err
		}
	case "limits":
		limits, err := os.ReadFile("/proc/self/limits")
		if err != nil {
			return nil, err
		}
		_, core, _ := strings.Cut(string(limits), "Max core file size")
		core, _, _ = strings.Cut(core, "\n")
		_, traceback := os.LookupEnv("GOTRACEBACK")
		return &pluginsdk.ToolResult{Target: "a", TargetKind: "github/file", Summary: fmt.Sprintf("core %s, traceback %v", strings.Fields(core)[:2], traceback)}, nil
	}
	return &pluginsdk.ToolResult{Target: "a", TargetKind: "github/file", Summary: "read with " + token}, nil
}

type Source struct{}

func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	return raw, noteEnv(raw)
}

func say(ctx context.Context, raw pluginsdk.RawConfig, where string) string {
	all, _ := raw["say"].(map[string]any)
	text, _ := all[where].(string)
	password, _ := raw["password"].(string)
	token, _ := pluginsdk.IdentityToken(ctx)
	return strings.NewReplacer("{password}", password, "{token}", token, "{long}", strings.Repeat("x", 70<<10)).Replace(text)
}

// stderr is what a logger set up at the start writes to; go-plugin replaces os.Stderr later.
var stderr = os.Stderr

// begin does what a call does whatever it is for.
func begin(ctx context.Context, raw pluginsdk.RawConfig) error {
	if text := say(ctx, raw, "log"); text != "" {
		// The way a plugin's own logger writes an error, which Marmot shows.
		fmt.Fprintf(stderr, "{\"level\":\"error\",\"message\":%q}\n", text)
	}
	path, _ := raw["token_file"].(string)
	if path == "" {
		return nil
	}
	token, err := pluginsdk.IdentityToken(ctx)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(token + "\n")
	return errors.Join(err, f.Close())
}

func noteEnv(raw pluginsdk.RawConfig) error {
	path, _ := raw["env_file"].(string)
	if path == "" {
		return nil
	}
	var names []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	return os.WriteFile(path, []byte(strings.Join(names, "\n")), 0o600)
}

func (s *Source) Discover(context.Context, pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	return &pluginsdk.DiscoveryResult{}, nil
}

// Tools offers set_count, whose description ends in a character no reader sees, for the test that Marmot shows a community plugin's tools cleaned, put_count, which can be undone, and drop_counter, which cannot and is of the highest risk. The last two hold to the value they were planned against.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	if id == "github" {
		return []pluginsdk.ToolSpec{{
			Name: "read_file", Version: 1, Title: "Read file", Description: "Reads a file", Targets: []pluginsdk.TargetKind{"github/file"},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
			Params: []pluginsdk.ToolParam{
				{Name: "repo", Description: "The repository", Type: pluginsdk.ParamString, MaxLength: 100, Required: true},
				{Name: "path", Description: "The file", Type: pluginsdk.ParamString, MaxLength: 100, Required: true},
			},
		}}
	}
	return []pluginsdk.ToolSpec{{
		Name:          "set_count",
		Version:       1,
		Title:         "Set count",
		Description:   "Sets the counter\u200b",
		Targets:       []pluginsdk.TargetKind{"test/counter"},
		Reversibility: pluginsdk.ReversibilitySelfHealing,
		Risk:          pluginsdk.RiskBounded,
		Params: []pluginsdk.ToolParam{
			{Name: "count", Description: "New value", Type: pluginsdk.ParamInt, Required: true, Min: 0, Max: 10},
		},
	}, {
		Name:          "put_count",
		Version:       1,
		Title:         "Put count",
		Description:   "Sets the counter in a way that can be undone",
		Targets:       []pluginsdk.TargetKind{"test/counter"},
		Reversibility: pluginsdk.ReversibilityReversible,
		Inverse:       "put_count",
		Risk:          pluginsdk.RiskCostly,
		Params: []pluginsdk.ToolParam{
			{Name: "count", Description: "New value", Type: pluginsdk.ParamInt, Required: true, Min: 0, Max: 10},
		},
	}, {
		Name:          "drop_counter",
		Version:       1,
		Title:         "Drop counter",
		Description:   "Deletes the counter",
		Targets:       []pluginsdk.TargetKind{"test/counter"},
		Reversibility: pluginsdk.ReversibilityIrreversible,
		Risk:          pluginsdk.RiskDestructive,
	}}
}

// current is the counter's value, which put_count and drop_counter use as the precondition.
func current(raw pluginsdk.RawConfig) string {
	data, err := os.ReadFile(raw["state_file"].(string))
	if err != nil {
		return "0"
	}
	return string(data)
}

func (s *Source) PlanTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if err := noteEnv(raw); err != nil {
		return nil, err
	}
	if err := begin(ctx, raw); err != nil {
		return nil, err
	}
	count, _ := req.IntParam("count")
	plan := &pluginsdk.ToolPlan{Target: "counter", TargetKind: "test/counter", Summary: fmt.Sprintf("set to %d", count) + say(ctx, raw, "plan"), Precondition: "v1"}
	switch req.Tool {
	case "drop_counter":
		plan.Summary, plan.Precondition = "delete the counter", current(raw)
	case "put_count":
		plan.Precondition = current(raw)
	}
	return plan, nil
}

func hold(ctx context.Context, raw pluginsdk.RawConfig) error {
	path, _ := raw["hold_file"].(string)
	if path == "" {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	if err := os.WriteFile(path+".reached", nil, 0o600); err != nil {
		return err
	}
	for {
		if _, err := os.Stat(path); err != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == "read_file" {
		return readFile(ctx, raw, req)
	}
	count, _ := req.IntParam("count")
	if err := begin(ctx, raw); err != nil {
		return nil, err
	}
	if text := say(ctx, raw, "error"); text != "" {
		return nil, errors.New(text)
	}
	was := current(raw)
	if req.Tool != "set_count" && req.Precondition != was {
		return nil, status.Error(codes.FailedPrecondition, "the counter changed since it was planned")
	}
	if err := hold(ctx, raw); err != nil {
		return nil, err
	}
	if req.Tool == "drop_counter" {
		if err := os.Remove(raw["state_file"].(string)); err != nil {
			return nil, err
		}
		return &pluginsdk.ToolResult{Target: "counter", TargetKind: "test/counter", Summary: "deleted the counter"}, nil
	}
	if err := os.WriteFile(raw["state_file"].(string), []byte(strconv.FormatInt(count, 10)), 0o600); err != nil {
		return nil, err
	}
	result := &pluginsdk.ToolResult{Target: "counter", TargetKind: "test/counter", Summary: fmt.Sprintf("set to %d", count)}
	if req.Tool == "put_count" {
		n, err := strconv.Atoi(was)
		if err != nil {
			return nil, err
		}
		result.Undo = &pluginsdk.ToolRequest{Tool: "put_count", Params: map[string]any{"count": n}}
	}
	return result, nil
}

func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{Name: "file_added", Version: 1, Title: "File added", Description: "A file was added to a folder", Targets: []pluginsdk.TargetKind{"test/file"}}}
}

func (s *Source) Watch(ctx context.Context, raw pluginsdk.RawConfig, trigger string, _ map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	dir, _ := raw["events_dir"].(string)
	for ctx.Err() == nil {
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			if err := os.Remove(filepath.Join(dir, f.Name())); err != nil {
				return err
			}
			if err := emit(pluginsdk.TriggerEvent{Trigger: trigger, Target: pluginsdk.TriggerTarget{Kind: "test/file", Name: f.Name()}, ObservedAt: time.Now(), Fingerprint: f.Name()}); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Millisecond):
		}
	}
	return ctx.Err()
}

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta: pluginsdk.Meta{
			ID:          id,
			Name:        "Fake Actor",
			Description: "Test plugin for the tool host",
			Icon:        "faketools",
			Category:    "test",
			ConfigSpec:  pluginsdk.GenerateConfigSpec(Config{}),
		},
		Source: &Source{},
	})
}
