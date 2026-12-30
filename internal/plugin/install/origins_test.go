package install

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// sdkForEveryOrigin is the first plugin-sdk whose plugins run their tools for people in chat and over MCP as well as for agents.
const sdkForEveryOrigin = "v0.1.5"

// TestToolsAnswerEveryOrigin holds every plugin to an SDK that takes each kind of origin. MARMOT_TEST_PLUGINS names the plugins to build and ask as well, or all of them, as make verify-plugin does for its own.
func TestToolsAnswerEveryOrigin(t *testing.T) {
	mods, err := filepath.Glob(filepath.Join("..", "..", "..", "plugins", "*", "go.mod"))
	require.NoError(t, err)
	require.NotEmpty(t, mods)
	chosen := strings.Split(os.Getenv("MARMOT_TEST_PLUGINS"), ",")
	for _, mod := range mods {
		dir := filepath.Dir(mod)
		name := filepath.Base(dir)
		data, err := os.ReadFile(mod)
		require.NoError(t, err)
		parsed, err := modfile.ParseLax(mod, data, nil)
		require.NoError(t, err)
		i := slices.IndexFunc(parsed.Require, func(r *modfile.Require) bool { return r.Mod.Path == "github.com/marmotdata/plugin-sdk" })
		if !assert.GreaterOrEqual(t, i, 0, "%s does not require plugin-sdk", name) {
			continue
		}
		assert.GreaterOrEqual(t, semver.Compare(parsed.Require[i].Mod.Version, sdkForEveryOrigin), 0, "%s is on plugin-sdk %s, so its tools only run for agents: it needs %s or later", name, parsed.Require[i].Mod.Version, sdkForEveryOrigin)
		if chosen[0] == "all" || slices.Contains(chosen, name) {
			t.Run(name, func(t *testing.T) { answersEveryOrigin(t, dir) })
		}
	}
}

// answersEveryOrigin asks a built plugin for each of its tools with a parameter none has, so nothing runs. A plugin looks at the origin before the parameters, so an origin it takes gets the answer about the parameter.
func answersEveryOrigin(t *testing.T, dir string) {
	t.Setenv("GOWORK", "off")
	plugin := plugintest.Build(t, dir)
	meta, err := plugin.Meta(t.Context())
	require.NoError(t, err)
	if len(meta.Tools) == 0 {
		t.Skip("has no tools")
	}
	ask := func(tool, origin string) string {
		_, err := plugin.ExecuteTool(t.Context(), pluginsdk.RawConfig{}, pluginsdk.ToolRequest{
			Tool: tool, Params: map[string]any{"no_such_parameter": "1"}, Identity: "user:alice@example.com", Origin: origin, Precondition: "1",
		})
		require.Equal(t, codes.InvalidArgument, status.Code(err), "%s from %s: %v", tool, origin, err)
		return status.Convert(err).Message()
	}
	for _, tool := range meta.Tools {
		assert.Contains(t, ask(tool.Name, "nobody:1"), "origin", tool.Name)
		for _, kind := range []pluginsdk.OriginKind{pluginsdk.OriginTaskRun, pluginsdk.OriginChatTurn, pluginsdk.OriginMCPCall} {
			assert.Contains(t, ask(tool.Name, pluginsdk.ToolOrigin{Kind: kind, ID: "1"}.String()), "no_such_parameter", "%s from %s", tool.Name, kind)
		}
	}
}

// signsATask is source that words or reads a change's origin as a task run.
var signsATask = regexp.MustCompile(`TaskRunOrigin|OriginTaskRun|\^task_run:|"[^"\n]*Marmot,? task`)

// TestNoPluginSignsChatOrMCPAsATask requires every plugin that can sign a change as a task run to have a test of what it writes for the other origins.
func TestNoPluginSignsChatOrMCPAsATask(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("..", "..", "..", "plugins", "*"))
	require.NoError(t, err)
	signing := 0
	for _, dir := range dirs {
		sources, err := filepath.Glob(filepath.Join(dir, "*", "*.go"))
		require.NoError(t, err)
		signs, chat, mcp := false, false, false
		for _, source := range sources {
			data, err := os.ReadFile(source)
			require.NoError(t, err)
			if !strings.HasSuffix(source, "_test.go") {
				signs = signs || signsATask.Match(data)
				continue
			}
			chat = chat || strings.Contains(string(data), `"chat_turn:`)
			mcp = mcp || strings.Contains(string(data), `"mcp_call:`)
		}
		if signs {
			signing++
			assert.True(t, chat && mcp, "%s signs changes as a task run: test what it writes for chat_turn: and mcp_call: as well", filepath.Base(dir))
		}
	}
	assert.NotZero(t, signing)
}
