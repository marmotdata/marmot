//go:build linux

package localrunner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/tasks/taskstest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Everything is stopped while an agent's change is in the middle of running, with the switch, the broker, the agents, the runner's process and its plugin joined as a server joins them. Only the model and what it may query are stand-ins.
func TestStoppingEverythingInTheMiddleOfAnAgentsChange(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.switchedBy = func(ctx context.Context) (held bool, err error) {
		err = r.db.QueryRow(ctx, `SELECT actions_paused FROM task_action_settings WHERE id`).Scan(&held)
		return held, err
	}
	runner := r.server("one", time.Millisecond)
	hold := filepath.Join(filepath.Dir(r.state), "hold")
	require.NoError(t, os.WriteFile(hold, nil, 0o600))
	require.NoError(t, os.WriteFile(r.state, []byte("5"), 0o600))
	s, err := r.schedules.CreateSchedule(r.ctx, "p", "faketools", map[string]any{"state_file": r.state, "hold_file": hold}, "0 3 * * *", true, false, false, nil)
	require.NoError(t, err)
	r.switchOn(runner, s.ID, "set_count", "put_count")
	r.servingNow(runner, "p")

	hub := &recordingHub{Hub: runner.ToolHub(nil)}
	broker := actions.NewService(actions.Config{}, actions.Deps{
		DB: r.db, Hub: hub, Switches: runner.Tools(), Bindings: runner, Tokens: tokens{}, OnBehalf: func(context.Context) bool { return false },
	})
	model := &script{Scripted: &llmtest.Scripted{}}
	limits := tasks.Limits{MaxSteps: 10, MaxQueries: 5, MaxRows: 100, MaxTokens: 100000, TimeoutSeconds: 120}
	agents := tasks.NewService(tasks.Config{Defaults: limits, Ceilings: limits, MaxConcurrentRuns: 1}, tasks.Deps{
		DB: r.db, Models: taskstest.Through{Finder: model}, Queries: warehouse{}, Catalog: warehouse{}, Access: tasks.NewFlatAccess(user.NewService(user.NewPostgresRepository(r.db)), nil, nil),
		Actions: broker, Triggers: reports{runner.ToolHub(nil)}, Pipelines: r.schedules,
	})
	require.NoError(t, broker.SetGuard(actions.OriginTaskRun, agents.Guard()))
	admin := auth.NewUserPrincipal(r.admin())
	who, owner := r.person(broker, r.admin()), tasks.Actor{Principal: admin}
	agent, err := agents.Create(r.ctx, owner, tasks.Input{
		Name: "Keep the counter", Prompt: "Set the counter to what the queue needs.", Trigger: tasks.Trigger{Type: tasks.TriggerSchedule, Cron: "0 * * * *"}, Sources: []string{"warehouse"},
		Actions: []tasks.ActionBinding{{Source: "p", Action: "put_count"}},
	})
	require.NoError(t, err)

	call := func(name string, input map[string]any) llm.ToolCall {
		raw, err := json.Marshal(input)
		assert.NoError(t, err)
		return llm.ToolCall{ID: uuid.NewString(), Name: name, Input: raw}
	}
	query := func(string) llm.ToolCall {
		return call("run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(*) AS waiting FROM queue"})
	}
	asked := make(chan string, 1)
	approved := make(chan *actions.Proposal, 1)
	model.steps = []func(string) llm.ToolCall{
		query,
		func(string) llm.ToolCall {
			return call("propose_action", map[string]any{"source": "p", "action": "put_count", "params": map[string]any{"count": 9}, "reason": "Nine are waiting.", "evidence": []string{"q1"}})
		},
		func(string) llm.ToolCall {
			check := call("check_changes", map[string]any{})
			list, _, err := broker.ListForTask(r.ctx, agent.ID, actions.Filter{})
			if !assert.NoError(t, err) || !assert.Len(t, list, 1) {
				return check
			}
			asked <- list[0].ID
			go func() {
				p, err := broker.Approve(r.ctx, who, list[0].ID, list[0].Version, "")
				assert.NoError(t, err)
				approved <- p
			}()
			// The plugin is in the middle of it once this is there, and stays there
			assert.Eventually(t, func() bool { _, err := os.Stat(hold + ".reached"); return err == nil }, 20*time.Second, 20*time.Millisecond)
			_, err = broker.Pause(r.ctx, admin, "incident")
			assert.NoError(t, err)
			return check
		},
	}
	agents.Start(r.ctx)
	t.Cleanup(agents.Stop)
	runsOf := func() (out []*tasks.Run) {
		t.Helper()
		var ids []string
		require.NoError(t, r.db.QueryRow(r.ctx, `SELECT COALESCE(array_agg(id::text ORDER BY created_at), '{}') FROM task_runs WHERE task_id = $1`, agent.ID).Scan(&ids))
		for _, one := range ids {
			run, err := agents.GetRun(r.ctx, one, admin)
			require.NoError(t, err)
			out = append(out, run)
		}
		return out
	}
	_, err = agents.RunNow(r.ctx, owner, agent.ID)
	require.NoError(t, err)

	var p *actions.Proposal
	select {
	case p = <-approved:
	case <-time.After(60 * time.Second):
		t.Fatal("the change still runs")
	}
	require.NotNil(t, p)
	id := <-asked
	require.Eventually(t, func() bool { return runsOf()[0].FinishedAt != nil }, 30*time.Second, 50*time.Millisecond)
	assert.Equal(t, tasks.StatusCancelled, runsOf()[0].Status)
	assert.Contains(t, runsOf()[0].Error, "every agent was stopped")

	assert.Equal(t, []string{actions.StatusFailed, actions.CodeOutcomeUnknown}, []string{p.Status, p.ErrorCode})
	assert.Contains(t, p.Error, "Everything was stopped while it was running, so it may or may not have happened.")
	_, says := actions.WhatBecame(p)
	assert.Contains(t, says, actions.MayHaveRun)
	card, err := broker.Card(r.ctx, admin, p)
	require.NoError(t, err)
	assert.Equal(t, "Nobody can say whether it ran, so Marmot cannot undo it.", card.Undo)
	var audit []string
	for _, e := range r.audited(runner, id) {
		audit = append(audit, e.Event)
	}
	assert.Equal(t, []string{pluginserve.AuditToolPlan, pluginserve.AuditToolIntent, pluginserve.AuditToolExecute}, audit, "its runner had it when it was stopped, and says how it ended")

	// Three of its hours pass, and the scheduler looks more than once
	_, err = r.db.Exec(r.ctx, `UPDATE tasks SET next_run_at = NOW() - INTERVAL '3 hours' WHERE id = $1`, agent.ID)
	require.NoError(t, err)
	time.Sleep(25 * time.Second)
	assert.Len(t, runsOf(), 1, "it does not start while everything is stopped")
	_, err = agents.RunNow(r.ctx, owner, agent.ID)
	require.ErrorIs(t, err, tasks.ErrAllStopped)
	assert.Zero(t, runner.childPID())

	model.mu.Lock()
	model.steps = []func(string) llm.ToolCall{query, func(string) llm.ToolCall {
		return call("submit_result", map[string]any{"outcome": "completed", "summary": "Nine are waiting [q1]."})
	}}
	model.mu.Unlock()
	_, err = broker.Resume(r.ctx, who, "over")
	require.NoError(t, err)
	require.Eventually(t, func() bool { all := runsOf(); return len(all) > 1 && all[1].FinishedAt != nil }, 90*time.Second, 100*time.Millisecond, "it goes on by itself")
	assert.Equal(t, tasks.StatusSucceeded, runsOf()[1].Status, runsOf()[1].Error)
	time.Sleep(25 * time.Second)
	assert.Len(t, runsOf(), 2, "one run makes up for the hours it missed")

	_, err = broker.Approve(r.ctx, who, id, p.Version, "")
	require.ErrorIs(t, err, actions.ErrClosed)
	assert.Len(t, hub.executes(), 1, "the change is never sent again")
	assert.Equal(t, "5", r.counter())
	v, err := broker.VerifyLog(r.ctx, actions.LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)
}
