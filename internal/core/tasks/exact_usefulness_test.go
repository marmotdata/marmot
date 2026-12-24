package tasks

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// passes puts every change so far d further back. See halfAnHourPasses.
func (a *actionHarness) passes(t *testing.T, d time.Duration) {
	t.Helper()
	a.exec(t, `UPDATE task_action_proposals SET executed_at = executed_at - $1 * interval '1 second' WHERE executed_at IS NOT NULL`, int(d.Seconds()))
}

// wants is an agent's call for tool on the deployment name of payments.
func wants(id, tool, name string) llm.ToolCall {
	params := map[string]any{"kind": "deployment", "namespace": "payments", "name": name}
	if tool == "scale" {
		params["replicas"] = 2
	}
	return toolCall(id, "propose_action", map[string]any{"source": servedSource, "action": tool, "reason": "it hangs", "evidence": []string{}, "params": params})
}

// An agent that looks and then restarts or scales what it was approved to, on an ordinary schedule. A run asks for its change once the model has answered, so two runs half an hour apart may ask a few seconds less apart.
func TestUsefulAnAgentThatLooksFirstRunsOnItsSchedule(t *testing.T) {
	byEvent := func(a *actionHarness) *triggerDetail {
		start := unhealthy(a.clock, "", map[string]any{"condition": "unhealthy", "container": "api", "minutes": int64(3)})
		start.Alerts[0].Target = &agent.AlertTarget{Kind: "kubernetes/deployment", Namespace: "payments", Name: "api"}
		return start
	}
	for name, tc := range map[string]struct {
		tool  string
		every time.Duration
		event bool
	}{
		"restarts hourly by hand":               {"rollout_restart", time.Hour, false},
		"scales hourly by hand":                 {"scale", time.Hour, false},
		"restarts hourly on an event":           {"rollout_restart", time.Hour, true},
		"scales hourly on an event":             {"scale", time.Hour, true},
		"restarts each half hour by hand":       {"rollout_restart", 30 * time.Minute, false},
		"restarts each half hour on an event":   {"rollout_restart", 30 * time.Minute, true},
		"scales each half hour, never too soon": {"scale", 31 * time.Minute, false},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			a.hub.served.Policy.Standing = true
			b := scaleBinding()
			b.Approvals = 1
			in := writeTask(b, ActionBinding{Source: servedSource, Action: "rollout_restart", Params: map[string]ParamNarrowing{"namespace": {Values: []string{"payments"}}}, Approvals: 1},
				ActionBinding{Source: servedSource, Action: "workload_status"})
			if tc.event {
				in.Trigger = Trigger{Type: TriggerEvent, On: &onWorkloads}
			}
			task := a.mustCreate(t, in)
			run := func() *actions.Proposal {
				script := []func(llm.Turn) *llm.Reply{reply(observes("c1")), reply(wants("c2", tc.tool, "api")), done("Done as asked.")}
				var p *actions.Proposal
				if tc.event {
					_, p = a.eventRun(t, task, byEvent(a), script...)
				} else {
					_, p = a.testerRun(t, task, script...)
				}
				return p
			}
			p := run()
			require.NotNil(t, p)
			require.Equal(t, actions.StatusPending, p.Status)
			a.approvesExactly(t, p)
			before, cards := len(a.hub.executes), 0
			for i := range 8 {
				// The model takes ten seconds less every other time
				late := time.Duration(1-2*(i%2)) * 10 * time.Second
				a.passes(t, tc.every+late)
				switch p := run(); {
				case p == nil:
					t.Logf("run %d is given the card that waits", i+1)
				case p.Status == actions.StatusPending:
					cards++
					t.Logf("run %d: %s", i+1, p.ApprovalReason)
				}
			}
			ran := 0
			for _, call := range a.hub.executes[before:] {
				if call.Request.Tool == tc.tool {
					ran++
				}
			}
			assert.Equal(t, 8, ran, "changes made in 8 runs, with %d cards", cards)
		})
	}
}

// Two agents, or one agent on two targets, each under an approval of its own.
func TestUsefulAgentsDoNotHoldEachOtherUp(t *testing.T) {
	a := newActionHarness(t)
	a.hub.served.Policy.Standing = true
	agentFor := func(name string) *Task {
		in := writeTask(ActionBinding{Source: servedSource, Action: "rollout_restart", Params: map[string]ParamNarrowing{"namespace": {Values: []string{"payments"}}}, Approvals: 1},
			ActionBinding{Source: servedSource, Action: "workload_status"})
		in.Name = "look after " + name
		return a.mustCreate(t, in)
	}
	run := func(task *Task, name string) *actions.Proposal {
		_, p := a.testerRun(t, task, reply(observes("c1")), reply(wants("c2", "rollout_restart", name)), done("Done as asked."))
		require.NotNil(t, p)
		return p
	}
	api, web := agentFor("api"), agentFor("web")
	a.approvesExactly(t, run(api, "api"))
	a.approvesExactly(t, run(web, "web"))
	for range 3 {
		a.halfAnHourPasses(t)
		p := run(api, "api")
		assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
		p = run(web, "web")
		assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
	}
	a.halfAnHourPasses(t)
	_, first := a.testerRun(t, api, reply(observes("c1")), reply(wants("c2", "rollout_restart", "api")), reply(wants("c3", "rollout_restart", "web")), done("Done as asked."))
	require.NotNil(t, first)
	list, _, err := a.actions.ListForTask(t.Context(), api.ID, actions.Filter{Status: []string{actions.StatusPending}})
	require.NoError(t, err)
	assert.Empty(t, list, "one run on both targets")
}

// What the next runs do once a person decided on the card that waits.
func TestUsefulTheNextRunAfterACardWasDecided(t *testing.T) {
	for name, again := range map[string]bool{"approved": false, "approved and not asked again": true} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			task := a.restarter(t, nil)
			run := func() *actions.Proposal {
				_, p := a.testerRun(t, task, reply(observes("c1")), reply(restarts("c2")), done("Done as asked."))
				return p
			}
			a.halfAnHourPasses(t)
			require.Equal(t, actions.StatusSucceeded, run().Status)
			p := run()
			require.NotNil(t, p)
			require.Equal(t, actions.StatusPending, p.Status)
			a.halfAnHourPasses(t)
			require.Nil(t, run(), "the card still waits, so the next run is given that one")
			p, err := a.actions.ApproveWith(t.Context(), a.person(t, a.aliceU), p.ID, p.Version, actions.ApproveOptions{DontAskAgain: again})
			require.NoError(t, err)
			require.Equal(t, actions.StatusSucceeded, p.Status, p.Error)
			a.halfAnHourPasses(t)
			p = run()
			require.NotNil(t, p)
			assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
		})
	}
}
