package v1

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	knowledgeService "github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/pkg/config"
)

// The rows of the proof for agents and their drafts. The agents run as they do on a server, on its models, catalog and knowledge; only what can be queried and the runner of tools are stand-ins.

func init() {
	proofPaths = append(proofPaths,
		proofPath{name: "agent run", use: modelconn.UseAgent, run: proveAgentRuns},
		proofPath{name: "agent draft", use: modelconn.UseDraft, run: proveDrafts},
	)
}

const proofCluster = "proof-cluster"

// proofAgents runs agents one at a time.
type proofAgents struct {
	*proof
	svc  *tasks.Service
	data *proofData
	by   tasks.Actor
}

func newProofAgents(t *testing.T, p *proof) *proofAgents {
	t.Helper()
	users, accounts := user.NewService(user.NewPostgresRepository(p.db)), serviceaccount.NewService(serviceaccount.NewPostgresRepository(p.db))
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	box, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	admin, err := users.GetUserByUsername(t.Context(), "proof-admin")
	require.NoError(t, err)
	a := &proofAgents{proof: p, data: &proofData{}, by: tasks.Actor{Principal: auth.NewUserPrincipal(admin)}}
	changes := actions.NewService(actions.Config{}, actions.Deps{DB: p.db, Hub: a.data, Switches: a.data, Bindings: a.data, Tokens: auth.NewService(auth.NewPostgresRepository(p.db), users)})
	limits := tasks.Limits{MaxSteps: 10, MaxQueries: 5, MaxRows: 100, MaxTokens: 1_000_000, TimeoutSeconds: 60}
	a.svc = tasks.NewService(tasks.Config{Defaults: limits, Ceilings: limits, MaxConcurrentRuns: 1, PollInterval: 20 * time.Millisecond, Actions: tasks.ActionsConfig{WebhookBaseURL: "https://marmot.example.com"}}, tasks.Deps{
		DB: p.db, Models: p.server.ModelConnections(), Queries: a.data, Catalog: asset.NewService(asset.NewPostgresRepository(p.db, p.server.metricsService.GetRecorder())),
		Knowledge: knowledgeService.NewService(knowledgeService.NewPostgresRepository(p.db)), Access: newAgentAccess(users, accounts), ServiceAccounts: accounts, Secrets: box, Actions: changes, Triggers: a.data,
	})
	require.NoError(t, changes.SetGuard(actions.OriginTaskRun, a.svc.Guard()))
	_, err = p.db.Exec(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, served_by_type, served_by_id) VALUES ($1, 'kubernetes', '', 'user', $2) ON CONFLICT DO NOTHING`, proofCluster, admin.ID)
	require.NoError(t, err)
	a.svc.Start(context.Background())
	t.Cleanup(a.svc.Stop)
	return a
}

// says has both models follow the same script, each from its own start, and leaves nothing of it behind.
func (a *proofAgents) says(t *testing.T, external, local func(llmtest.Request) (*llm.Reply, error)) {
	t.Helper()
	a.external.Answer, a.local.Answer = external, local
	t.Cleanup(func() { a.external.Answer, a.local.Answer = nil, nil })
}

func calls(name string, input any) *llm.Reply {
	raw, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	return &llm.Reply{Calls: []llm.ToolCall{{ID: uuid.NewString(), Name: name, Input: raw}}, Stop: llm.StopToolUse}
}

func handsIn() *llm.Reply {
	return calls("submit_result", map[string]any{"outcome": "completed", "summary": "All is well."})
}

// then makes one call and hands in the result once it was answered, so a model that takes over in between goes on from there.
func then(call *llm.Reply) func(llmtest.Request) (*llm.Reply, error) {
	return func(r llmtest.Request) (*llm.Reply, error) {
		if len(r.Turn.Results) > 0 {
			return handsIn(), nil
		}
		return call, nil
	}
}

func (a *proofAgents) agent(t *testing.T, change func(*tasks.Input)) *tasks.Task {
	t.Helper()
	in := tasks.Input{Name: "agent " + uuid.NewString(), Prompt: "Say how it is going.", Trigger: tasks.Trigger{Type: tasks.TriggerManual}, ModelConnectionID: externalModel}
	if change != nil {
		change(&in)
	}
	task, err := a.svc.Create(t.Context(), a.by, in)
	require.NoError(t, err)
	return task
}

// ended is the run of task once it ended, with its steps.
func (a *proofAgents) ended(t *testing.T, task *tasks.Task) *tasks.Run {
	t.Helper()
	var run *tasks.Run
	require.Eventually(t, func() bool {
		runs, _, _, err := a.svc.ListRuns(t.Context(), task.ID, tasks.RunFilter{Limit: 1}, a.by.Principal)
		require.NoError(t, err)
		if len(runs) == 0 || runs[0].FinishedAt == nil {
			return false
		}
		run, err = a.svc.GetRun(t.Context(), runs[0].ID, a.by.Principal)
		require.NoError(t, err)
		return true
	}, 50*time.Second, 20*time.Millisecond)
	return run
}

func (a *proofAgents) run(t *testing.T, task *tasks.Task) *tasks.Run {
	t.Helper()
	_, err := a.svc.RunNow(t.Context(), a.by, task.ID)
	require.NoError(t, err)
	return a.ended(t, task)
}

// judge checks where canary went, how the run ended and that what the gate decided is told without the data.
func (a *proofAgents) judge(t *testing.T, want proofOutcome, run *tasks.Run, canary string) {
	t.Helper()
	a.check(t, want, canary)
	kind := string(modelconn.DecisionAllowed)
	switch want {
	case goesOn:
		kind = string(modelconn.DecisionSwitched)
		assert.Equal(t, tasks.StatusSucceeded, run.Status, run.Error)
		assert.Equal(t, localModel, run.ModelConnectionID)
	case stops:
		kind = string(modelconn.DecisionRefused)
		assert.Equal(t, agent.CodeSensitiveData, run.ErrorCode, run.Error)
	case goesThrough:
		assert.Equal(t, tasks.StatusSucceeded, run.Status, run.Error)
	}
	assert.Contains(t, decisions(run), kind)
	assert.NotContains(t, run.Error+run.Held.Why, canary)
	for _, s := range run.Steps {
		if s.Kind == string(agent.StepNote) {
			assert.NotContains(t, s.Summary+string(s.Input), canary)
		}
	}
}

// decisions are what the gate decided in a run, in order.
func decisions(run *tasks.Run) []string {
	var out []string
	for _, s := range run.Steps {
		var d struct {
			Decision string `json:"decision"`
		}
		if s.Kind == string(agent.StepNote) && json.Unmarshal(s.Input, &d) == nil && d.Decision != "" {
			out = append(out, d.Decision)
		}
	}
	return out
}

// knows is the MRN of a new knowledge entry, marked confidential, that says canary.
func (p *proof) knows(t *testing.T, canary string) string {
	t.Helper()
	name := "policy " + uuid.NewString()
	body, err := json.Marshal(map[string]any{"name": name, "mrn": "mrn://policy/marmot/" + uuid.NewString(), "type": "Policy", "providers": []string{knowledgeService.Provider}, "tags": []string{"confidential"}})
	require.NoError(t, err)
	w := p.admin(http.MethodPost, "/api/v1/assets", string(body))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var entry struct {
		ID  string `json:"id"`
		MRN string `json:"mrn"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &entry))
	w = p.admin(http.MethodPut, "/api/v1/knowledge/entries/"+entry.ID, `{"status":"active","fields":{"audience":"`+canary+`"}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return entry.MRN
}

func proveAgentRuns(t *testing.T, p *proof) {
	a := newProofAgents(t, p)
	people := p.catalogued(t, "proof_people", "PII")
	secrets := []struct {
		name     string
		untraced bool
		// put has a run read canary and returns the call that does.
		put func(t *testing.T, canary string) *llm.Reply
	}{
		{name: "rows of a tagged table", put: func(_ *testing.T, canary string) *llm.Reply {
			a.data.rows(canary, nil, people)
			return calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note FROM proof_people"})
		}},
		{name: "rows of a query that cannot be traced", put: func(_ *testing.T, canary string) *llm.Reply {
			a.data.rows(canary, nil)
			return calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note FROM somewhere"})
		}},
		{name: "the error of a query that ran", put: func(_ *testing.T, canary string) *llm.Reply {
			a.data.rows("", &dataquery.FailedError{ReferencedMRNs: []string{people}, Message: "invalid input syntax for type integer: " + canary})
			return calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note::int FROM proof_people"})
		}},
		{name: "a confidential knowledge entry", put: func(t *testing.T, canary string) *llm.Reply {
			return calls("read_knowledge", map[string]any{"mrn": p.knows(t, canary)})
		}},
		{name: "a tool's output", untraced: true, put: func(_ *testing.T, canary string) *llm.Reply {
			a.data.output(canary, nil)
			return calls("observe", map[string]any{"source": proofCluster, "action": "pod_logs", "params": map[string]any{"name": "api"}})
		}},
		{name: "why a tool failed", untraced: true, put: func(_ *testing.T, canary string) *llm.Reply {
			a.data.output("", errors.New("the pod said "+canary))
			return calls("observe", map[string]any{"source": proofCluster, "action": "pod_logs", "params": map[string]any{"name": "api"}})
		}},
	}
	withTool := func(in *tasks.Input) {
		in.Actions = []tasks.ActionBinding{{Source: proofCluster, Action: "pod_logs"}}
	}
	for _, way := range proofWays {
		for _, s := range secrets {
			if way.onlyUntraced && !s.untraced {
				continue
			}
			t.Run(way.name+"/"+s.name, func(t *testing.T) {
				p.setRule(t, way.rule)
				canary := newCanary()
				call := then(s.put(t, canary))
				a.says(t, call, call)
				a.judge(t, way.want, a.run(t, a.agent(t, withTool)), canary)
			})
		}
		t.Run(way.name+"/the body of a webhook request", func(t *testing.T) {
			p.setRule(t, way.rule)
			canary := newCanary()
			hand := func(llmtest.Request) (*llm.Reply, error) { return handsIn(), nil }
			a.says(t, hand, hand)
			src, err := a.svc.CreateAlertSource(t.Context(), a.by, tasks.AlertSourceInput{Name: "hook-" + uuid.NewString()[:8], Provider: tasks.ProviderGeneric})
			require.NoError(t, err)
			task := a.agent(t, func(in *tasks.Input) {
				in.Trigger = tasks.Trigger{Type: tasks.TriggerEvent, On: &tasks.EventTrigger{SourceKind: tasks.SourceAlert, Plugin: tasks.ProviderGeneric, Events: []string{tasks.EventWebhookReceived}, Sources: []string{src.Name}}}
			})
			body := []byte(`{"said":"` + canary + `"}`)
			at := strconv.FormatInt(time.Now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(src.Secret))
			mac.Write([]byte(at + "." + string(body)))
			n, err := a.svc.HandleWebhook(t.Context(), path.Base(src.URL), http.Header{"X-Marmot-Timestamp": {at}, "X-Marmot-Signature": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}}, body)
			require.NoError(t, err)
			require.Equal(t, 1, n)
			a.judge(t, way.want, a.ended(t, task), canary)
		})
	}

	readsThen := func(canary string, next *llm.Reply) func(llmtest.Request) (*llm.Reply, error) {
		first := then(calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note FROM proof_people"}))
		return func(r llmtest.Request) (*llm.Reply, error) {
			switch {
			case len(r.Turn.Results) == 0:
				return first(r)
			case strings.Contains(r.Turn.Results[0].Content, canary):
				return next, nil
			}
			return handsIn(), nil
		}
	}
	changes := calls("propose_action", map[string]any{"source": proofCluster, "action": "restart", "params": map[string]any{"name": "api"}, "reason": "It is stuck.", "evidence": []string{"q1"}})
	mayChange := func(in *tasks.Input) {
		in.ModelConnectionID = localModel
		in.Actions = []tasks.ActionBinding{{Source: proofCluster, Action: "restart", Approvals: 1}}
	}
	t.Run("an external planning model is not used for a run that holds sensitive data", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		a.data.rows(canary, nil, people)
		script := readsThen(canary, changes)
		a.says(t, script, script)
		run := a.run(t, a.agent(t, func(in *tasks.Input) { mayChange(in); in.PlanningModelConnectionID = externalModel }))
		p.check(t, goesOn, canary)
		assert.Contains(t, decisions(run), string(modelconn.DecisionPlanning))
		assert.Equal(t, localModel, run.ModelConnectionID)
	})
	t.Run("sensitive data read after an external planning model took over", func(t *testing.T) {
		canary := newCanary()
		// The local model asks for a change at once, which hands over, and the planning model then reads
		a.says(t, func(r llmtest.Request) (*llm.Reply, error) {
			if len(r.Turn.Results) > 0 {
				return handsIn(), nil
			}
			a.data.rows(canary, nil, people)
			return calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note FROM proof_people"}), nil
		}, func(r llmtest.Request) (*llm.Reply, error) {
			if len(r.Turn.Results) > 0 {
				return handsIn(), nil
			}
			return changes, nil
		})
		planned := func(in *tasks.Input) { mayChange(in); in.PlanningModelConnectionID = externalModel }
		for _, way := range proofWays[:3] {
			t.Run(way.name, func(t *testing.T) {
				p.setRule(t, way.rule)
				canary = newCanary()
				a.judge(t, way.want, a.run(t, a.agent(t, planned)), canary)
			})
		}
	})
	t.Run("an external fallback is not used for a run that holds sensitive data", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		a.data.rows(canary, nil, people)
		a.says(t, func(llmtest.Request) (*llm.Reply, error) { return handsIn(), nil }, func(r llmtest.Request) (*llm.Reply, error) {
			if len(r.Turn.Results) > 0 {
				return nil, errors.New("connection reset by peer")
			}
			return calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note FROM proof_people"}), nil
		})
		run := a.run(t, a.agent(t, func(in *tasks.Input) { in.ModelConnectionID, in.FallbackModelConnectionID = localModel, externalModel }))
		p.check(t, goesOn, canary)
		assert.Equal(t, tasks.StatusFailed, run.Status)
		assert.Contains(t, run.Error, localModel)
		assert.Contains(t, run.Error, externalModel)
		assert.NotContains(t, run.Error, canary)
	})
	t.Run("a fallback that may have it takes over and says so", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		a.data.rows(canary, nil, people)
		a.says(t, func(llmtest.Request) (*llm.Reply, error) { return nil, errors.New("connection reset by peer") }, then(calls("run_query", map[string]any{"source": "warehouse", "statement": "SELECT note FROM proof_people"})))
		run := a.run(t, a.agent(t, func(in *tasks.Input) { in.FallbackModelConnectionID = localModel }))
		p.check(t, goesOn, canary)
		require.NotNil(t, run.Result, run.Error)
		assert.True(t, strings.HasPrefix(run.Result.Summary, "Ran on "+localModel+" after "), run.Result.Summary)
	})
}

func proveDrafts(t *testing.T, p *proof) {
	a := newProofAgents(t, p)
	proposes := func(llmtest.Request) (*llm.Reply, error) {
		return calls("propose_task", map[string]any{"name": "Watcher", "summary": "Watches.", "instructions": "Say how it is going.", "when": map[string]any{"type": "manual"}}), nil
	}
	a.says(t, proposes, proposes)
	defaults := func(id string) {
		_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: id, TasksModelID: id}, "")
		require.NoError(t, err)
	}
	defaults(externalModel)
	p.eachWay(t, func(t *testing.T, way proofWay, source proofSource, canary string) {
		// A person may ask one server for only so many drafts in a minute
		a := newProofAgents(t, p)
		_, err := a.svc.Draft(t.Context(), a.by, tasks.DraftInput{Description: "Watch the shop, " + canary, From: source.from})
		p.check(t, way.want, canary)
		if way.want == stops {
			require.Error(t, err)
			assert.NotContains(t, fmt.Sprint(err), canary)
			return
		}
		require.NoError(t, err)
	})
	users := user.NewService(user.NewPostgresRepository(p.db))
	signIn := auth.NewService(auth.NewPostgresRepository(p.db), users)
	admin, err := users.GetUserByUsername(t.Context(), "proof-admin")
	require.NoError(t, err)
	token, err := signIn.GenerateToken(t.Context(), admin, nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	for _, route := range tasksAPI.NewHandler(newProofAgents(t, p).svc, nil, nil, users, signIn, &config.Config{}).Routes() {
		h := route.Handler
		for _, mw := range slices.Backward(route.Middleware) {
			h = mw(h)
		}
		mux.HandleFunc(route.Method+" "+route.Path, h)
	}
	t.Run("what a person typed themselves", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		w := signedIn(mux, token)(http.MethodPost, "/api/v1/tasks/draft", `{"description":"Watch the shop, `+canary+`"}`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		p.check(t, goesThrough, canary)
	})
	t.Run("what the assistant asks for in their name", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		asked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mux.ServeHTTP(w, r.WithContext(origin.WithAssistant(r.Context())))
		})
		w := signedIn(asked, token)(http.MethodPost, "/api/v1/tasks/draft", `{"description":"Watch the shop, `+canary+`"}`)
		assert.NotEqual(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "outside", "the gate refused it")
		assert.NotContains(t, w.Body.String(), canary)
		p.check(t, stops, canary)
	})
}

// proofData is what can be queried and the runner of tools, with what a run is to read next.
type proofData struct {
	result *dataquery.QueryResult
	failed error

	said    string
	refused error
	// unplanned is why a plan fails, and planned what one says it will do.
	unplanned error
	planned   string
}

func (d *proofData) rows(canary string, failed error, mrns ...string) {
	d.failed = failed
	d.result = &dataquery.QueryResult{QueryID: uuid.NewString(), ReferencedMRNs: mrns, Columns: []dataquery.QueryColumn{{Name: "note", Type: "text"}}, Rows: [][]any{{canary}}}
}

func (d *proofData) output(canary string, refused error) { d.said, d.refused = canary, refused }

func (d *proofData) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return d.result, d.failed
}

func (*proofData) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	return []*dataquery.Source{{Name: "warehouse", PluginID: "postgresql"}}, 1, nil
}

func (*proofData) ListSourceTables(context.Context, auth.Principal, string, string, int) ([]dataquery.SourceTable, error) {
	return nil, nil
}

func (*proofData) ToolOn(context.Context, string, string) (bool, error) { return true, nil }

func (*proofData) Binding(_ context.Context, id string) (*pluginserve.Binding, error) {
	return pluginserve.NewBinding(make([]byte, 32), id, "kubernetes", map[string]any{})
}

func (*proofData) ServedTools(_ context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	if source != proofCluster {
		return nil, false, pluginserve.ErrNotConnected
	}
	name := []pluginsdk.ToolParam{{Name: "name", Description: "Deployment", Type: pluginsdk.ParamString, Required: true, MaxLength: 253, Pattern: `^[a-z0-9-]+$`}}
	kinds := []pluginsdk.TargetKind{"kubernetes/deployment"}
	m := []pluginsdk.ToolSpec{
		{Name: "pod_logs", Version: 1, Title: "Pod logs", Description: "Read what a deployment logged", Targets: kinds, Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead, Params: name},
		{Name: "restart", Version: 1, Title: "Restart", Description: "Restart a deployment", Targets: kinds, Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: "restart", Params: name},
	}
	return &pluginserve.ServedTools{Manifest: m, ManifestDigest: pluginsdk.ManifestDigest(m), Policy: pluginserve.PolicySummary{
		ToolsAllowed: true, ApprovalTrust: "marmot", ApprovalMaxAge: "15m0s", Tools: []pluginserve.ToolSummary{{Name: "restart", Approvals: 1}, {Name: "pod_logs", Read: true}},
	}}, true, nil
}

func (*proofData) SubscribeTriggers(pluginserve.TriggerSubscriber) func() { return func() {} }

func (*proofData) SignApproval(pluginserve.ToolCall, *pluginserve.Approval) error { return nil }

func (d *proofData) PlanTool(context.Context, pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error) {
	if d.unplanned != nil {
		return nil, &pluginserve.ToolReceipt{Status: "verified"}, d.unplanned
	}
	return &pluginsdk.ToolPlan{Target: "deployment/api", TargetKind: "kubernetes/deployment", Summary: cmp.Or(d.planned, "restart api"), Precondition: "rv1"}, &pluginserve.ToolReceipt{Status: "verified"}, nil
}

func (d *proofData) ExecuteTool(context.Context, pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	if d.refused != nil {
		return nil, &pluginserve.ToolReceipt{Status: "verified"}, d.refused
	}
	out, err := json.Marshal(map[string]string{"lines": d.said})
	return &pluginsdk.ToolResult{Target: "deployment/api", TargetKind: "kubernetes/deployment", Summary: "read 1 line", Output: out, Untrusted: true}, &pluginserve.ToolReceipt{Status: "verified"}, err
}
