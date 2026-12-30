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

func restarts(id string) llm.ToolCall {
	return toolCall(id, "propose_action", map[string]any{
		"source": servedSource, "action": "rollout_restart", "reason": "it hangs", "evidence": []string{},
		"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api"},
	})
}

// restarter is an agent that may look at payments/api and restart it. alice approved the restart in advance on the card of a run that looked first.
func (a *actionHarness) restarter(t *testing.T, trig *Trigger) *Task {
	a.hub.served.Policy.Standing = true
	in := writeTask(
		ActionBinding{Source: servedSource, Action: "rollout_restart", Params: map[string]ParamNarrowing{"namespace": {Values: []string{"payments"}}}, Approvals: 1},
		ActionBinding{Source: servedSource, Action: "workload_status"},
	)
	if trig != nil {
		in.Trigger = *trig
	}
	task := a.mustCreate(t, in)
	_, p := a.testerRun(t, task, reply(observes("c1")), reply(restarts("c2")), done("Asked."))
	require.NotNil(t, p)
	require.Equal(t, actions.StatusPending, p.Status)
	p, err := a.actions.ApproveWith(t.Context(), a.person(t, a.aliceU), p.ID, p.Version, actions.ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, p.Status, p.Error)
	return task
}

func (a *actionHarness) restarted() (n int) {
	for _, call := range a.hub.executes {
		if call.Request.Tool == "rollout_restart" {
			n++
		}
	}
	return n
}

// An agent that looks and then restarts what it was approved to restart does so without asking, by hand, on a schedule and on an event that says only what happened.
func TestReviewAnAgentThatLooksAndRestartsIsNotAsked(t *testing.T) {
	for name, facts := range map[string]map[string]any{
		"no event":            nil,
		"an event with facts": {"condition": "unhealthy", "container": "web", "image": "ghcr.io/acme/web:1.2", "state": "running", "restart_count": 0, "minutes": int64(3)},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			looks := []func(llm.Turn) *llm.Reply{reply(observes("c1")), reply(restarts("c2")), done("Restarted.")}
			var p *actions.Proposal
			if facts == nil {
				task := a.restarter(t, nil)
				_, p = a.testerRun(t, task, looks...)
			} else {
				task := a.restarter(t, &Trigger{Type: TriggerEvent, On: &onWorkloads})
				start := unhealthy(a.clock, "", facts)
				start.Alerts[0].Target = &agent.AlertTarget{Kind: "kubernetes/deployment", Namespace: "payments", Name: "api"}
				_, p = a.eventRun(t, task, start, looks...)
			}
			require.NotNil(t, p)
			assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
		})
	}
}

// An agent that runs every five minutes and reads each time that a restart is needed restarts once, and then somebody is asked whether it helps.
func TestReviewWhatIsReadDoesNotRepeatAChangeInEveryRun(t *testing.T) {
	a := newActionHarness(t)
	task := a.restarter(t, &Trigger{Type: TriggerSchedule, Cron: "*/5 * * * *"})
	before := a.restarted()
	for range 12 {
		a.clock = a.clock.Add(5 * time.Minute)
		a.testerRun(t, task, reply(observes("c1")), reply(restarts("c2")), reply(restarts("c3")), reply(restarts("c4")), done("Restarted."))
	}
	assert.LessOrEqual(t, a.restarted()-before, 2, "restarts in an hour that nobody was asked about")
}
