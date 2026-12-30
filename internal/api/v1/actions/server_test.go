//go:build linux

package actions_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/marmotdata/marmot/internal/api/v1"
	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	pipelinetoolsAPI "github.com/marmotdata/marmot/internal/api/v1/pipelinetools"
	core "github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

// caller is one way of reaching the API: a token, an API key, or neither.
type caller struct {
	token, apiKey string
	assistant     bool
}

type rig struct {
	t         *testing.T
	ctx       context.Context
	db        *pgxpool.Pool
	server    *v1.Server
	mux       *http.ServeMux
	users     user.Service
	auth      auth.Service
	schedules *runs.ScheduleService
	state     string
	plugins   string
}

// oldSDK is a go.mod like Marmot's own with the last plugin SDK whose tools take no call from chat or MCP.
func oldSDK(t *testing.T) string {
	t.Helper()
	const (
		module  = "github.com/marmotdata/plugin-sdk"
		version = "v0.1.4"
		sums    = module + " " + version + " h1:tqJszB9Hcm3Du1YNgrkg7jwKm1GBB/oczsdLfW7+FmI=\n" + module + " " + version + "/go.mod h1:Il3ANbWUY7/6awq1vUn9/PGfjiOhaU87F4V0iEhrpTA=\n"
	)
	mod := filepath.Join(t.TempDir(), "go.mod")
	current, err := os.ReadFile("../../../../go.mod")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(mod, current, 0o600)) //nolint:gosec // a copy of our own go.mod in a temporary folder
	out, err := exec.Command("go", "mod", "edit", "-require="+module+"@"+version, mod).CombinedOutput()
	require.NoError(t, err, "%s", out)
	sum, err := os.ReadFile("../../../../go.sum")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(mod), "go.sum"), append(sum, sums...), 0o600)) //nolint:gosec // as above
	return mod
}

// newRig is a whole server with the local runner on and a plugin whose tools keep a counter in a file. A process can hold one server, since its metrics are registered once.
func newRig(t *testing.T) *rig {
	t.Helper()
	db := pgtest.TempDB(t)
	r := &rig{t: t, ctx: context.Background(), db: db, mux: http.NewServeMux(), state: filepath.Join(t.TempDir(), "state"), plugins: t.TempDir()}
	t.Setenv(plugin.PluginsDirEnvVar, r.plugins)
	path := filepath.Join(t.TempDir(), "marmot-plugin-faketools")
	cmd := exec.Command("go", "build", "-modfile", oldSDK(t), "-o", path, ".") //nolint:gosec // fixed arguments and temporary paths
	cmd.Dir = "../../../plugin/testdata/faketools"
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "building the fake plugin: %s", out)
	plugin.LoadBinary(path)
	plugin.GetLoadState().MarkReady()

	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	conn := db.Config().ConnConfig
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://marmot.example.com"
	cfg.Server.EncryptionKey = crypto.EncodeKey(key)
	cfg.Database.Host, cfg.Database.Port, cfg.Database.Name = conn.Host, int(conn.Port), conn.Database
	cfg.Database.User, cfg.Database.Password, cfg.Database.SSLMode = conn.User, conn.Password, "disable"
	cfg.Plugins.LocalRunner.Enabled = true
	cfg.Plugins.AllowedFilePaths = []string{filepath.Dir(r.state)}
	r.server = v1.New(cfg, db, lookups.NewRecorder())
	t.Cleanup(r.server.Stop)
	r.server.RegisterRoutes(r.mux)
	// The default policy takes approvals given in advance once the local runner does, and only the test about that wants them
	policy := strings.Replace(pluginserve.DefaultLocalPolicy, "  standing: true ", "  standing: false ", 1)
	require.NoError(t, os.WriteFile(r.policyFile(), []byte(policy), 0o600))
	r.server.StartLocalRunner()
	require.NoError(t, r.server.Actions().SetGuard(core.OriginTaskRun, core.Unguarded{}))

	r.users = user.NewService(user.NewPostgresRepository(db))
	encryptor, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	r.auth = auth.NewService(auth.NewPostgresRepository(db), r.users, auth.WithSigningKeyEncryptor(encryptor))
	r.schedules = runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	return r
}

func (r *rig) policyFile() string { return filepath.Join(r.plugins, "local-runner-policy.yaml") }

// call sends a request through the server's own routes.
func (r *rig) call(c caller, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "192.0.2.10:1234"
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.apiKey != "" {
		req.Header.Set("X-API-Key", c.apiKey)
	}
	if c.assistant {
		req = req.WithContext(origin.WithAssistant(req.Context()))
	}
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, req)
	return w
}

// ok is call for a request that must be answered with status, and decodes the answer into out.
func (r *rig) ok(c caller, status int, method, path, body string, out any) {
	r.t.Helper()
	w := r.call(c, method, path, body)
	require.Equal(r.t, status, w.Code, "%s %s: %s", method, path, w.Body)
	if out != nil {
		// What an earlier answer had and this one leaves out must not stay.
		reflect.ValueOf(out).Elem().SetZero()
		require.NoError(r.t, json.Unmarshal(w.Body.Bytes(), out), w.Body.String())
	}
}

func (r *rig) refused(c caller, status int, code, method, path, body string) {
	r.t.Helper()
	w := r.call(c, method, path, body)
	assert.Equal(r.t, status, w.Code, "%s %s: %s", method, path, w.Body)
	assert.Equal(r.t, code, codeOf(w), "%s %s: %s", method, path, w.Body)
}

func codeOf(w *httptest.ResponseRecorder) string {
	var e common.CodedError
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return e.Code
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	_, err := r.db.Exec(r.ctx, sql, args...)
	require.NoError(r.t, err)
}

