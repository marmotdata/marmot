package tasks_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"

	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelconn/modelconntest"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/tasks/taskstest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// caller is one way of reaching the API: a token, an API key, or neither.
type caller struct {
	token, apiKey string
	assistant     bool
}

func (c caller) viaAssistant() caller { c.assistant = true; return c }

// rig is the routes over the real services and a real database. The model, the runner and what can be queried are stand-ins.
type rig struct {
	t        *testing.T
	ctx      context.Context
	db       *pgxpool.Pool
	mux      *http.ServeMux
	users    user.Service
	auth     auth.Service
	accounts serviceaccount.Service
	agents   *core.Service
	changes  *actions.Service
	present  *actionsAPI.Handler
	model    *model
	hub      *hub
}

const cluster = "prod"

func newRig(t *testing.T) *rig {
	t.Helper()
	db := pgtest.TempDB(t)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	box, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	r := &rig{t: t, ctx: context.Background(), db: db, model: &model{Scripted: &llmtest.Scripted{}}, hub: newHub()}
	r.users = user.NewService(user.NewPostgresRepository(db))
	r.auth = auth.NewService(auth.NewPostgresRepository(db), r.users, auth.WithSigningKeyEncryptor(box))
	r.accounts = serviceaccount.NewService(serviceaccount.NewPostgresRepository(db))
	common.SetServiceAccountService(r.accounts)
	t.Cleanup(func() { common.SetServiceAccountService(nil) })
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	r.changes = actions.NewService(actions.Config{}, actions.Deps{
		DB: db, Hub: r.hub, Switches: on{}, Bindings: bindings{}, Tokens: r.auth, OnBehalf: origin.IsAssistant,
	})
	limits := core.Limits{MaxSteps: 10, MaxQueries: 5, MaxRows: 100, MaxTokens: 100000, TimeoutSeconds: 60}
	r.agents = core.NewService(core.Config{Defaults: limits, Ceilings: limits, MaxConcurrentRuns: 1, Actions: core.ActionsConfig{WebhookBaseURL: "https://marmot.example.com"}}, core.Deps{
		DB: db, Models: taskstest.Through{Finder: worker{r.model}}, Queries: warehouse{}, Catalog: warehouse{}, ServiceAccounts: r.accounts, Secrets: box, Pipelines: schedules,
		Access:  core.NewFlatAccess(r.users, r.accounts, func(sa *serviceaccount.ServiceAccount) bool { return sa.IsSystem }),
		Actions: r.changes, Triggers: r.hub,
	})
	r.present = actionsAPI.NewHandler(r.changes, db, r.users, r.auth, &config.Config{})
	require.NoError(t, r.changes.SetGuard(actions.OriginTaskRun, r.agents.Guard()))
	r.exec(`INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, served_by_type, served_by_id) VALUES ($1, 'kubernetes', '', 'user', $2)`, cluster, uuid.NewString())
	r.mux = r.routes(tasksAPI.NewHandler(r.agents, r.changes, r.present, r.users, r.auth, &config.Config{}))
	return r
}

// routes registers a handler's routes as the server does, middleware first.
func (r *rig) routes(h *tasksAPI.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range h.Routes() {
		handler := route.Handler
		for _, mw := range slices.Backward(route.Middleware) {
			handler = mw(handler)
		}
		for _, suffix := range []string{"", "/{$}"} {
			mux.HandleFunc(route.Method+" "+route.Path+suffix, func(w http.ResponseWriter, req *http.Request) {
				req, _ = common.WithRequestID(w, req)
				handler(w, req)
			})
		}
	}
	return mux
}

func (r *rig) call(c caller, method, path, body string) *httptest.ResponseRecorder {
	return r.callOn(r.mux, c, method, path, body)
}

func (r *rig) callOn(mux *http.ServeMux, c caller, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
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
	mux.ServeHTTP(w, req)
	return w
}

// ok is call for a request that must be answered with status, and decodes the answer into out.
func (r *rig) ok(c caller, status int, method, path string, body any, out any) {
	r.t.Helper()
	w := r.call(c, method, path, encode(r.t, body))
	require.Equal(r.t, status, w.Code, "%s %s: %s", method, path, w.Body)
	if out != nil {
		// What an earlier answer had and this one leaves out must not stay.
		reflect.ValueOf(out).Elem().SetZero()
		require.NoError(r.t, json.Unmarshal(w.Body.Bytes(), out), w.Body.String())
	}
}

