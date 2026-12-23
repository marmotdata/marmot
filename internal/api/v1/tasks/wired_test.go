package tasks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/marmotdata/marmot/internal/api/v1"
	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

// The settings in the file and the environment reach the agents of a whole server, on one where nothing can run tools. A process can hold one server, since its metrics are registered once.
func TestAServerRunsAgentsAsItsConfigurationSays(t *testing.T) {
	db := pgtest.TempDB(t)
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	conn := db.Config().ConnConfig
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, fmt.Appendf(nil, `
server:
  root_url: https://marmot.example.com
  encryption_key: %s
database:
  host: %s
  port: %d
  name: %s
  user: %s
  password: %s
  sslmode: disable
plugins:
  autoinstall: false
  updates:
    enabled: false
  local_runner:
    enabled: false
agents:
  tokens_per_month: 5000000
  defaults:
    max_steps: 7
  ceilings:
    max_rows: 40
`, crypto.EncodeKey(key), conn.Host, conn.Port, conn.Database, conn.User, conn.Password), 0o600))
	t.Setenv("MARMOT_AGENTS_CEILINGS_MAX_STEPS", "9")
	cfg, err := config.Load(path)
	require.NoError(t, err)

	server := v1.New(cfg, db, lookups.NewRecorder())
	t.Cleanup(server.Stop)
	mux := http.NewServeMux()
	server.RegisterRoutes(mux)
	server.StartAgents()
	server.StartLocalRunner()

	box, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	r := &rig{t: t, ctx: context.Background(), db: db, mux: mux, users: user.NewService(user.NewPostgresRepository(db))}
	r.auth = auth.NewService(auth.NewPostgresRepository(db), r.users, auth.WithSigningKeyEncryptor(box))
	ada, admin := r.person("ada", "admin")

	model := &llmtest.Scripted{Replies: []any{&llm.Reply{Text: "There are none yet.", Stop: llm.StopEnd}}}
	worker := &llmtest.Scripted{Replies: []any{
		&llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "1", Name: "submit_result", Input: json.RawMessage(`{"outcome":"completed","summary":"Nothing is wrong."}`)}}},
	}}
	require.NoError(t, server.ModelConnections().AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "scripted", Name: "Scripted", Model: "scripted", ContextTokens: 200_000, ReadOnly: true},
		Build: func(p modelconn.Purpose) (llm.ChatModel, error) {
			if p == modelconn.PurposeTasks {
				return worker, nil
			}
			return model, nil
		},
	}))

	var can tasksAPI.CapabilitiesAnswer
	r.ok(admin, http.StatusOK, "GET", "/api/v1/tasks/capabilities", nil, &can)
	assert.True(t, can.Enabled, can.Reason)
	assert.False(t, can.Actions, "nothing here runs tools")
	assert.Equal(t, core.Limits{MaxSteps: 7, MaxQueries: 20, MaxRows: 40, MaxTokens: 300000, TimeoutSeconds: 600}, can.Defaults, "the default rows follow the ceiling")
	assert.Equal(t, core.Limits{MaxSteps: 9, MaxQueries: 50, MaxRows: 40, MaxTokens: 2000000, TimeoutSeconds: 1800}, can.Ceilings)
	var o core.Overview
	r.ok(admin, http.StatusOK, "GET", "/api/v1/tasks/overview", nil, &o)
	assert.EqualValues(t, 5000000, o.Usage.TokensPerMonth)
	var src core.AlertSourceSecret
	r.ok(admin, http.StatusCreated, "POST", "/api/v1/task-alert-sources", core.AlertSourceInput{Name: "deploys", Provider: core.ProviderGeneric}, &src)
	assert.True(t, strings.HasPrefix(src.URL, "https://marmot.example.com/api/v1/hooks/tasks/"), src.URL)

	require.Equal(t, http.StatusOK, r.call(admin, "POST", "/api/v1/assistant/messages", `{"text":"which agents are there?"}`).Code)
	assert.True(t, slices.ContainsFunc(model.Tools, func(d llm.ToolDef) bool { return d.Name == "draft_agent" }), "chat drafts agents where nothing runs tools")
	assert.False(t, slices.ContainsFunc(model.Tools, func(d llm.ToolDef) bool { return d.Name == "run_action" }))

	it := r.agent(admin, func(in *core.Input) { in.Sources = nil })
	var run tasksAPI.RunAnswer
	r.ok(admin, http.StatusAccepted, "POST", "/api/v1/tasks/"+it.ID+"/runs", nil, &run)
	require.Eventually(t, func() bool {
		r.ok(admin, http.StatusOK, "GET", "/api/v1/task-runs/"+run.ID, nil, &run)
		return run.FinishedAt != nil
	}, time.Minute, 100*time.Millisecond)
	assert.Equal(t, core.StatusSucceeded, run.Status, run.Error)
	require.Eventually(t, func() bool {
		return r.id(`SELECT count(*)::text FROM notifications WHERE type = 'agent_result' AND user_id = $1`, ada.ID) == "1"
	}, 10*time.Second, 50*time.Millisecond, "its owner is told")

	require.Error(t, server.Actions().SetGuard(actions.OriginTaskRun, actions.Unguarded{}), "agents have a guard of their own")

	t.Run("agents hear of every event they are offered", func(t *testing.T) { hearsEveryEvent(t, r, admin, ada.ID) })
}