func (r *rig) person(name, role string) (*user.User, caller) {
	r.t.Helper()
	u, err := r.users.Create(r.ctx, user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
	require.NoError(r.t, err)
	r.exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
	token, err := r.auth.GenerateToken(r.ctx, u, nil)
	require.NoError(r.t, err)
	return u, caller{token: token}
}

// role makes a role that grants just these permissions, each as resource:action.
func (r *rig) role(name string, permissions ...string) string {
	r.t.Helper()
	r.exec(`INSERT INTO roles (name, description) VALUES ($1, 'for a test')`, name)
	r.exec(`INSERT INTO role_permissions (role_id, permission_id)
		SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = $1 AND p.resource_type || ':' || p.action = ANY($2)`, name, permissions)
	return name
}

func (r *rig) apiKey(u *user.User) caller {
	r.t.Helper()
	k, err := r.users.CreateAPIKey(r.ctx, u.ID, uuid.NewString(), nil)
	require.NoError(r.t, err)
	return caller{apiKey: k.Key}
}

// serviceAccount is one that may do everything.
func (r *rig) serviceAccount() caller {
	r.t.Helper()
	var role string
	require.NoError(r.t, r.db.QueryRow(r.ctx, `SELECT id::text FROM roles WHERE name = 'admin'`).Scan(&role))
	sas := serviceaccount.NewService(serviceaccount.NewPostgresRepository(r.db))
	sa, err := sas.Create(r.ctx, serviceaccount.CreateInput{Name: "deploys", RoleIDs: []string{role}}, nil)
	require.NoError(r.t, err)
	k, err := sas.CreateAPIKey(r.ctx, sa.ID, "test", nil)
	require.NoError(r.t, err)
	return caller{apiKey: k.Key}
}

func (r *rig) counter() string {
	data, err := os.ReadFile(r.state)
	require.NoError(r.t, err)
	return string(data)
}

// ask has a task ask for a change as someone, since the fixture is built with a plugin SDK whose tools take no other origin.
func (r *rig) ask(by *user.User, pipeline, tool string, params map[string]any) *core.Proposal {
	r.t.Helper()
	out, err := r.server.Actions().Propose(r.ctx, core.Request{
		By: auth.NewUserPrincipal(by), Origin: core.Origin(core.OriginTaskRun, uuid.NewString()), Pipeline: pipeline, Tool: tool, Params: params, Reason: "The counter is off by two",
	})
	require.NoError(r.t, err)
	require.NotNil(r.t, out.Proposal)
	return out.Proposal
}

func approval(version, typed string) string {
	b, _ := json.Marshal(map[string]string{"version": version, "typed": typed})
	return string(b)
}

const base = "/api/v1/actions/"

// Everything here goes over HTTP to one server, whose local runner is a real process with a real plugin under it.
func TestToolsOverTheAPI(t *testing.T) {
	r := newRig(t)
	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	admin, asAdmin := r.person("ada", "admin")
	alice, asAlice := r.person("alice", "user")
	bob, asBob := r.person("bob", "user")
	schedule, err := r.schedules.CreateSchedule(r.ctx, "counter", "faketools", map[string]any{"state_file": r.state, "note": "hunter2"}, "0 3 * * *", true, false, false, &alice.ID)
	require.NoError(t, err)
	r.exec(`UPDATE ingestion_schedules SET owner_user_id = $1 WHERE id = $2`, alice.ID, schedule.ID)
	tools := "/api/v1/pipeline-tools/" + schedule.ID

	t.Run("tools are switched on and served", func(t *testing.T) {
		r.t = t
		var before pipelinetoolsAPI.PipelineTools
		r.ok(asAlice, http.StatusOK, http.MethodGet, tools, "", &before)
		require.Len(t, before.Tools, 3)
		inverses := map[string]string{}
		for _, tool := range before.Tools {
			inverses[tool.Name] = tool.Inverse
		}
		assert.Equal(t, map[string]string{"set_count": "", "put_count": "put_count", "drop_counter": ""}, inverses)
		assert.False(t, before.CanSwitchOn.Allowed)
		assert.Equal(t, "not_allowed", before.CanSwitchOn.Code)
		assert.False(t, before.Connected)

		r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodPut, tools, `{"tools":["put_count"]}`)
		r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodPut, tools, `{"tools":["no_such_tool"],"triggers":{}}`)
		r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodPut, tools, `{"tools":[],"triggers":{},"tool":[]}`)
		r.refused(asAdmin, http.StatusRequestEntityTooLarge, "too_large", http.MethodPut, tools, `{"tools":["`+strings.Repeat("a", 300<<10)+`"],"triggers":{}}`)
		r.refused(asAdmin, http.StatusNotFound, "not_found", http.MethodPut, "/api/v1/pipeline-tools/"+uuid.NewString(), `{"tools":[],"triggers":{}}`)
		r.refused(asAdmin, http.StatusNotFound, "not_found", http.MethodGet, "/api/v1/pipeline-tools/counter", "")
		byAssistant := asAdmin
		byAssistant.assistant = true
		r.refused(byAssistant, http.StatusForbidden, "not_allowed", http.MethodPut, tools, `{"tools":["put_count"],"triggers":{}}`)

		// The switch for reading carries no change
		r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodPut, tools, `{"tools":["put_count"],"triggers":{},"reads_only":true}`)

		// Whether a pipeline could have tools is known before it is saved, with the reason in the server's words
		check := "/api/v1/pipeline-tools/check"
		var can common.Option
		r.ok(asAdmin, http.StatusOK, http.MethodPost, check, `{"plugin_id":"faketools","config":{"note":"set"}}`, &can)
		assert.Equal(t, common.Option{Allowed: true}, can)
		r.ok(asAdmin, http.StatusOK, http.MethodPost, check, `{"plugin_id":"kelp/kelp"}`, &can)
		assert.Equal(t, "not_eligible", can.Code)
		assert.Contains(t, can.Reason, "community plugins")
		r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodPost, check, `{"config":{}}`)
		_, asKeeper := r.person("kay", r.role("keeper", "ingestion:manage"))
		can = common.Option{}
		r.ok(asKeeper, http.StatusOK, http.MethodPost, check, `{"plugin_id":"faketools"}`, &can)
		assert.False(t, can.Allowed)
		assert.Equal(t, "not_allowed", can.Code)

		// What cannot be recorded is not switched
		r.exec(`CREATE FUNCTION no_log() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the disk is full'; END $$`)
		r.exec(`CREATE TRIGGER no_log BEFORE INSERT ON task_action_events FOR EACH ROW EXECUTE FUNCTION no_log()`)
		w := r.call(asAdmin, http.MethodPut, tools, `{"tools":["put_count"],"triggers":{}}`)
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Equal(t, "failed", codeOf(w))
		assert.NotContains(t, w.Body.String(), "disk")
		r.exec(`DROP FUNCTION no_log CASCADE`)
		var after pipelinetoolsAPI.PipelineTools
		r.ok(asAdmin, http.StatusOK, http.MethodGet, tools, "", &after)
		for _, tool := range after.Tools {
			assert.False(t, tool.On, tool.Name)
		}

		r.ok(asAdmin, http.StatusOK, http.MethodPut, tools, `{"tools":["put_count","drop_counter"],"triggers":{}}`, &after)
		assert.Equal(t, "ada", after.UpdatedBy)
		r.ok(asAdmin, http.StatusOK, http.MethodPut, tools, `{"tools":["put_count","drop_counter"],"triggers":{},"reads_only":true}`, &after)
		assert.True(t, after.CanSwitchOn.Allowed)
		var actor, detail string
		require.NoError(t, r.db.QueryRow(r.ctx, `SELECT actor, body FROM task_action_events WHERE kind = $1 ORDER BY seq LIMIT 1`, pipelinetoolsAPI.EventChanged).Scan(&actor, &detail))
		assert.Equal(t, "user:ada", actor)
		assert.Contains(t, detail, "put_count")

		require.Eventually(t, func() bool {
			var state pipelinetoolsAPI.LocalRunnerState
			r.ok(asAdmin, http.StatusOK, http.MethodGet, "/api/v1/local-runner", "", &state)
			var now pipelinetoolsAPI.PipelineTools
			r.ok(asAlice, http.StatusOK, http.MethodGet, tools, "", &now)
			return state.Healthy && now.Connected
		}, 90*time.Second, 200*time.Millisecond)
		var list pipelinetoolsAPI.PipelineToolsList
		r.ok(asAlice, http.StatusOK, http.MethodGet, "/api/v1/pipeline-tools", "", &list)
		require.Len(t, list.Pipelines, 1)
		on := map[string]bool{}
		for _, tool := range list.Pipelines[0].Tools {
			on[tool.Name] = tool.On && tool.Serving
		}
		assert.Equal(t, map[string]bool{"set_count": false, "put_count": true, "drop_counter": true}, on)
		body := r.call(asAdmin, http.MethodGet, "/api/v1/local-runner", "").Body.String()
		assert.NotContains(t, body, r.plugins)
		assert.NotContains(t, body, "hunter2")
	})
	if t.Failed() {
		return
	}

	t.Run("a plugin too old for chat and MCP says so", func(t *testing.T) { r.t = t; testOldPlugin(t, r, alice, asAlice) })
	t.Run("a change is approved, run and undone", func(t *testing.T) { r.t = t; testApprovedRunAndUndone(t, r, alice, admin, asAlice, asAdmin) })
	t.Run("a plan that changed is not approved", func(t *testing.T) { r.t = t; testPlanChanged(t, r, alice, asAlice) })
	t.Run("a change that is not for someone looks missing", func(t *testing.T) { r.t = t; testNotForYou(t, r, alice, asBob) })
	t.Run("only a person decides", func(t *testing.T) { r.t = t; testOnlyAPersonDecides(t, r, admin, asAdmin) })
	t.Run("changes are listed by state, pipeline and who they wait for", func(t *testing.T) { r.t = t; testListing(t, r, alice, asAlice, asBob, schedule.ID) })
	t.Run("a change taken back is told from one declined", func(t *testing.T) { r.t = t; testCancelled(t, r, alice, bob, asAlice, asAdmin) })
	t.Run("whoever asked withdraws a change with no permission to approve", func(t *testing.T) { r.t = t; testWithdrawn(t, r, alice) })
	t.Run("a destructive change takes two people or a typed name", func(t *testing.T) { r.t = t; testDestructive(t, r, bob, asAdmin, asAlice) })
	t.Run("an asset has the tools made for its type", func(t *testing.T) { r.t = t; testAssetTools(t, r, asAlice, schedule.ID) })
	t.Run("what is never done, and what is only approved each time", func(t *testing.T) { r.t = t; testRules(t, r, alice, asAdmin, asAlice, asBob, schedule.ID) })
	t.Run("the runner's default policy takes an approval given in advance", func(t *testing.T) { r.t = t; testDefaultPolicy(t, r, alice, asAlice) })
	t.Run("everything is paused and resumed", func(t *testing.T) { r.t = t; testPausing(t, r, admin, asAdmin, alice, asAlice) })
	t.Run("every route asks for its permissions", func(t *testing.T) { r.t = t; testPermissions(t, r, schedule.ID) })
	t.Run("the log still holds", func(t *testing.T) {
		r.t = t
		var v core.LogVerification
		r.ok(asAdmin, http.StatusOK, http.MethodGet, base+"log/verify", "", &v)
		assert.True(t, v.Valid, v.Problem)
		r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodGet, base+"log/verify?entries=3", "")

		w := r.call(asAdmin, http.MethodGet, base+"log/export", "")
		require.Equal(t, http.StatusOK, w.Code)
		exported, err := core.VerifyExport(w.Body, core.LogHead{Entries: v.Entries, Head: v.Head})
		require.NoError(t, err)
		assert.Equal(t, v, *exported)
		var page actionsAPI.LogPage
		r.ok(asAdmin, http.StatusOK, http.MethodGet, base+"log?kind=approved&actor=user:alice&limit=1", "", &page)
		require.Len(t, page.Entries, 1)
		assert.Equal(t, []string{"approved", "user:alice"}, []string{page.Entries[0].Kind, page.Entries[0].Actor})
		r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodGet, base+"log?since=yesterday", "")
	})
}

