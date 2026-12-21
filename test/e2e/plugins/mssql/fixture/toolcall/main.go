// Command toolcall drives a built mssql plugin binary the way a Marmot host does, over the plugin gRPC protocol, for the calls the OSS server has no endpoint for: planning and executing tools, FetchSampleData and watching a trigger. It reads one JSON request on stdin and writes one JSON answer on stdout, each call in a fresh plugin process like the host's.
//
//	{"binary": "/path/to/plugin", "config": {...}, "op": "plan" | "execute" | "preview" | "watch", "request": {...ToolRequest}, "asset": {...Asset}, "trigger": "...", "params": {...}, "timeout_seconds": 150}
//
// The answer is {"plan": ...}, {"result": ...}, {"columns": [...], "rows": [...]} or {"event": ...}, or {"error": "...", "code": "FailedPrecondition"} when the call is refused. A watch prints {"watching": true} on its own line as soon as the plugin has accepted it, then answers with the first event, or an error when none arrives within timeout_seconds.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/hashicorp/go-hclog"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"google.golang.org/grpc/status"
)

type input struct {
	Binary         string                `json:"binary"`
	Config         pluginsdk.RawConfig   `json:"config"`
	Op             string                `json:"op"`
	Request        pluginsdk.ToolRequest `json:"request"`
	Asset          *pluginsdk.Asset      `json:"asset"`
	Trigger        string                `json:"trigger"`
	Params         map[string]any        `json:"params"`
	TimeoutSeconds int                   `json:"timeout_seconds"`
}

type output struct {
	Plan    *pluginsdk.ToolPlan     `json:"plan,omitempty"`
	Result  *pluginsdk.ToolResult   `json:"result,omitempty"`
	Event   *pluginsdk.TriggerEvent `json:"event,omitempty"`
	Columns []string                `json:"columns,omitempty"`
	Rows    [][]any                 `json:"rows,omitempty"`
	Error   string                  `json:"error,omitempty"`
	Code    string                  `json:"code,omitempty"`
}

func main() {
	var in input
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		fmt.Fprintln(os.Stderr, "reading the request:", err)
		os.Exit(2)
	}
	timeout := 2 * time.Minute
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	bin := plugintest.Binary{Path: in.Binary}

	var out output
	var err error
	switch in.Op {
	case "plan":
		out.Plan, err = bin.PlanTool(ctx, in.Config, in.Request)
	case "execute":
		out.Result, err = bin.ExecuteTool(ctx, in.Config, in.Request)
	case "preview":
		out.Columns, out.Rows, err = bin.FetchSampleData(ctx, in.Config, in.Asset)
	case "watch":
		out.Event, err = watch(ctx, in)
	default:
		fmt.Fprintf(os.Stderr, "unknown op %q\n", in.Op)
		os.Exit(2)
	}
	if err != nil {
		out = output{Error: err.Error(), Code: status.Code(err).String()}
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, "writing the answer:", err)
		os.Exit(2)
	}
}

// watch opens the plugin, starts the trigger and returns its first event.
func watch(ctx context.Context, in input) (*pluginsdk.TriggerEvent, error) {
	sum, err := pluginsdk.HashBinary(in.Binary)
	if err != nil {
		return nil, err
	}
	process, err := pluginsdk.OpenWithOptions(in.Binary, sum, hclog.NewNullLogger(), pluginsdk.OpenOptions{})
	if err != nil {
		return nil, err
	}
	defer process.Kill()
	stream, err := process.Source.WatchTrigger(ctx, in.Config, in.Trigger, in.Params)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	fmt.Println(`{"watching": true}`)
	return stream.Recv()
}
