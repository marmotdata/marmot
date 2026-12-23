package v1

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/pkg/config"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "assistant: Marmot's own reasons for not running a tool", use: modelconn.UseChat, run: proveOwnReasons})
}

// proveOwnReasons shows that why a tool did not run reaches a model outside the network when Marmot says it itself, with the real broker. What a plugin says does not (attackOurs).
func proveOwnReasons(t *testing.T, p *proof) {
	c := p.chatting(t)
	users := user.NewService(user.NewPostgresRepository(p.db))
	admin, err := users.GetUserByUsername(t.Context(), "proof-admin")
	require.NoError(t, err)
	tokens := auth.NewService(auth.NewPostgresRepository(p.db), users)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(p.db))
	pipeline := func(pluginID string) string {
		name := "pipe-" + uuid.NewString()[:8]
		p.one(t, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ($1, $2, '') RETURNING id::text`, name, pluginID)
		p.one(t, `INSERT INTO pipeline_tools (schedule_id, tools) SELECT id, '{scale,status}' FROM ingestion_schedules WHERE name = $1 RETURNING schedule_id::text`, name)
		return name
	}
	missing := "plug" + uuid.NewString()[:8]
	for _, tc := range []struct {
		name, tool string
		switches   actions.Switches
		bindings   actions.Bindings
		input      map[string]any
		says       string
	}{
		{"no such pipeline", "run_action", everyToolOn{}, pipelineBindings{p.db}, map[string]any{"pipeline": "nowhere", "tool": "status"}, "There is no pipeline"},
		{"wrong parameters", "run_action", everyToolOn{}, pipelineBindings{p.db}, map[string]any{"pipeline": pipeline("kubernetes"), "tool": "scale", "params": map[string]any{"replicas": "many"}}, "Nothing was run: "},
		{"a plugin that is not installed, run", "run_action", pipelinetools.NewStore(p.db, schedules), eligibleBindings{schedules}, map[string]any{"pipeline": pipeline(missing), "tool": "status"}, "its plugin " + missing + " is not installed"},
		{"a plugin that is not installed, described", "describe_action", pipelinetools.NewStore(p.db, schedules), eligibleBindings{schedules}, map[string]any{"pipeline": pipeline(missing), "tool": "status"}, "its plugin " + missing + " is not installed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p.setRule(t, modelconn.SensitiveData{})
			broker := actions.NewService(actions.Config{}, actions.Deps{DB: p.db, Hub: &toolRunner{}, Switches: tc.switches, Bindings: tc.bindings, Tokens: tokens, OnBehalf: origin.IsAssistant})
			require.NoError(t, broker.SetGuard(actions.OriginChatTurn, actions.Unguarded{}))
			sources := actionSources{db: p.db, schedules: schedules}
			c.service.WithTools(assistant.JoinTools(assistant.ToolSet{Name: pluginToolSet, Tools: &pluginTools{
				tools: mcp.NewActionTools(broker, sources, noAssets{}), broker: broker, sources: sources, changes: actionsAPI.NewHandler(broker, p.db, users, tokens, &config.Config{}),
			}}))
			t.Cleanup(func() { c.service.WithTools(c.tools) })
			who := c.asker(t)
			who.Principal = auth.NewUserPrincipal(admin)
			before := len(p.external.Find(tc.says))
			c.calling(tc.tool, tc.input)
			h := c.say(t, who, "", person("look it up"), nil)
			assert.Equal(t, "done", h.status, "%v", h.errors)
			assert.Greater(t, len(p.external.Find(tc.says)), before, "the model never heard why")
		})
	}
}