func (r *rig) refused(c caller, status int, code, method, path string, body any) tasksAPI.Refusal {
	r.t.Helper()
	w := r.call(c, method, path, encode(r.t, body))
	var out tasksAPI.Refusal
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	assert.Equal(r.t, status, w.Code, "%s %s: %s", method, path, w.Body)
	assert.Equal(r.t, code, out.Code, "%s %s: %s", method, path, w.Body)
	return out
}

func encode(t *testing.T, body any) string {
	t.Helper()
	switch b := body.(type) {
	case nil:
		return ""
	case string:
		return b
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return string(raw)
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	_, err := r.db.Exec(r.ctx, sql, args...)
	require.NoError(r.t, err)
}

func (r *rig) id(sql string, args ...any) string {
	r.t.Helper()
	var id string
	require.NoError(r.t, r.db.QueryRow(r.ctx, sql, args...).Scan(&id))
	return id
}

func (r *rig) person(name string, roles ...string) (*user.User, caller) {
	r.t.Helper()
	u, err := r.users.Create(r.ctx, user.CreateUserInput{Username: name, Name: strings.ToUpper(name[:1]) + name[1:], Password: "a-long-password", RoleNames: roles})
	require.NoError(r.t, err)
	r.exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
	u, err = r.users.Get(r.ctx, u.ID)
	require.NoError(r.t, err)
	token, err := r.auth.GenerateToken(r.ctx, u, nil)
	require.NoError(r.t, err)
	return u, caller{token: token}
}

// role makes a role that grants just these permissions, each as resource:action, and returns its name.
func (r *rig) role(name string, permissions ...string) string {
	r.t.Helper()
	r.exec(`INSERT INTO roles (name, description) VALUES ($1, 'for a test')`, name)
	r.exec(`INSERT INTO role_permissions (role_id, permission_id)
		SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = $1 AND p.resource_type || ':' || p.action = ANY($2)`, name, permissions)
	return name
}

func (r *rig) serviceAccount(name, role string, by *user.User) (*serviceaccount.ServiceAccount, caller) {
	r.t.Helper()
	var createdBy *string
	if by != nil {
		createdBy = &by.ID
	}
	sa, err := r.accounts.Create(r.ctx, serviceaccount.CreateInput{Name: name, RoleIDs: []string{r.id(`SELECT id::text FROM roles WHERE name = $1`, role)}}, createdBy)
	require.NoError(r.t, err)
	k, err := r.accounts.CreateAPIKey(r.ctx, sa.ID, "test", nil)
	require.NoError(r.t, err)
	return sa, caller{apiKey: k.Key}
}

func (r *rig) apiKey(u *user.User) caller {
	r.t.Helper()
	k, err := r.users.CreateAPIKey(r.ctx, u.ID, uuid.NewString(), nil)
	require.NoError(r.t, err)
	return caller{apiKey: k.Key}
}

// agent saves an agent for c, through the API.
func (r *rig) agent(c caller, change func(*core.Input)) *tasksAPI.TaskAnswer {
	r.t.Helper()
	in := core.Input{Name: "agent " + uuid.NewString(), Prompt: "How many orders came in yesterday?", Trigger: core.Trigger{Type: core.TriggerManual}}
	if change != nil {
		change(&in)
	}
	var out tasksAPI.TaskAnswer
	r.ok(c, http.StatusCreated, http.MethodPost, "/api/v1/tasks", in, &out)
	return &out
}

const secretFinding = "There were 1,284 orders."

// finished records a run of an agent that found something, as the runner leaves it.
func (r *rig) finished(t *core.Task) string {
	r.t.Helper()
	id := r.id(`INSERT INTO task_runs (task_id, status, triggered_by, trigger_detail, run_as_type, run_as_id, run_as_name, outcome, result, started_at, finished_at)
		VALUES ($1, 'succeeded', 'manual', '{"filtered":true,"events":[{"type":"asset.updated","name":"payroll","at":"2026-12-22T09:00:00Z"}]}', $2, $3, $4, 'completed', $5, now(), now()) RETURNING id::text`,
		t.ID, t.RunAs.Type, t.RunAs.ID, t.RunAs.Name, `{"outcome":"completed","summary":"`+secretFinding+`","template":"`+secretFinding+`"}`)
	r.exec(`INSERT INTO task_run_steps (run_id, seq, kind, tool, summary) VALUES ($1, 1, 'tool', 'run_query', 'Ran q1: 1,284')`, id)
	return id
}

func (r *rig) waiting(taskID string) string {
	r.t.Helper()
	return r.id(`INSERT INTO task_runs (task_id, status, triggered_by) VALUES ($1, 'pending', 'manual') RETURNING id::text`, taskID)
}

// hold leaves an agent an event a flood held.
func (r *rig) hold(taskID string) {
	r.t.Helper()
	event := r.id(`INSERT INTO task_trigger_events (kind, fingerprint, bucket, observed_at, payload) VALUES ('catalogue', $1, now(), now(), '{"type":"asset.updated","at":"2026-12-22T09:00:00Z"}') RETURNING id::text`, uuid.NewString())
	r.exec(`INSERT INTO task_trigger_matches (event_id, task_id, target_key, outcome) VALUES ($1, $2, '', 'held')`, event, taskID)
}

// asks has an agent ask to scale a deployment, as its run does.
func (r *rig) asks(t *core.Task, by auth.Principal) *actions.Proposal {
	r.t.Helper()
	out, err := r.changes.Propose(r.ctx, actions.Request{
		By: by, Origin: actions.Origin(actions.OriginTaskRun, uuid.NewString()), Pipeline: cluster, Tool: "scale", Params: map[string]any{"name": "api", "replicas": 4},
		Reason: "Two of its replicas are not enough.", TaskID: t.ID, TaskName: t.Name, Rule: actions.Rule{Approvals: 1},
	})
	require.NoError(r.t, err)
	require.NotNil(r.t, out.Proposal)
	return out.Proposal
}

// --- stand-ins ---

// model is the one model connected, unless err says otherwise. steps, when set, are what it answers, each told what it was last told.
type model struct {
	*llmtest.Scripted
	mu    sync.Mutex
	err   error
	fails error
	calls []llm.ToolCall
}

func (m *model) MayHave(context.Context, string, sensitivity.Held) bool { return true }
func (m *model) MayGoOn(context.Context, string, sensitivity.Held) bool { return true }
func (*model) WithheldFrom(context.Context, sensitivity.Held) (modelconn.Withheld, error) {
	return modelconn.Withheld{}, nil
}

func (m *model) Resolve(_ context.Context, _ modelconn.Purpose, id string) (*modelconn.Resolved, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != "" && id != "m" {
		return nil, modelconn.ErrNotFound
	}
	if m.err != nil {
		return nil, m.err
	}
	return &modelconn.Resolved{Model: m, Connection: modelconn.Connection{ID: "m", Name: "Scripted", Model: "scripted", ContextTokens: 200000, InputPricePerMTok: new(1.0), OutputPricePerMTok: new(2.0)}}, nil
}

// Open is the model without the rule, for the assistant.
func (m *model) Open(ctx context.Context, o modelconn.Opening) (modelconn.Session, error) {
	res, err := m.Resolve(ctx, modelconn.PurposeChat, "")
	if err != nil {
		return nil, err
	}
	return modelconntest.Open(res, o)
}

func (m *model) set(err, fails error, calls ...llm.ToolCall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err, m.fails, m.calls = err, fails, calls
}

func (m *model) Start(string, []llm.ToolDef) llm.Conversation { return m }

// worker is a model as runs and drafts use it: they say what m.calls holds, while a chat with m follows its script.
type worker struct{ *model }

func (w worker) Resolve(ctx context.Context, p modelconn.Purpose, id string) (*modelconn.Resolved, error) {
	res, err := w.model.Resolve(ctx, p, id)
	if err != nil {
		return nil, err
	}
	res.Model = w
	return res, nil
}

func (w worker) Chat(string, string, []llm.ToolDef, json.RawMessage) (llm.Chat, error) { return w, nil }

func (w worker) SendStream(ctx context.Context, turn llm.Turn, _ func(string)) (*llm.Reply, error) {
	return w.Send(ctx, turn)
}

func (m *model) Send(context.Context, llm.Turn) (*llm.Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails != nil {
		return nil, m.fails
	}
	if len(m.calls) == 0 {
		return nil, errors.New("the script is over")
	}
	c := m.calls[0]
	m.calls = m.calls[1:]
	return &llm.Reply{Calls: []llm.ToolCall{c}, Stop: llm.StopToolUse, Usage: llm.TokenUsage{Input: 1200, Output: 90}}, nil
}

func toolCall(name string, input any) llm.ToolCall {
	raw, _ := json.Marshal(input)
	return llm.ToolCall{ID: uuid.NewString(), Name: name, Input: raw}
}

// warehouse is one source that answers every query with one number, and a catalog with nothing in it.
type warehouse struct{}

func (warehouse) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return &dataquery.QueryResult{QueryID: "5f0c1b1e-6f0e-4b55-9a53-0d3b7a1f2c11", Columns: []dataquery.QueryColumn{{Name: "orders", Type: "bigint"}}, Rows: [][]any{{int64(1284)}}}, nil
}

