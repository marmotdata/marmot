//go:build linux

package localrunner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/tasks/taskstest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// An agent over the approval service over the local runner, joined as a server joins them. Only the model and what it may query are stand-ins.

// script is a model that does each step in turn, with what it was last told.
type script struct {
	*llmtest.Scripted
	mu    sync.Mutex
	steps []func(told string) llm.ToolCall
}

func (s *script) Start(string, []llm.ToolDef) llm.Conversation { return s }

func (s *script) Chat(string, string, []llm.ToolDef, json.RawMessage) (llm.Chat, error) {
	return s, nil
}

func (s *script) SendStream(ctx context.Context, turn llm.Turn, _ func(string)) (*llm.Reply, error) {
	return s.Send(ctx, turn)
}

func (s *script) Send(_ context.Context, turn llm.Turn) (*llm.Reply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.steps) == 0 {
		return nil, errors.New("the script is over")
	}
	told := turn.Text
	for _, r := range turn.Results {
		told += r.Content
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	return &llm.Reply{Calls: []llm.ToolCall{step(told)}, Stop: llm.StopToolUse, Usage: llm.TokenUsage{Input: 100, Output: 10}}, nil
}

func (s *script) Resolve(context.Context, modelconn.Purpose, string) (*modelconn.Resolved, error) {
	return &modelconn.Resolved{Model: s, Connection: modelconn.Connection{ID: "m", Name: "Scripted", Model: "scripted", ContextTokens: 200000}}, nil
}

// warehouse is one source with one row, for a run to have evidence to cite.
type warehouse struct{}

const warehouseQuery = "5f0c1b1e-6f0e-4b55-9a53-0d3b7a1f2c11"

func (warehouse) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return &dataquery.QueryResult{QueryID: warehouseQuery, Columns: []dataquery.QueryColumn{{Name: "waiting", Type: "bigint"}}, Rows: [][]any{{int64(9)}}}, nil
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

