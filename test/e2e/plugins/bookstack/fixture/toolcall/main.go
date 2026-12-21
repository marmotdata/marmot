// Command toolcall drives a built bookstack plugin binary the way a Marmot host does, over the plugin gRPC protocol, for the calls the OSS server has no endpoint for: planning and executing tools, and watching a trigger. It reads one JSON request on stdin and writes one JSON answer on stdout, each call in a fresh plugin process like the host's.
//
//	{"binary": "/path/to/plugin", "config": {...}, "op": "plan" | "execute" | "watch", "request": {...ToolRequest}, "trigger": "...", "params": {...}, "timeout_seconds": 150, "events": 2}
//
// The answer is {"plan": ...}, {"result": ...} or {"event": ...}, or {"error": "...", "code": "FailedPrecondition"} when the call is refused. A watch prints {"watching": true} on its own line as soon as the plugin has accepted it, then answers with each event up to the number events asks for (one by default), or an error when none arrives within timeout_seconds.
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
	Trigger        string                `json:"trigger"`
	Params         map[string]any        `json:"params"`
	TimeoutSeconds int                   `json:"timeout_seconds"`
	Events         int                   `json:"events"`
}

type output struct {
	Plan   *pluginsdk.ToolPlan     `json:"plan,omitempty"`
	Result *pluginsdk.ToolResult   `json:"result,omitempty"`
	Event  *pluginsdk.TriggerEvent `json:"event,omitempty"`
	Error  string                  `json:"error,omitempty"`
	Code   string                  `json:"code,omitempty"`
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

// watch opens the plugin and starts the trigger, prints each event but the last as an answer line of its own, and returns the last: the one the watch was asked to wait for with events, or the first by default.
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
	for n := 1; ; n++ {
		ev, err := stream.Recv()
		if err != nil || n >= max(in.Events, 1) {
			return ev, err
		}
		if err := json.NewEncoder(os.Stdout).Encode(output{Event: ev}); err != nil {
			return nil, err
		}
	}
}