// The fixture is built with an older plugin SDK, whose tools take no call from chat or MCP. Whoever asks is told which plugin to update, and nothing runs.
func testOldPlugin(t *testing.T, r *rig, alice *user.User, asAlice caller) {
	const want = `The \"Fake Actor\" plugin of pipeline \"counter\" runs its tools only for agents`
	model := &llmtest.Scripted{Replies: []any{
		&llm.Reply{Calls: []llm.ToolCall{{ID: "1", Name: "run_action", Input: json.RawMessage(`{"pipeline":"counter","tool":"put_count","params":{"count":3}}`)}}, Stop: llm.StopToolUse},
		&llm.Reply{Text: "Only an agent can run it.", Stop: llm.StopEnd},
	}}
	require.NoError(t, r.server.ModelConnections().AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "scripted", Name: "Scripted", Model: "scripted", ContextTokens: 200_000, ReadOnly: true},
		Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return model, nil },
	}))
	w := r.call(asAlice, http.MethodPost, "/api/v1/assistant/messages", `{"text":"set the counter to 3"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, model.Turns, 2, w.Body.String())
	heard, err := json.Marshal(model.Turns[1])
	require.NoError(t, err)
	assert.Contains(t, string(heard), want)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run_action","arguments":{"pipeline":"counter","tool":"put_count","params":{"count":3}}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-API-Key", r.apiKey(alice).apiKey)
	w = httptest.NewRecorder()
	r.mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), want)
	assert.Equal(t, "5", r.counter())
}

func testApprovedRunAndUndone(t *testing.T, r *rig, alice, admin *user.User, as, asAdmin caller) {
	p := r.ask(alice, "counter", "put_count", map[string]any{"count": 3})
	var a actionsAPI.Action
	r.ok(as, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
	assert.Equal(t, core.StatusPending, a.Status)
	assert.True(t, a.Can.Approve.Allowed, a.Can.Approve.Reason)
	assert.True(t, a.Can.Reject.Allowed)
	assert.True(t, a.Can.Replan.Allowed, a.Can.Replan.Reason)
	assert.Equal(t, "not_undoable", a.Can.Undo.Code)
	assert.Equal(t, "5", r.counter(), "nothing runs before someone approves")
	// Notifications are written in the background.
	assert.Eventually(t, func() bool {
		var links int
		return r.db.QueryRow(r.ctx, `SELECT count(*) FROM notifications WHERE data->>'link' = $1`, "/actions/"+p.ID).Scan(&links) == nil && links > 0
	}, 10*time.Second, 20*time.Millisecond, "those who may approve are told where")

	r.refused(as, http.StatusBadRequest, "invalid", http.MethodPost, base+p.ID+"/approve", `{}`)
	r.refused(as, http.StatusBadRequest, "invalid", http.MethodPost, base+p.ID+"/approve", ``)
	r.refused(as, http.StatusConflict, "not_undoable", http.MethodPost, base+p.ID+"/undo", "")
	r.ok(as, http.StatusOK, http.MethodPost, base+p.ID+"/approve", approval(a.Version, ""), &a)
	require.Equal(t, core.StatusSucceeded, a.Status, a.Error)
	assert.Equal(t, "3", r.counter())
	assert.Equal(t, "closed", a.Can.Approve.Code)
	assert.Equal(t, "not_plannable", a.Can.Replan.Code)
	assert.True(t, a.Can.Undo.Allowed, a.Can.Undo.Reason)
	r.refused(as, http.StatusConflict, "closed", http.MethodPost, base+p.ID+"/approve", approval(a.Version, ""))
	r.refused(as, http.StatusConflict, "closed", http.MethodPost, base+p.ID+"/reject", "")
	r.refused(as, http.StatusConflict, "not_plannable", http.MethodPost, base+p.ID+"/replan", "")

	var undo actionsAPI.Action
	r.ok(asAdmin, http.StatusCreated, http.MethodPost, base+p.ID+"/undo", "", &undo)
	assert.Equal(t, "3", r.counter(), "an undo waits for approval too")
	assert.Equal(t, []string{admin.Name, admin.ID}, []string{undo.UndoAskedBy, undo.UndoAskedByID}, "the admin asked for it, not alice")
	var one actionsAPI.Action
	r.ok(as, http.StatusOK, http.MethodGet, base+undo.ID, "", &one)
	assert.Equal(t, []string{admin.Name, admin.ID}, []string{one.UndoAskedBy, one.UndoAskedByID})
	var all actionsAPI.ActionList
	r.ok(as, http.StatusOK, http.MethodGet, "/api/v1/actions", "", &all)
	for _, listed := range all.Actions {
		if listed.ID == undo.ID {
			assert.Equal(t, admin.Name, listed.UndoAskedBy)
		} else {
			assert.Empty(t, listed.UndoAskedBy)
		}
	}
	var asked actionsAPI.EventList
	r.ok(as, http.StatusOK, http.MethodGet, base+undo.ID+"/events", "", &asked)
	assert.Equal(t, []string{core.EventUndoProposed, "user:" + admin.Username}, []string{asked.Events[0].Kind, asked.Events[0].Actor})
	r.ok(as, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
	assert.Equal(t, undo.ID, a.UndoWaiting)
	assert.False(t, a.Can.Undo.Allowed)
	r.ok(as, http.StatusOK, http.MethodPost, base+undo.ID+"/approve", approval(undo.Version, ""), &undo)
	require.Equal(t, core.StatusSucceeded, undo.Status, undo.Error)
	assert.Equal(t, "5", r.counter())
	r.ok(as, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
	assert.Equal(t, core.StatusUndone, a.Status)
	assert.Empty(t, a.UndoWaiting)

	var events actionsAPI.EventList
	r.ok(as, http.StatusOK, http.MethodGet, base+p.ID+"/events", "", &events)
	assert.NotEmpty(t, events.Events)
	v, err := r.server.Actions().VerifyLog(r.ctx, core.LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)
}

// The runner's policy here takes no approval given in advance, so Marmot offers none.
func testRules(t *testing.T, r *rig, alice *user.User, asAdmin, asAlice, asBob caller, pipelineID string) {
	p := r.ask(alice, "counter", "put_count", map[string]any{"count": 7})
	var a actionsAPI.Action
	r.ok(asAlice, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
	assert.Equal(t, "not_in_advance", a.Can.DontAskAgain.Code)
	assert.Empty(t, a.Can.Says)
	require.NotNil(t, a.Card)
	assert.Equal(t, "Can be undone afterwards.", a.Card.Undo)
	r.refused(asAlice, http.StatusConflict, "not_in_advance", http.MethodPost, base+p.ID+"/approve", `{"version":"`+a.Version+`","dont_ask_again":true}`)

	deny := `{"pipeline_id":"` + pipelineID + `","tool":"put_count"}`
	r.refused(asBob, http.StatusForbidden, "not_allowed", http.MethodPost, "/api/v1/action-rules", deny)
	r.refused(r.apiKey(alice), http.StatusForbidden, "not_signed_in", http.MethodPost, "/api/v1/action-rules", deny)
	r.refused(asAlice, http.StatusBadRequest, "invalid", http.MethodPost, "/api/v1/action-rules", `{"pipeline_id":"counter"}`)
	var rule core.StandingRule
	r.ok(asAlice, http.StatusCreated, http.MethodPost, "/api/v1/action-rules", deny, &rule)
	assert.Equal(t, "Marmot never uses put count through counter.", rule.Says)
	r.refused(asAlice, http.StatusForbidden, "denied", http.MethodPost, base+p.ID+"/approve", approval(a.Version, ""))
	var list actionsAPI.RuleList
	r.ok(asBob, http.StatusOK, http.MethodGet, "/api/v1/action-rules", "", &list)
	assert.Empty(t, list.Rules)
	r.ok(asAdmin, http.StatusOK, http.MethodGet, "/api/v1/action-rules", "", &list)
	assert.Len(t, list.Rules, 1)
	r.refused(asBob, http.StatusNotFound, "not_found", http.MethodDelete, "/api/v1/action-rules/"+rule.ID, "")
	w := r.call(asAlice, http.MethodDelete, "/api/v1/action-rules/"+rule.ID, "")
	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	r.ok(asAlice, http.StatusOK, http.MethodPost, base+p.ID+"/reject", "", &a)
}

func testDefaultPolicy(t *testing.T, r *rig, alice *user.User, asAlice caller) {
	if !strings.Contains(pluginserve.DefaultLocalPolicy, "  standing: true ") {
		t.Skip("the local runner does not take approvals given in advance yet")
	}
	// Without a file the runner writes its default one
	require.NoError(t, os.Remove(r.policyFile()))
	p := r.ask(alice, "counter", "put_count", map[string]any{"count": 7})
	var a actionsAPI.Action
	require.Eventually(t, func() bool {
		r.ok(asAlice, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
		return a.Can.DontAskAgain.Allowed
	}, 90*time.Second, 200*time.Millisecond)
	r.ok(asAlice, http.StatusOK, http.MethodPost, base+p.ID+"/approve", `{"version":"`+a.Version+`","dont_ask_again":true}`, &a)
	require.Equal(t, core.StatusSucceeded, a.Status, a.Error)
	next := r.ask(alice, "counter", "put_count", map[string]any{"count": 6})
	assert.Equal(t, core.StatusSucceeded, next.Status, next.Error)
	assert.Equal(t, core.RuleStanding, next.ApprovalRule)
	assert.Equal(t, "6", r.counter())
	assert.Equal(t, core.StatusPending, r.ask(alice, "counter", "put_count", map[string]any{"count": 0}).Status, "nothing is not one of the numbers that were agreed to")
	w := r.call(asAlice, http.MethodDelete, "/api/v1/action-rules/"+next.StandingRuleID, "")
	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
}

func testPlanChanged(t *testing.T, r *rig, alice *user.User, as caller) {
	p := r.ask(alice, "counter", "put_count", map[string]any{"count": 8})
	require.NoError(t, os.WriteFile(r.state, []byte("6"), 0o600))
	var again actionsAPI.Action
	r.ok(as, http.StatusOK, http.MethodPost, base+p.ID+"/replan", "", &again)
	require.NotEqual(t, p.Version, again.Version)
	r.refused(as, http.StatusConflict, "plan_changed", http.MethodPost, base+p.ID+"/approve", approval(p.Version, ""))
	assert.Equal(t, "6", r.counter())
	r.ok(as, http.StatusOK, http.MethodPost, base+p.ID+"/reject", `{"reason":"not needed"}`, &again)
	assert.Equal(t, core.StatusRejected, again.Status)
	assert.True(t, again.Cancelled)
}

// A change its own asker takes back is told apart from one somebody else declines, in lists too.
func testCancelled(t *testing.T, r *rig, alice, bob *user.User, asAlice, asAdmin caller) {
	reject := func(as caller, id string) {
		t.Helper()
		r.ok(as, http.StatusOK, http.MethodPost, base+id+"/reject", "", nil)
	}
	mine, declined, bobs := r.ask(alice, "counter", "put_count", map[string]any{"count": 1}), r.ask(alice, "counter", "put_count", map[string]any{"count": 2}), r.ask(bob, "counter", "put_count", map[string]any{"count": 3})
	reject(asAlice, mine.ID)
	reject(asAdmin, declined.ID)
	reject(asAlice, bobs.ID)

	// An undo is its own asker's to take back, not the first change's
	ran := r.ask(alice, "counter", "put_count", map[string]any{"count": 4})
	r.ok(asAlice, http.StatusOK, http.MethodPost, base+ran.ID+"/approve", approval(ran.Version, ""), nil)
	undo := func(rejects caller) string {
		var a actionsAPI.Action
		r.ok(asAdmin, http.StatusCreated, http.MethodPost, base+ran.ID+"/undo", "", &a)
		reject(rejects, a.ID)
		return a.ID
	}
	undoDeclined, undoTakenBack := undo(asAlice), undo(asAdmin)

	var list actionsAPI.ActionList
	r.ok(asAdmin, http.StatusOK, http.MethodGet, "/api/v1/actions?status=rejected&limit=100", "", &list)
	got := map[string]bool{}
	for _, a := range list.Actions {
		got[a.ID] = a.Cancelled
	}
	for id, want := range map[string]bool{mine.ID: true, declined.ID: false, bobs.ID: false, undoDeclined: false, undoTakenBack: true} {
		cancelled, listed := got[id]
		assert.True(t, listed)
		assert.Equal(t, want, cancelled)
	}
}

// answer is everything a client can tell one answer from another by, but for the id each request has of its own.
func answer(w *httptest.ResponseRecorder) string {
	id := w.Header().Get(common.RequestIDHeader)
	return strings.ReplaceAll(fmt.Sprint(w.Code, w.Header(), w.Body), id, "")
}

// Whoever a change is not for gets, byte for byte, what they get for one that does not exist.
func testWithdrawn(t *testing.T, r *rig, alice *user.User) {
	role := r.role("asker", "tool:use", "assets:view")
	carol, asCarol := r.person("carol", role)
	theirs := r.ask(alice, "counter", "put_count", map[string]any{"count": 8})
	seen, unseen := r.ask(carol, "counter", "put_count", map[string]any{"count": 6}), r.ask(carol, "counter", "put_count", map[string]any{"count": 7})

	var page actionsAPI.Action
	r.ok(asCarol, http.StatusOK, http.MethodGet, base+seen.ID, "", &page)
	assert.True(t, page.Can.Reject.Allowed, page.Can.Reject.Reason)
	assert.False(t, page.CanApprove)
	for _, o := range []common.Option{page.Can.Approve, page.Can.Replan, page.Can.Undo} {
		assert.Equal(t, "not_allowed", o.Code)
	}
	notTheirs := func() {
		t.Helper()
		other := r.call(asCarol, http.MethodPost, base+theirs.ID+"/reject", "")
		assert.Equal(t, http.StatusForbidden, other.Code)
		assert.Equal(t, "not_allowed", codeOf(other))
		for _, id := range []string{uuid.NewString(), "nope"} {
			assert.Equal(t, answer(other), answer(r.call(asCarol, http.MethodPost, base+id+"/reject", "")))
		}
	}
	notTheirs()
	var after actionsAPI.Action
	r.ok(asCarol, http.StatusOK, http.MethodPost, base+seen.ID+"/reject", "", &after)
	assert.Equal(t, core.StatusRejected, after.Status)
	assert.True(t, after.Cancelled)
	assert.Equal(t, "closed", after.Can.Reject.Code)

	// Someone who may no longer use tools at all can still take back what they asked for
	r.exec(`DELETE FROM role_permissions WHERE role_id = (SELECT id FROM roles WHERE name = $1)`, role)
	assert.Equal(t, http.StatusForbidden, r.call(asCarol, http.MethodGet, base+unseen.ID, "").Code)
	notTheirs()
	r.ok(asCarol, http.StatusOK, http.MethodPost, base+unseen.ID+"/reject", "", &after)
	assert.True(t, after.Cancelled)
	got, err := r.server.Actions().Get(r.ctx, auth.NewUserPrincipal(alice), theirs.ID)
	require.NoError(t, err)
	assert.Equal(t, core.StatusPending, got.Status)
}

func testNotForYou(t *testing.T, r *rig, alice *user.User, asBob caller) {
	p := r.ask(alice, "counter", "put_count", map[string]any{"count": 9})
	for _, route := range []struct{ method, suffix, body string }{
		{http.MethodGet, "", ""},
		{http.MethodGet, "/events", ""},
		{http.MethodPost, "/approve", approval(p.Version, "")},
		{http.MethodPost, "/approve", approval("wrong", "")},
		{http.MethodPost, "/reject", ""},
		{http.MethodPost, "/replan", ""},
		{http.MethodPost, "/undo", ""},
	} {
		theirs := r.call(asBob, route.method, base+p.ID+route.suffix, route.body)
		assert.Equal(t, http.StatusNotFound, theirs.Code, route.suffix)
		for _, id := range []string{uuid.NewString(), "nope"} {
			missing := r.call(asBob, route.method, base+id+route.suffix, route.body)
			assert.Equal(t, answer(missing), answer(theirs), "%s %s", route.suffix, id)
		}
	}
	got, err := r.server.Actions().Get(r.ctx, auth.NewUserPrincipal(alice), p.ID)
	require.NoError(t, err)
	assert.Equal(t, core.StatusPending, got.Status)
}

func testOnlyAPersonDecides(t *testing.T, r *rig, admin *user.User, asAdmin caller) {
	var grant string
	require.NoError(t, r.db.QueryRow(r.ctx, `INSERT INTO oauth_grants (user_id, client_id) VALUES ($1, 'a-client') RETURNING id::text`, admin.ID).Scan(&grant))
	oauth, err := r.auth.GenerateTokenForClient(r.ctx, admin, "a-client", grant, nil)
	require.NoError(t, err)
	byAssistant := asAdmin
	byAssistant.assistant = true
	key := r.apiKey(admin)
	both := key
	both.token = asAdmin.token
	p := r.ask(admin, "counter", "put_count", map[string]any{"count": 1})
	for name, c := range map[string]caller{
		"an API key": key, "an API key beside a session": both, "a service account": r.serviceAccount(), "an OAuth grant": {token: oauth}, "the assistant": byAssistant,
	} {
		t.Run(name, func(t *testing.T) {
			r.t = t
			for _, id := range []string{p.ID, uuid.NewString()} {
				for _, decision := range []string{"/approve", "/reject", "/replan", "/undo"} {
					r.refused(c, http.StatusForbidden, "not_signed_in", http.MethodPost, base+id+decision, approval(p.Version, ""))
				}
			}
			r.refused(c, http.StatusForbidden, "not_signed_in", http.MethodPut, base+"settings", `{"paused":false}`)
			w := r.call(c, http.MethodGet, base+p.ID, "")
			if w.Code != http.StatusOK {
				return
			}
			var a actionsAPI.Action
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
			assert.False(t, a.CanApprove)
			for _, o := range []common.Option{a.Can.Approve, a.Can.Reject, a.Can.Replan, a.Can.Undo} {
				assert.Equal(t, "not_signed_in", o.Code)
			}
		})
	}
	r.t = t
	got, err := r.server.Actions().Get(r.ctx, auth.NewUserPrincipal(admin), p.ID)
	require.NoError(t, err)
	assert.Equal(t, core.StatusPending, got.Status)
}

func testListing(t *testing.T, r *rig, alice *user.User, asAlice, asBob caller, pipeline string) {
	list := func(c caller, query string) actionsAPI.ActionList {
		var out actionsAPI.ActionList
		r.ok(c, http.StatusOK, http.MethodGet, "/api/v1/actions"+query, "", &out)
		return out
	}
	all := list(asAlice, "")
	require.Greater(t, all.Total, 2)
	assert.Empty(t, all.Actions[0].PlanReceipt)
	assert.Empty(t, list(asBob, "").Actions)
	assert.NotNil(t, list(asBob, "").Actions)
	assert.Equal(t, all.Total, list(asAlice, "?pipeline="+pipeline).Total)
	page := list(asAlice, "?pipeline="+pipeline+"&limit=1&offset=1")
	require.Len(t, page.Actions, 1)
	assert.Equal(t, all.Actions[1].ID, page.Actions[0].ID)
	assert.Equal(t, all.Total, page.Total)
	assert.Zero(t, list(asAlice, "?pipeline="+uuid.NewString()).Total)
	for _, a := range list(asAlice, "?status=undone,rejected").Actions {
		assert.Contains(t, []string{core.StatusUndone, core.StatusRejected}, a.Status)
	}
	waiting := list(asAlice, "?waiting=true")
	require.NotEmpty(t, waiting.Actions)
	for _, a := range waiting.Actions {
		assert.True(t, a.Can.Approve.Allowed, a.Can.Approve.Reason)
	}
	for _, q := range []string{"?status=new", "?pipeline=counter", "?waiting=perhaps"} {
		r.refused(asAlice, http.StatusBadRequest, "invalid", http.MethodGet, "/api/v1/actions"+q, "")
	}
}

// A destructive change takes two people, or one admin who types what it destroys where nobody else may approve it.
func testDestructive(t *testing.T, r *rig, bob *user.User, asAdmin, asAlice caller) {
	p := r.ask(bob, "counter", "drop_counter", nil)
	var a actionsAPI.Action
	r.ok(asAdmin, http.StatusOK, http.MethodPost, base+p.ID+"/approve", approval(p.Version, ""), &a)
	assert.Equal(t, core.StatusApproving, a.Status)
	assert.Equal(t, "already_approved", a.Can.Approve.Code)
	r.refused(asAdmin, http.StatusConflict, "already_approved", http.MethodPost, base+p.ID+"/approve", approval(p.Version, ""))
	r.counter()
	r.ok(asAlice, http.StatusOK, http.MethodPost, base+p.ID+"/approve", approval(p.Version, ""), &a)
	require.Equal(t, core.StatusSucceeded, a.Status, a.Error)
	require.NotNil(t, a.ApproverRecord)
	assert.Len(t, a.Approvals, 2)
	assert.NoFileExists(t, r.state)

	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	r.exec(`UPDATE users SET active = false WHERE username IN ('alice', 'admin')`)
	p = r.ask(bob, "counter", "drop_counter", nil)
	r.ok(asAdmin, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
	require.NotEmpty(t, a.ConfirmName)
	assert.Equal(t, []string{"confirm_name"}, a.Can.Approve.Needs)
	r.refused(asAdmin, http.StatusUnprocessableEntity, "confirm_name", http.MethodPost, base+p.ID+"/approve", approval(p.Version, "something else"))
	assert.Equal(t, "5", r.counter())
	r.ok(asAdmin, http.StatusOK, http.MethodPost, base+p.ID+"/approve", approval(p.Version, a.ConfirmName), &a)
	require.Equal(t, core.StatusSucceeded, a.Status, a.Error)
	assert.NoFileExists(t, r.state)
	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	r.exec(`UPDATE users SET active = true WHERE username IN ('alice', 'admin')`)
}

func testAssetTools(t *testing.T, r *rig, as caller, pipeline string) {
	ids := map[string]string{"Counter": uuid.NewString(), "Table": uuid.NewString()}
	for kind, id := range ids {
		r.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, $2, $3, $4, '{Fake}', 'test')`, id, kind, "mrn://"+strings.ToLower(kind)+"/fake/"+kind, kind)
		r.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, id, pipeline)
	}
	var list actionsAPI.AssetToolList
	r.ok(as, http.StatusOK, http.MethodGet, "/api/v1/assets/tools/"+ids["Counter"], "", &list)
	names := []string{}
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	assert.ElementsMatch(t, []string{"put_count", "drop_counter"}, names, "those switched on")
	r.ok(as, http.StatusOK, http.MethodGet, "/api/v1/assets/tools/"+ids["Table"], "", &list)
	assert.Empty(t, list.Tools)
	assert.NotNil(t, list.Tools)
	for _, id := range []string{uuid.NewString(), "nope"} {
		r.refused(as, http.StatusNotFound, "asset_not_found", http.MethodGet, "/api/v1/assets/tools/"+id, "")
	}
}

