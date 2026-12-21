// Command toolcall drives a built bigquery plugin binary the way a Marmot host does, over the plugin gRPC protocol, for the calls the OSS server has no endpoint for: planning and executing tools, and previewing a table. It reads one JSON request on stdin and writes one JSON answer on stdout, each call in a fresh plugin process like the host's. The plugin inherits this process's environment, so BIGQUERY_EMULATOR_HOST set by the test reaches it.
//
//	{"binary": "/path/to/plugin", "config": {...}, "op": "plan" | "execute" | "preview", "request": {...ToolRequest}, "asset": {...Asset}, "timeout_seconds": 120}
//
// The answer is {"plan": ...}, {"result": ...} or {"columns": [...], "rows": [...]}, or {"error": "...", "code": "FailedPrecondition"} when the call is refused.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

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
	TimeoutSeconds int                   `json:"timeout_seconds"`
}

type output struct {
	Plan    *pluginsdk.ToolPlan   `json:"plan,omitempty"`
	Result  *pluginsdk.ToolResult `json:"result,omitempty"`
	Columns []string              `json:"columns,omitempty"`
	Rows    [][]any               `json:"rows,omitempty"`
	Error   string                `json:"error,omitempty"`
	Code    string                `json:"code,omitempty"`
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
