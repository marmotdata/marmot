package actions

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// newRollback is newStanding with the Kubernetes plugin's rollout_undo, which goes to the version before the current one when it is told none. payments/api runs v2 and ran v1 before.
func newRollback(t *testing.T) (h *harness, running func() string) {
	h = newStanding(t)
	now, before := "app:v2", "app:v1"
	h.hub.respecify("label", func(s *pluginsdk.ToolSpec) {
		s.Name, s.Title, s.Inverse, s.Risk = "rollout_undo", "Roll back a Deployment", "rollout_undo", pluginsdk.RiskCostly
		s.Params = append(s.Params[:2:2], pluginsdk.ToolParam{Name: "to_revision", Description: "Revision to restore. Defaults to the one before the current", Type: pluginsdk.ParamInt, Min: 1, Max: 1 << 31})
	})
	h.hub.policy("label", func(s *pluginserve.ToolSummary) { s.Name = "rollout_undo" })
	h.hub.plan = func(p *pluginsdk.ToolPlan) {
		p.Summary = fmt.Sprintf("Roll deployment payments/api back from %s to %s", now, before)
		p.Before, p.After = json.RawMessage(`{"image":"`+now+`"}`), json.RawMessage(`{"image":"`+before+`"}`)
	}
	h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		now, before = before, now
		return h.hub.done(call)
	}
	return h, func() string { return now }
}

// alice approved going back from v2 to v1. Going back from v1 to v2 is given the same parameters and is the opposite change, so a run that read something asks about it.
func TestReviewTheSameParametersForAnotherChangeAsk(t *testing.T) {
	h, running := newRollback(t)
	h.exactly(readBefore(h.request("bob", "rollout_undo")))
	require.Equal(t, "app:v1", running())
	p := h.propose(readBefore(h.request("bob", "rollout_undo")))
	t.Logf("%s: %s", p.Status, p.Summary)
	assert.Equal(t, StatusPending, p.Status)
	assert.Equal(t, "app:v1", running(), "what alice approved going away from runs again, and nobody was asked")
}

// What is only another way to the same end is the same change: a restart of whatever runs now, and the same number of replicas from another one.
func TestReviewTheSameEndFromAnotherStateRuns(t *testing.T) {
	for _, tool := range []string{"scale", "rollout_restart"} {
		t.Run(tool, func(t *testing.T) {
			h := newStanding(t)
			n := 1
			h.hub.plan = func(p *pluginsdk.ToolPlan) {
				n++
				p.Before, p.Summary = json.RawMessage(fmt.Sprintf(`{"replicas":%d,"restarted":%d}`, n, n)), fmt.Sprintf("From %d", n)
				p.After = json.RawMessage(`{"replicas":4}`)
				if tool == "rollout_restart" {
					p.After = json.RawMessage(fmt.Sprintf(`{"restarted":%d}`, n+1))
				}
			}
			h.exactly(readBefore(h.request("bob", tool)))
			h.clock = h.clock.Add(24 * time.Hour)
			p := h.propose(readBefore(h.request("bob", tool)))
			assert.Equal(t, StatusSucceeded, p.Status, p.Error)
		})
	}
}

// A change that ran without anybody being asked and is wanted again a moment later did not help, so somebody is asked. After half an hour, as long as an event on the same target is held back, it runs as before.
func TestReviewAnApprovalAfterAReadDoesNotRunAgainAtOnce(t *testing.T) {
	h := newStanding(t)
	h.exactly(readBefore(h.request("bob", "rollout_restart")))
	h.clock = h.clock.Add(time.Hour)
	require.Equal(t, StatusSucceeded, h.propose(readBefore(h.request("bob", "rollout_restart"))).Status)
	for _, after := range []time.Duration{time.Second, 5 * time.Minute} {
		h.clock = h.clock.Add(after)
		assert.Equal(t, StatusPending, h.propose(readBefore(h.request("bob", "rollout_restart"))).Status, "%s later", after)
	}
	assert.Equal(t, StatusSucceeded, h.propose(h.request("bob", "rollout_restart")).Status, "a run that read nothing is not held")
	h.clock = h.clock.Add(31 * time.Minute)
	assert.Equal(t, StatusSucceeded, h.propose(readBefore(h.request("bob", "rollout_restart"))).Status)
}

// The list of what was approved in advance is where somebody ends one, and it shows this sentence and who gave it. It says what runs, on what and for whom.
func TestReviewAnExactApprovalSaysWhatItIsFor(t *testing.T) {
	h := newStanding(t)
	h.exactly(readBefore(h.request("bob", "scale")))
	h.exactly(readBefore(h.request("bob", "rollout_restart")))
	other := readBefore(h.request("bob", "scale"))
	other.Params["name"] = "web"
	h.exactly(other)
	rules := h.rulesOf("alice")
	require.Len(t, rules, 3)
	for _, r := range rules {
		t.Log(r.Says)
		assert.Contains(t, r.Says, r.Target[len("deployment/"):], "the target")
		assert.Contains(t, r.Says, "any person or agent", "carol's change runs on it too")
	}
	assert.NotEqual(t, rules[0].Says, rules[1].Says)
	assert.Equal(t, StatusSucceeded, h.propose(readBefore(h.request("carol", "scale"))).Status)
}