func (warehouse) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	return []*dataquery.Source{{Name: "warehouse", PluginID: "postgresql"}}, 1, nil
}

func (warehouse) ListSourceTables(context.Context, auth.Principal, string, string, int) ([]dataquery.SourceTable, error) {
	return nil, nil
}

func (warehouse) Search(context.Context, asset.SearchFilter, bool) ([]*asset.Asset, int, asset.AvailableFilters, error) {
	return nil, 0, asset.AvailableFilters{}, nil
}

func (warehouse) GetByIDs(context.Context, []string) ([]*asset.Asset, error)  { return nil, nil }
func (warehouse) GetTerms(context.Context, string) ([]asset.AssetTerm, error) { return nil, nil }
func (warehouse) GetTermsOf(context.Context, []string) (map[string][]asset.AssetTerm, error) {
	return nil, nil
}

func (warehouse) GetByMRN(context.Context, string) (*asset.Asset, error) {
	return nil, asset.ErrAssetNotFound
}

type on struct{}

func (on) ToolOn(context.Context, string, string) (bool, error) { return true, nil }

type bindings struct{}

func (bindings) Binding(_ context.Context, id string) (*pluginserve.Binding, error) {
	return pluginserve.NewBinding(make([]byte, 32), id, "kubernetes", map[string]any{})
}

