package v1

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/tasks/taskstest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// countingModels is the one model connected. It answers every run at once and counts them.
type countingModels struct {
	mu   sync.Mutex
	runs int
}

func (m *countingModels) Resolve(context.Context, modelconn.Purpose, string) (*modelconn.Resolved, error) {
	answer := func(llm.Turn) *llm.Reply {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.runs++
		return &llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "1", Name: "submit_result", Input: json.RawMessage(`{"outcome":"completed","summary":"Nothing is wrong."}`)}}}
	}
	return &modelconn.Resolved{Connection: modelconn.Connection{ID: "one", Name: "One", Model: "one", ContextTokens: 200_000}, Model: &llmtest.Scripted{Replies: []any{answer}}}, nil
}

// noSources is an instance with nothing to query.
type noSources struct{ tasks.QueryService }

func (noSources) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	return nil, 0, nil
}

// Each server of an instance runs agents over the one database: a run happens once, and what one server was asked for another does once the first has stopped.
func TestTwoServersShareTheirAgents(t *testing.T) {
	db := pgtest.TempDB(t)
	plugin.GetLoadState().MarkReady()
	users, accounts := user.NewService(user.NewPostgresRepository(db)), serviceaccount.NewService(serviceaccount.NewPostgresRepository(db))
	cfg := &config.Config{Agents: config.AgentsConfig{
		Enabled: true, MaxConcurrentRuns: 2,
		Defaults: config.AgentLimitsConfig{MaxSteps: 5, MaxQueries: 5, MaxRows: 10, MaxTokens: 100000, TimeoutSeconds: 60},
		Ceilings: config.AgentLimitsConfig{MaxSteps: 5, MaxQueries: 5, MaxRows: 10, MaxTokens: 100000, TimeoutSeconds: 60},
	}}
	cfg.Query.Enabled = true
	model := &countingModels{}
	server := func() *Server {
		setup, runner := wired(t, db, true)
		s := &Server{actions: setup, agents: newAgents(cfg, tasks.Deps{DB: db, Models: taskstest.Through{Finder: model}, Queries: noSources{}, Catalog: asset.NewService(asset.NewPostgresRepository(db, nil)), Access: newAgentAccess(users, accounts), ServiceAccounts: accounts}, setup, runner, nil)}
		s.StartAgents()
		t.Cleanup(s.agents.Stop)
		return s
	}
	one, two := server(), server()
	ctx, by := context.Background(), tasks.Actor{Principal: seededAdmin(t, db)}
	it, err := one.agents.Create(ctx, by, tasks.Input{Name: "Watcher", Prompt: "Say whether anything is wrong.", Trigger: tasks.Trigger{Type: tasks.TriggerManual}})
	require.NoError(t, err)
	run := func(on *Server) {
		t.Helper()
		r, err := on.agents.RunNow(ctx, by, it.ID)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			r, err = two.agents.GetRun(ctx, r.ID, by.Principal)
			return err == nil && r.FinishedAt != nil
		}, time.Minute, 50*time.Millisecond)
		assert.Equal(t, tasks.StatusSucceeded, r.Status, r.Error)
	}
	run(one)
	one.agents.Stop()
	run(two)
	model.mu.Lock()
	defer model.mu.Unlock()
	assert.Equal(t, 2, model.runs, "each run happened once")
}

func TestWithAgentsSwitchedOffNothingTheyAskedForGoesAhead(t *testing.T) {
	db := pgtest.TempDB(t)
	setup, runner := wired(t, db, true)
	cfg := &config.Config{}
	cfg.Agents.Enabled = true
	assert.Nil(t, newAgents(cfg, tasks.Deps{DB: db}, setup, runner, nil), "they are off where queries are")
	s := &Server{actions: setup}
	s.StartAgents()
	require.Error(t, setup.service.SetGuard(actions.OriginTaskRun, actions.Unguarded{}))
	p := &actions.Proposal{ID: uuid.NewString(), Origin: actions.Origin(actions.OriginTaskRun, uuid.NewString())}
	require.ErrorContains(t, tasks.SwitchedOff().Allowed(t.Context(), p), "agents are switched off")
	p.UndoOf = uuid.NewString()
	require.NoError(t, tasks.SwitchedOff().Allowed(t.Context(), p), "what they changed can still be undone")
}

func TestWithDataQueriesOffNothingCountedIsRead(t *testing.T) {
	assert.Nil(t, measuredFacts(nil, nil, nil, nil))
	assert.NotNil(t, measuredFacts(struct{ dataquery.Service }{}, nil, nil, nil))
}
