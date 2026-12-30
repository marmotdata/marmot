package actions

import (
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// OriginKind is the kind of thing that asks for a tool. An origin is otherwise an opaque string here.
type OriginKind string

const (
	OriginTaskRun  OriginKind = "task_run"
	OriginChatTurn OriginKind = "chat_turn"
	OriginMCPCall  OriginKind = "mcp_call"
)

// maxOrigin is the most the plugin SDK takes for an origin, less one so it always fits its column.
const maxOrigin = 255

var errOrigin = errors.New("the origin must be task_run:<id>, chat_turn:<id> or mcp_call:<id>")

// Origin joins a kind and an id.
func Origin(kind OriginKind, id string) string { return string(kind) + ":" + id }

// parseOrigin returns the kind of an origin. The plugin SDK's ParseOrigin takes its place, and OriginKind and its constants the SDK's own, once go.mod requires a release that has them.
func parseOrigin(s string) (OriginKind, error) {
	kind, id, ok := strings.Cut(s, ":")
	if !ok || id == "" || len(s) > maxOrigin || strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return "", errOrigin
	}
	switch k := OriginKind(kind); k {
	case OriginTaskRun, OriginChatTurn, OriginMCPCall:
		return k, nil
	}
	return "", errOrigin
}

// oldPluginAnswer is all that a plugin built before chat and MCP could run tools says to any origin but a task run, as an invalid argument or, when the serving process asks first, a refusal. Either way nothing ran.
const oldPluginAnswer = "origin %q is not a task run: tools are only run by tasks, as task_run:<id>"

// refusedByProcess is what a serving process puts before a refusal of its own.
const refusedByProcess = "refused by the serving process: "

const oldPluginMessage = "The installed version of this plugin runs its tools only for agents, not from chat or MCP. An agent can make this change."

// oldRunnerMessage is that for a plugin served from outside Marmot, whose version is that of its runner.
const oldRunnerMessage = "The runner for this pipeline is of a version that runs tools only for agents, not from chat or MCP. Whoever runs it can update it, and an agent can make this change."

// ErrPluginOutdated is what a refusal is when the pipeline's plugin was built before chat and MCP could run tools. errors.As with a PluginOutdatedError says which pipeline.
var ErrPluginOutdated = errors.New("the plugin's version only runs tools for agents")

// PluginOutdatedError is a Refusal that asking again does not change while the plugin of Pipeline stays at its version. Whether a later one takes other callers is not known here.
type PluginOutdatedError struct {
	Refusal
	// Pipeline is the pipeline's name.
	Pipeline string
	// Runner is set when a runner outside Marmot has the plugin, whose version is not Marmot's to change.
	Runner bool
}

func (e *PluginOutdatedError) Unwrap() []error { return []error{&e.Refusal, ErrPluginOutdated} }

func pluginOutdated(pipeline string, runner bool) error {
	message := oldPluginMessage
	if runner {
		message = oldRunnerMessage
	}
	return &PluginOutdatedError{Refusal: Refusal{Denied: true, Message: message}, Pipeline: pipeline, Runner: runner}
}

// isOldPlugin reports whether err is that answer to origin and nothing more. The same words within some other failure say nothing about the plugin's age, and may come after it changed something. No plugin refuses a task run this way.
func isOldPlugin(origin string, err error) bool {
	if kind, perr := parseOrigin(origin); perr != nil || kind == OriginTaskRun {
		return false
	}
	st, answer := status.Convert(err), fmt.Sprintf(oldPluginAnswer, origin)
	return st.Code() == codes.InvalidArgument && st.Message() == answer || st.Code() == codes.PermissionDenied && st.Message() == refusedByProcess+answer
}
