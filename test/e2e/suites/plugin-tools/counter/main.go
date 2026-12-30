// Command counter is a plugin whose tools keep a number in a file, for the plugin-tools suite. Each time a tool that changes something runs it adds a line to a second file, so a test sees from outside what ran, how often and for whom.
//
// Its go.mod stays on plugin SDK v0.1.4, whose tools only agents may ask for, so the suite can tell what Marmot says of such a plugin in chat and over MCP. Do not raise it with the others.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	StateFile string `json:"state_file" validate:"required"`
}

type Source struct{}

func (Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, err
	}
	return raw, pluginsdk.ValidateStruct(config)
}

func (Source) Discover(context.Context, pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	return &pluginsdk.DiscoveryResult{}, nil
}

const kind = pluginsdk.TargetKind("e2e/counter")

func (Source) Tools() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{{
		Name: "get_count", Version: 1, Title: "Get count", Description: "Reads the counter",
		Targets: []pluginsdk.TargetKind{kind}, Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
	}, {
		Name: "put_count", Version: 1, Title: "Put count", Description: "Sets the counter",
		Targets: []pluginsdk.TargetKind{kind}, Reversibility: pluginsdk.ReversibilityReversible, Inverse: "put_count", Risk: pluginsdk.RiskCostly,
		Params: []pluginsdk.ToolParam{{Name: "count", Description: "New value", Type: pluginsdk.ParamInt, Required: true, Min: 0, Max: 100}},
	}, {
		Name: "drop_counter", Version: 1, Title: "Drop counter", Description: "Deletes the counter",
		Targets: []pluginsdk.TargetKind{kind}, Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskDestructive,
	}}
}

const target = "shelf/counter"

func read(raw pluginsdk.RawConfig) (file string, count int, err error) {
	file, _ = raw["state_file"].(string)
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return file, 0, status.Error(codes.FailedPrecondition, "there is no counter")
	}
	if err != nil {
		return file, 0, err
	}
	count, err = strconv.Atoi(string(data))
	return file, count, err
}

func (Source) PlanTool(_ context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	_, count, err := read(raw)
	if err != nil {
		return nil, err
	}
	plan := &pluginsdk.ToolPlan{Target: target, TargetKind: kind, Summary: fmt.Sprintf("Delete the counter, which is at %d", count), Precondition: strconv.Itoa(count)}
	if req.Tool == "put_count" {
		to, _ := req.IntParam("count")
		plan.Summary = fmt.Sprintf("Set the counter from %d to %d", count, to)
	}
	return plan, nil
}

func (Source) ExecuteTool(_ context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	file, count, err := read(raw)
	if err != nil {
		return nil, err
	}
	result := &pluginsdk.ToolResult{Target: target, TargetKind: kind}
	if req.Tool == "get_count" {
		result.Summary = fmt.Sprintf("The counter is at %d", count)
		result.Output, err = json.Marshal(map[string]int{"count": count})
		return result, err
	}
	if req.Precondition != strconv.Itoa(count) {
		return nil, status.Error(codes.FailedPrecondition, "the counter changed since it was planned")
	}
	ran := req.Tool
	switch req.Tool {
	case "put_count":
		to, _ := req.IntParam("count")
		ran = fmt.Sprintf("%s %d", ran, to)
		err = os.WriteFile(file, []byte(strconv.FormatInt(to, 10)), 0o600)
		result.Summary = fmt.Sprintf("Set the counter to %d", to)
		result.Undo = &pluginsdk.ToolRequest{Tool: "put_count", Params: map[string]any{"count": count}}
	case "drop_counter":
		err = os.Remove(file)
		result.Summary = "Deleted the counter"
	}
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(file+".ran", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = fmt.Fprintf(log, "%s for %s\n", ran, req.Identity)
	return result, errors.Join(err, log.Close())
}

func main() {
	pluginsdk.Serve(&pluginsdk.ServeConfig{
		Meta:   pluginsdk.Meta{ID: "e2ecounter", Name: "Counter", Description: "A counter in a file", Icon: "counter", Category: "test", ConfigSpec: pluginsdk.GenerateConfigSpec(Config{})},
		Source: Source{},
	})
}
