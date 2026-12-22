package actions

import (
	"errors"
	"strings"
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

// oldPluginSentence is what a plugin built before chat and MCP could run tools says to any origin but a task run, and nothing newer says.
const oldPluginSentence = "tools are only run by tasks"

const oldPluginMessage = "This plugin's installed version only runs tools for agents. Update the plugin to use it from chat or MCP."

func isOldPlugin(err error) bool {
	return err != nil && strings.Contains(err.Error(), oldPluginSentence)
}
