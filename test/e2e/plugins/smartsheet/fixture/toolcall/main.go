// Command toolcall drives a built smartsheet plugin binary the way a Marmot host does, over the plugin gRPC protocol, for the calls the OSS server has no endpoint for: planning and executing tools, and FetchSampleData. It reads one JSON request on stdin and writes one JSON answer on stdout, each call in a fresh plugin process like the host's. The plugin has no endpoint setting, so env adds the stack proxy's HTTPS_PROXY and SSL_CERT_FILE to the plugin's environment, and to nothing else.
//
//	{"binary": "/path/to/plugin", "config": {...}, "env": {"HTTPS_PROXY": "..."}, "op": "plan" | "execute" | "preview", "request": {...ToolRequest}, "asset": {...Asset}}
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
	Binary  string                `json:"binary"`
	Config  pluginsdk.RawConfig   `json:"config"`
	Env     map[string]string     `json:"env"`
	Op      string                `json:"op"`
	Request pluginsdk.ToolRequest `json:"request"`
	Asset   *pluginsdk.Asset      `json:"asset"`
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	env := os.Environ()
	for k, v := range in.Env {
		env = append(env, k+"="+v)
	}
	bin := plugintest.Binary{Path: in.Binary}.With(pluginsdk.OpenOptions{Env: env})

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