// hub is a runner that serves one pipeline with a read and a change.
type hub struct{ served *pluginserve.ServedTools }

func newHub() *hub {
	name := pluginsdk.ToolParam{Name: "name", Description: "Deployment", Type: pluginsdk.ParamString, Required: true, MaxLength: 253, Pattern: `^[a-z0-9-]+$`}
	deployment := []pluginsdk.TargetKind{"kubernetes/deployment"}
	m := []pluginsdk.ToolSpec{
		{Name: "scale", Version: 1, Title: "Scale", Description: "Change how many replicas a deployment has", Targets: deployment, Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: "scale",
			Params: []pluginsdk.ToolParam{name, {Name: "replicas", Description: "Replicas", Type: pluginsdk.ParamInt, Required: true, Max: 20}}},
		{Name: "workload_status", Version: 1, Title: "Workload status", Description: "Read how a deployment is doing", Targets: deployment, Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead, Params: []pluginsdk.ToolParam{name}},
	}
	return &hub{served: &pluginserve.ServedTools{
		Manifest: m, ManifestDigest: pluginsdk.ManifestDigest(m),
		Triggers: []pluginsdk.TriggerSpec{{Name: "workload_unhealthy", Version: 1, Title: "Workload unhealthy", Description: "A deployment has too few healthy replicas", Targets: deployment}},
		Policy: pluginserve.PolicySummary{ToolsAllowed: true, ApprovalTrust: "marmot", ApprovalMaxAge: "15m0s",
			Tools: []pluginserve.ToolSummary{{Name: "scale", Approvals: 1}, {Name: "workload_status", Read: true}}, Triggers: []pluginserve.TriggerSummary{{Name: "workload_unhealthy", Cooldown: "30m"}}},
	}}
}

func (h *hub) ServedTools(_ context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	if source != cluster {
		return nil, false, pluginserve.ErrNotConnected
	}
	return h.served, true, nil
}

func (h *hub) SubscribeTriggers(pluginserve.TriggerSubscriber) func() { return func() {} }

func (h *hub) SignApproval(pluginserve.ToolCall, *pluginserve.Approval) error { return nil }

func (h *hub) PlanTool(context.Context, pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error) {
	return &pluginsdk.ToolPlan{Target: "deployment/api", TargetKind: "kubernetes/deployment", Summary: "scale api from 2 to 4 replicas", Precondition: "rv1"}, &pluginserve.ToolReceipt{Status: "verified"}, nil
}

func (h *hub) ExecuteTool(context.Context, pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	return nil, nil, errors.New("nothing here runs a change")
}
