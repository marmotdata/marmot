// Command toolcall drives a built atlassian plugin binary the way a Marmot host does, over the plugin gRPC protocol, for the calls the OSS server has no endpoint for: planning and executing tools. It reads one JSON request on stdin and writes one JSON answer on stdout, each call in a fresh plugin process like the host's. The plugin process gets only the environment the request names, such as HTTPS_PROXY and SSL_CERT_FILE for the stack's proxy.
//
//	{"binary": "/path/to/plugin", "env": ["HTTPS_PROXY=..."], "config": {...}, "op": "plan" | "execute", "request": {...ToolRequest}}
//
// The answer is {"plan": ...} or {"result": ...}, or {"error": "...", "code": "FailedPrecondition"} when the call is refused.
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
	Env     []string              `json:"env"`
	Config  pluginsdk.RawConfig   `json:"config"`
	Op      string                `json:"op"`
	Request pluginsdk.ToolRequest `json:"request"`
}

type output struct {
	Plan   *pluginsdk.ToolPlan   `json:"plan,omitempty"`
	Result *pluginsdk.ToolResult `json:"result,omitempty"`
	Error  string                `json:"error,omitempty"`
	Code   string                `json:"code,omitempty"`
}

func main() {
	var in input
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		fmt.Fprintln(os.Stderr, "reading the request:", err)
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bin := plugintest.Binary{Path: in.Binary}.With(pluginsdk.OpenOptions{Env: in.Env})

	var out output
	var err error
	switch in.Op {
	case "plan":
		out.Plan, err = bin.PlanTool(ctx, in.Config, in.Request)
	case "execute":
		out.Result, err = bin.ExecuteTool(ctx, in.Config, in.Request)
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