func TestAnAgentAsksForAChangeAPersonApprovesItAndItRunsOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))

	// Only admins may query sources until one of them lets others, and an agent uses a source only when whom it runs as may.
	_, err := r.db.Exec(r.ctx, `WITH role AS (INSERT INTO roles (name, description) VALUES ('analyst', 'May query') RETURNING id)
		INSERT INTO role_permissions (role_id, permission_id) SELECT role.id, permissions.id FROM role, permissions WHERE permissions.name = 'query_assets'`)
	require.NoError(t, err)
	users := user.NewService(user.NewPostgresRepository(r.db))
	alice, err := users.Create(r.ctx, user.CreateUserInput{Username: "alice", Name: "Alice", Password: "correct horse battery staple", RoleNames: []string{"user", "analyst"}})
	require.NoError(t, err)
	admin := r.admin()

	hub := &recordingHub{Hub: runner.ToolHub(nil)}
	broker := actions.NewService(actions.Config{}, actions.Deps{
		DB: r.db, Hub: hub, Switches: runner.Tools(), Bindings: runner, Tokens: tokens{}, OnBehalf: func(context.Context) bool { return false },
	})
	model := &script{Scripted: &llmtest.Scripted{}}
	limits := tasks.Limits{MaxSteps: 10, MaxQueries: 5, MaxRows: 100, MaxTokens: 100000, TimeoutSeconds: 60}
	agents := tasks.NewService(tasks.Config{Defaults: limits, Ceilings: limits, MaxConcurrentRuns: 1}, tasks.Deps{
		DB: r.db, Models: taskstest.Through{Finder: model}, Queries: warehouse{}, Catalog: warehouse{}, Access: tasks.NewFlatAccess(users, nil, nil),
		Actions: broker, Triggers: reports{runner.ToolHub(nil)}, Pipelines: r.schedules,
	})
	require.NoError(t, broker.SetGuard(actions.OriginTaskRun, agents.Guard()))
	who := r.person(broker, admin)
	her := r.person(broker, alice)

	// She writes it before anyone has switched its tool on, so it waits.
	owner := tasks.Actor{Principal: auth.NewUserPrincipal(alice)}
	agent, err := agents.Create(r.ctx, owner, tasks.Input{
		Name: "Keep the counter", Prompt: "Set the counter to what the queue needs.", Trigger: tasks.Trigger{Type: tasks.TriggerManual}, Sources: []string{"warehouse"},
		Actions: []tasks.ActionBinding{{Source: "p", Action: "put_count"}},
	})
	require.NoError(t, err)
	require.False(t, agent.Enabled)
	require.Len(t, agent.NeedsSwitchingOn, 1)
	_, err = agents.RunNow(r.ctx, owner, agent.ID)
	require.ErrorIs(t, err, tasks.ErrNeedsSwitchingOn)
	r.switchOn(runner, s.ID, "set_count", "put_count")
	r.servingNow(runner, "p")
	_, err = agents.Resume(r.ctx, owner, agent.ID)
	require.NoError(t, err)

	call := func(name string, input map[string]any) llm.ToolCall {
		raw, err := json.Marshal(input)
		assert.NoError(t, err)
		return llm.ToolCall{ID: uuid.NewString(), Name: name, Input: raw}
	}
	asked := func() *actions.Proposal {
		list, _, err := broker.ListForTask(r.ctx, agent.ID, actions.Filter{})
		if !assert.NoError(t, err) || !assert.Len(t, list, 1) {
			return &actions.Proposal{}
		}
		p, err := broker.Get(r.ctx, auth.NewUserPrincipal(admin), list[0].ID)
		assert.NoError(t, err)
		return p
	}
	var heard string
	model.steps = []func(string) llm.ToolCall{
		func(string) llm.ToolCall {
			return call("run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(*) AS waiting FROM queue"})
		},
		func(string) llm.ToolCall {
			return call("propose_action", map[string]any{"source": "p", "action": "put_count", "params": map[string]any{"count": 9}, "reason": "Nine are waiting.", "evidence": []string{"q1"}})
		},
		func(told string) llm.ToolCall {
			assert.Contains(t, told, "waiting for one person's approval")
			p := asked()
			assert.Equal(t, actions.StatusPending, p.Status)
			assert.Equal(t, "5", r.counter(), "nothing runs before someone approves")
			_, err := broker.Approve(r.ctx, her, p.ID, p.Version, "")
			assert.ErrorIs(t, err, actions.ErrNotAllowed, "owning the agent gives her no say")
			done, err := broker.Approve(r.ctx, who, p.ID, p.Version, "")
			if assert.NoError(t, err) {
				assert.Equal(t, actions.StatusSucceeded, done.Status, done.Error)
			}
			_, err = broker.Approve(r.ctx, who, p.ID, p.Version, "")
			assert.ErrorIs(t, err, actions.ErrClosed, "it cannot be approved into running twice")
			return call("check_changes", map[string]any{})
		},
		func(told string) llm.ToolCall {
			heard = told
			return call("submit_result", map[string]any{"outcome": "completed", "summary": "Proposed setting the counter to 9. A person approved it and it ran."})
		},
	}
	agents.Start(r.ctx)
	t.Cleanup(agents.Stop)
	started, err := agents.RunNow(r.ctx, owner, agent.ID)
	require.NoError(t, err)
	var run *tasks.Run
	require.Eventually(t, func() bool {
		run, err = agents.GetRun(r.ctx, started.ID, owner.Principal)
		return err == nil && run.FinishedAt != nil
	}, 30*time.Second, 50*time.Millisecond)
	require.Equal(t, tasks.StatusSucceeded, run.Status, run.Error)
	assert.Contains(t, heard, "it ran and succeeded", "the run hears what became of its change")
	assert.Equal(t, "9", r.counter())

	p := asked()
	assert.Equal(t, run.ID, p.RunID)
	assert.Equal(t, agent.Name, p.TaskName)
	assert.Equal(t, alice.ID, p.RunAs.ID)
	assert.Contains(t, string(p.Evidence), warehouseQuery, "the query it rests on is kept with it")
	require.Len(t, hub.executes(), 1)
	var events []string
	for _, e := range r.audited(runner, p.ID) {
		events = append(events, e.Event)
		assert.True(t, strings.HasSuffix(e.Origin, run.ID), "the runner's own log names the run")
	}
	assert.Equal(t, []string{pluginserve.AuditToolPlan, pluginserve.AuditToolIntent, pluginserve.AuditToolExecute}, events, "it ran once")

	// The way back is a person's to take, whatever became of the agent.
	require.NoError(t, agents.Delete(r.ctx, owner, agent.ID))
	undo, err := broker.Undo(r.ctx, who, p.ID)
	require.NoError(t, err)
	assert.Equal(t, "9", r.counter(), "an undo waits for approval too")
	undo, err = broker.Approve(r.ctx, who, undo.ID, undo.Version, "")
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, undo.Status, undo.Error)
	assert.Equal(t, "5", r.counter())
	v, err := broker.VerifyLog(r.ctx, actions.LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)
}

// reports is a hub that may not be there yet, as what tasks hear from the runners. Nothing is on when a server starts, so there is no hub to hear events from.
type reports struct{ pluginserve.HubFunc }

func (reports) SubscribeTriggers(pluginserve.TriggerSubscriber) func() { return func() {} }