func testPausing(t *testing.T, r *rig, admin *user.User, asAdmin caller, alice *user.User, asAlice caller) {
	p := r.ask(alice, "counter", "put_count", map[string]any{"count": 2})
	var set core.Settings
	r.refused(asAdmin, http.StatusBadRequest, "invalid", http.MethodPut, base+"settings", `{"reason":"which?"}`)
	r.ok(r.apiKey(admin), http.StatusOK, http.MethodPut, base+"settings", `{"paused":true,"reason":"an incident"}`, &set)
	assert.True(t, set.Paused)
	var a actionsAPI.Action
	r.ok(asAlice, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
	assert.Equal(t, "paused", a.Can.Approve.Code)
	assert.True(t, a.Can.Reject.Allowed)
	r.refused(asAlice, http.StatusConflict, "paused", http.MethodPost, base+p.ID+"/approve", approval(p.Version, ""))
	r.ok(asAdmin, http.StatusOK, http.MethodPut, base+"settings", `{"paused":false}`, &set)
	assert.False(t, set.Paused)

	// Switched off for its pipeline, the change waits and says why.
	tools := "/api/v1/pipeline-tools/" + p.PipelineID
	r.ok(asAdmin, http.StatusOK, http.MethodPut, tools, `{"tools":["drop_counter"],"triggers":{}}`, nil)
	r.ok(asAlice, http.StatusOK, http.MethodGet, base+p.ID, "", &a)
	assert.Equal(t, "tool_off", a.Can.Approve.Code)
	r.refused(asAlice, http.StatusConflict, "tool_off", http.MethodPost, base+p.ID+"/approve", approval(p.Version, ""))
}

// Each route refuses someone who has every permission it asks for but one, and lets in someone who has just those.
func testPermissions(t *testing.T, r *rig, pipeline string) {
	id := uuid.NewString()
	needs := []struct {
		method, pattern, path, body string
		permissions                 []string
	}{
		{"GET", "/api/v1/assets/tools/{id}", "/api/v1/assets/tools/" + id, "", []string{"tool:use", "assets:view"}},
		{"GET", "/api/v1/actions", "/api/v1/actions", "", []string{"tool:use"}},
		{"GET", "/api/v1/actions/settings", base + "settings", "", []string{"tool:manage"}},
		{"PUT", "/api/v1/actions/settings", base + "settings", `{"paused":false}`, []string{"tool:manage"}},
		{"GET", "/api/v1/actions/log", base + "log", "", []string{"tool:manage", "assets:view"}},
		{"GET", "/api/v1/actions/log/export", base + "log/export", "", []string{"tool:manage", "assets:view"}},
		{"GET", "/api/v1/actions/log/verify", base + "log/verify", "", []string{"tool:manage"}},
		{"GET", "/api/v1/action-rules", "/api/v1/action-rules", "", []string{"tool:use"}},
		{"POST", "/api/v1/action-rules", "/api/v1/action-rules", `{"pipeline_id":"` + id + `"}`, []string{"tool:use", "tool:approve"}},
		{"DELETE", "/api/v1/action-rules/{id}", "/api/v1/action-rules/" + id, "", []string{"tool:use"}},
		{"GET", "/api/v1/actions/{id}", base + id, "", []string{"tool:use"}},
		{"GET", "/api/v1/actions/{id}/events", base + id + "/events", "", []string{"tool:use"}},
		{"POST", "/api/v1/actions/{id}/approve", base + id + "/approve", `{"version":"1"}`, []string{"tool:use", "tool:approve"}},
		{"POST", "/api/v1/actions/{id}/reject", base + id + "/reject", "", nil},
		{"POST", "/api/v1/actions/{id}/replan", base + id + "/replan", "", []string{"tool:use", "tool:approve", "assets:view"}},
		{"POST", "/api/v1/actions/{id}/undo", base + id + "/undo", "", []string{"tool:use", "tool:approve", "assets:view"}},
		{"POST", "/api/v1/actions/{id}/followed-up", base + id + "/followed-up", "", []string{"tool:use"}},
		{"GET", "/api/v1/pipeline-tools", "/api/v1/pipeline-tools", "", []string{"tool:use", "ingestion:view"}},
		{"GET", "/api/v1/pipeline-tools/{pipeline}", "/api/v1/pipeline-tools/" + pipeline, "", []string{"tool:use", "ingestion:view"}},
		{"PUT", "/api/v1/pipeline-tools/{pipeline}", "/api/v1/pipeline-tools/" + pipeline, `{"tools":["put_count"],"triggers":{}}`, []string{"tool:manage", "ingestion:manage"}},
		{"POST", "/api/v1/pipeline-tools/check", "/api/v1/pipeline-tools/check", `{"plugin_id":"faketools"}`, []string{"ingestion:manage"}},
		{"GET", "/api/v1/pipeline-tools/{pipeline}/repositories", "/api/v1/pipeline-tools/" + pipeline + "/repositories", "", []string{"tool:manage", "ingestion:manage"}},
		{"POST", "/api/v1/pipeline-tools/repositories", "/api/v1/pipeline-tools/repositories", `{"connection":"none"}`, []string{"tool:manage", "ingestion:manage"}},
		{"GET", "/api/v1/local-runner", "/api/v1/local-runner", "", []string{"tool:manage"}},
	}
	listed := map[string]bool{}
	for _, n := range needs {
		listed[n.method+" "+n.pattern] = true
	}
	cfg := &config.Config{}
	routes := append(actionsAPI.NewHandler(nil, nil, r.users, r.auth, cfg).Routes(), pipelinetoolsAPI.NewHandler(nil, nil, nil, r.users, r.auth, cfg).Routes()...)
	require.Len(t, routes, len(needs))
	for _, route := range routes {
		assert.True(t, listed[route.Method+" "+route.Path], "%s %s has no line here", route.Method, route.Path)
	}

	with := map[string]caller{}
	as := func(permissions []string) caller {
		key := strings.Join(permissions, ",")
		if _, ok := with[key]; !ok {
			name := "r" + uuid.NewString()[:8]
			_, with[key] = r.person(name, r.role(name, permissions...))
		}
		return with[key]
	}
	for _, n := range needs {
		assert.Equal(t, http.StatusUnauthorized, r.call(caller{}, n.method, n.path, n.body).Code, "%s %s with no sign-in", n.method, n.pattern)
		for i, missing := range n.permissions {
			rest := append(append([]string{}, n.permissions[:i]...), n.permissions[i+1:]...)
			w := r.call(as(rest), n.method, n.path, n.body)
			assert.Equal(t, http.StatusForbidden, w.Code, "%s %s without %s: %s", n.method, n.pattern, missing, w.Body)
			assert.Empty(t, codeOf(w), "the permission check answers, not the handler")
		}
		w := r.call(as(n.permissions), n.method, n.path, n.body)
		want := http.StatusOK
		if strings.Contains(n.path+n.body, id) {
			want = http.StatusNotFound
		}
		if n.pattern == "/api/v1/pipeline-tools/{pipeline}/repositories" {
			// It does not sign in through a connection.
			want = http.StatusConflict
		}
		if n.permissions == nil {
			// Nobody without permission to approve is told whether there is such a change.
			want = http.StatusForbidden
			assert.Equal(t, "not_allowed", codeOf(w), "the service answers")
		}
		assert.Equal(t, want, w.Code, "%s %s with %v: %s", n.method, n.pattern, n.permissions, w.Body)
	}
}
