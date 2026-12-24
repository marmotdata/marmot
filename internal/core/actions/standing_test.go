package actions

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// newStanding is a harness whose runner takes approvals given in advance.
func newStanding(t *testing.T) *harness {
	h := newHarness(t)
	h.hub.mu.Lock()
	h.hub.served.Policy.Standing = true
	h.hub.mu.Unlock()
	return h
}

// dontAsk has name approve a new change of tool and not be asked again, and returns the rule that made.
func (h *harness) dontAsk(name, tool string) *StandingRule {
	h.t.Helper()
	p := h.propose(h.request("bob", tool))
	p, err := h.ApproveWith(h.t.Context(), h.person(name), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(h.t, err)
	require.Equal(h.t, StatusSucceeded, p.Status, p.Error)
	rules, err := h.StandingRules(h.t.Context(), h.principal(name))
	require.NoError(h.t, err)
	require.NotEmpty(h.t, rules)
	return rules[0]
}

func TestAnApprovalGivenInAdvanceRunsTheNextOne(t *testing.T) {
	h := newStanding(t)
	first := h.propose(h.request("bob", "scale"))
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), first.ID)
	require.NoError(t, err)
	until := h.clock.Add(standingFor)
	want := "Until " + until.Format("2 January") + ", Marmot may scale payments/api for any person or agent without asking, with any replicas except 0."
	assert.True(t, can[first.ID].DontAskAgain.Allowed)
	assert.Equal(t, want, can[first.ID].Says)

	rule := h.dontAsk("alice", "scale")
	assert.Equal(t, want, rule.Says)
	assert.Equal(t, "alice", rule.SetBy.Name)
	assert.Equal(t, until, *rule.ExpiresAt)
	h.announcer.take()

	h.clock = h.clock.Add(time.Hour)
	p := h.propose(h.request("carol", "scale"))
	assert.Equal(t, StatusSucceeded, p.Status, p.Error)
	assert.Equal(t, RuleStanding, p.ApprovalRule)
	assert.Equal(t, rule.ID, p.StandingRuleID)
	assert.Empty(t, h.announcer.take(), "nobody is asked")
	_, text := WhatBecame(p)
	assert.Equal(t, "Approved in advance by alice. Done.", text)

	sent := h.hub.executes[len(h.hub.executes)-1].Approval
	assert.Equal(t, pluginserve.ApprovalRuleStanding, sent.Rule)
	assert.Equal(t, &pluginserve.Standing{RuleID: rule.ID, Target: "deployment/payments/api", ToolVersion: 1, Until: until, SignedAt: h.clock}, sent.Standing)
	require.Len(t, sent.Approvers, 1)
	assert.Equal(t, h.users["alice"].ID, sent.Approvers[0].UserID)
	assert.Equal(t, rule.CreatedAt, sent.Approvers[0].ApprovedAt)

	assert.Equal(t, []string{EventProposed, EventRuleApplied, EventExecuting, EventSucceeded}, kinds(h.events(p.ID)))
	assert.Equal(t, rule.ID, h.detail(p.ID, EventRuleApplied)["rule_id"])
	h.logVerifies()

	other := h.request("bob", "scale")
	other.Params["name"] = "web"
	assert.Equal(t, StatusPending, h.propose(other).Status, "another target is another question")
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "label")).Status, "and so is another tool")
}

func TestARestartCanBeApprovedInAdvanceWhateverManagesItsTarget(t *testing.T) {
	h := newStanding(t)
	h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "compose", "name": "media"}}}, true)
	rule := h.dontAsk("alice", "rollout_restart")
	assert.NotContains(t, rule.Says, "whatever")
	assert.Equal(t, StatusSucceeded, h.propose(h.request("bob", "rollout_restart")).Status)
}

func TestWhatBringsTheQuestionBack(t *testing.T) {
	for name, change := range map[string]func(h *harness, r *StandingRule, req *Request){
		"it ran out": func(h *harness, _ *StandingRule, _ *Request) { h.clock = h.clock.Add(standingFor) },
		"it was withdrawn": func(h *harness, r *StandingRule, _ *Request) {
			require.NoError(h.t, h.Withdraw(h.t.Context(), h.person("alice"), r.ID))
		},
		"its person left": func(h *harness, _ *StandingRule, _ *Request) { h.deactivate("alice") },
		"its person was deleted": func(h *harness, _ *StandingRule, _ *Request) {
			h.exec(`UPDATE ingestion_schedules SET owner_user_id = NULL`)
			h.exec(`DELETE FROM users WHERE username = 'alice'`)
		},
		"the pipeline has another owner": func(h *harness, _ *StandingRule, _ *Request) {
			h.exec(`UPDATE ingestion_schedules SET owner_user_id = $1`, h.users["carol"].ID)
		},
		"its person lost the right to approve": func(h *harness, _ *StandingRule, _ *Request) {
			h.exec(`DELETE FROM user_roles WHERE user_id = $1`, h.users["alice"].ID)
		},
		"the runner names other approvers": func(h *harness, _ *StandingRule, _ *Request) {
			h.hub.policy("scale", func(t *pluginserve.ToolSummary) { t.Approvers = []string{"admin"} })
		},
		"the runner wants two": func(h *harness, _ *StandingRule, _ *Request) {
			h.hub.policy("scale", func(t *pluginserve.ToolSummary) { t.Approvals = 2 })
		},
		"the runner stopped taking them": func(h *harness, _ *StandingRule, _ *Request) { h.hub.served.Policy.Standing = false },
		"the tool has a new version": func(h *harness, _ *StandingRule, _ *Request) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Version = 2 })
		},
		"the tool changed and kept its version": func(h *harness, _ *StandingRule, _ *Request) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Description = "Change replicas and memory" })
		},
		"the tool became destructive": func(h *harness, _ *StandingRule, _ *Request) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Risk = pluginsdk.RiskDestructive })
			h.hub.policy("scale", func(t *pluginserve.ToolSummary) { t.Approvals = 2 })
		},
		"the pipeline's settings changed": func(h *harness, _ *StandingRule, _ *Request) {
			h.exec(`UPDATE ingestion_schedules SET config = '{"context": "production"}'`)
		},
		"something manages the target now": func(h *harness, _ *StandingRule, _ *Request) {
			h.exec(`UPDATE assets SET metadata = '{"managed_by": [{"manager": "flux"}]}'`)
		},
		"the catalog no longer knows the target": func(h *harness, _ *StandingRule, _ *Request) { h.exec(`DELETE FROM assets`) },
		"the target's kind is another": func(h *harness, _ *StandingRule, _ *Request) {
			h.hub.plan = func(p *pluginsdk.ToolPlan) { p.TargetKind = "kubernetes/statefulset" }
		},
		"the target's name holds what nobody can see": func(h *harness, _ *StandingRule, _ *Request) {
			h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target += "\u200b" }
		},
		"the run read something sensitive": func(_ *harness, _ *StandingRule, req *Request) { req.Rule.Because = "Read customers.email" },
		"it asks for two approvals":        func(_ *harness, _ *StandingRule, req *Request) { req.Rule.Approvals = 2 },
		"it waits on somebody else": func(h *harness, _ *StandingRule, req *Request) {
			req.Origin = Origin(OriginTaskRun, uuid.NewString())
			req.Rule.Approvers = []ApproverRef{{Type: ApproverUser, ID: h.users["carol"].ID}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			h.catalog("Deployment", "payments/api", nil, true)
			rule := h.dontAsk("alice", "scale")
			before := h.executes()
			req := h.request("bob", "scale")
			change(h, rule, &req)
			p := h.propose(req)
			assert.Equal(t, StatusPending, p.Status)
			assert.Empty(t, p.StandingRuleID)
			assert.Equal(t, before, h.executes())
			h.logVerifies()
		})
	}
}

func TestWhatIsNeverApprovedInAdvance(t *testing.T) {
	for name, tc := range map[string]struct {
		tool  string
		setUp func(h *harness, req *Request)
		why   string
	}{
		"what can destroy": {"delete_deployment", nil, "it can destroy data"},
		"what cannot be undone": {"scale", func(h *harness, _ *Request) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Reversibility, s.Inverse = pluginsdk.ReversibilityIrreversible, "" })
		}, "it cannot be undone"},
		"what needs two": {"scale", func(_ *harness, req *Request) { req.Rule.Approvals = 2 }, "it needs more than one approval"},
		"what something else manages": {"scale", func(h *harness, _ *Request) {
			h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "flux"}}}, true)
		}, "something else manages its target"},
		"what a run that read something sensitive asks": {"scale", func(_ *harness, req *Request) { req.Rule.Because = "Read customers.email" }, "somebody has to look at"},
		"what the runner does not take":                 {"scale", func(h *harness, _ *Request) { h.hub.served.Policy.Standing = false }, "the runner for this pipeline does not take"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			req := h.request("bob", tc.tool)
			if tc.setUp != nil {
				tc.setUp(h, &req)
			}
			p := h.propose(req)
			can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
			require.NoError(t, err)
			assert.True(t, can[p.ID].Approve.Allowed)
			assert.False(t, can[p.ID].DontAskAgain.Allowed)
			assert.Contains(t, can[p.ID].DontAskAgain.Reason, tc.why)
			assert.Empty(t, can[p.ID].Says)
			_, err = h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
			require.ErrorIs(t, err, ErrNotInAdvance)
			assert.Equal(t, StatusPending, h.reload(p.ID).Status, "and nothing was approved")
			rules, err := h.StandingRules(t.Context(), h.principal("admin"))
			require.NoError(t, err)
			assert.Empty(t, rules)
		})
	}
}

func TestAnUndoAsksEvenWhereItsToolWasApprovedInAdvance(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	p := h.propose(h.request("bob", "scale"))
	require.Equal(t, StatusSucceeded, p.Status)
	undo, err := h.Undo(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusPending, undo.Status)
}

func TestARuleIsCheckedAgainWhenItsChangeIsSent(t *testing.T) {
	for name, change := range map[string]func(h *harness, r *StandingRule){
		"withdrawn": func(h *harness, r *StandingRule) {
			require.NoError(h.t, h.Withdraw(h.t.Context(), h.person("alice"), r.ID))
		},
		"its person left": func(h *harness, _ *StandingRule) { h.deactivate("alice") },
		"something denies": func(h *harness, r *StandingRule) {
			_, err := h.Deny(h.t.Context(), h.person("admin"), r.PipelineID, "", "")
			require.NoError(h.t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			rule := h.dontAsk("alice", "scale")
			before := h.executes()
			// Withdrawn after the change started and before it is sent, which the switches are read between
			seen := 0
			s := h.server(h.hub)
			s.deps.Switches = switchFunc(func() {
				if seen++; seen == 2 {
					change(h, rule)
				}
			})
			out, err := s.Propose(t.Context(), h.request("bob", "scale"))
			require.NoError(t, err)
			assert.Equal(t, StatusRefused, out.Proposal.Status)
			assert.Equal(t, before, h.executes(), "nothing was sent")
			h.logVerifies()
		})
	}
}

// switchFunc has every tool on and calls itself each time that is asked.
type switchFunc func()

func (f switchFunc) ToolOn(context.Context, string, string) (bool, error) { f(); return true, nil }

func TestTwoPeopleCannotBothMakeARuleFromOneChange(t *testing.T) {
	h := newStanding(t)
	p := h.propose(h.request("bob", "scale"))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, name := range []string{"alice", "admin"} {
		who := h.person(name)
		wg.Go(func() {
			_, errs[i] = h.ApproveWith(context.Background(), who, p.ID, p.Version, ApproveOptions{DontAskAgain: true})
		})
	}
	wg.Wait()
	assert.True(t, (errs[0] == nil) != (errs[1] == nil), "%v", errs)
	assert.Equal(t, 1, h.executes())
	rules, err := h.StandingRules(t.Context(), h.principal("admin"))
	require.NoError(t, err)
	assert.Len(t, rules, 1)
}

func TestARunnerThatTurnsARuleDownBringsTheQuestionBack(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		return nil, nil, status.Error(codes.PermissionDenied, "refused by the serving process: the tool version is another")
	}
	assert.Equal(t, StatusRefused, h.propose(h.request("bob", "scale")).Status)
	h.hub.onExecute = nil
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
	rules, err := h.StandingRules(t.Context(), h.principal("alice"))
	require.NoError(t, err)
	assert.Empty(t, rules)
	h.logVerifies()
}

func TestADenyWinsOverEveryApproval(t *testing.T) {
	h := newStanding(t)
	rule := h.dontAsk("alice", "scale")
	waiting := h.propose(h.request("bob", "label"))
	deny, err := h.Deny(t.Context(), h.person("alice"), rule.PipelineID, "", "Deployment/payments/API")
	require.NoError(t, err)
	assert.Equal(t, "Marmot never changes anything on Deployment/payments/API.", deny.Says)

	var r *Refusal
	_, err = h.Propose(t.Context(), h.request("bob", "scale"))
	require.ErrorAs(t, err, &r)
	assert.True(t, r.Denied)
	_, err = h.approve("alice", waiting.ID)
	require.ErrorAs(t, err, &r)
	_, err = h.Propose(t.Context(), h.request("bob", "workload_status"))
	require.NoError(t, err, "reading changes nothing")
	other := h.request("bob", "scale")
	other.Params["name"] = "web"
	assert.Equal(t, StatusPending, h.propose(other).Status)

	_, err = h.Deny(t.Context(), h.person("bob"), rule.PipelineID, "", "")
	require.ErrorIs(t, err, ErrNotAllowed)
	_, err = h.Deny(t.Context(), h.person("alice"), rule.PipelineID, "scael", "")
	require.ErrorAs(t, err, &r)
	require.NoError(t, h.Withdraw(t.Context(), h.person("alice"), deny.ID))
	assert.Equal(t, StatusSucceeded, h.propose(h.request("bob", "scale")).Status)
	h.logVerifies()
}

func TestWhoSeesAndWithdrawsARule(t *testing.T) {
	h := newStanding(t)
	rule := h.dontAsk("admin", "scale")
	deny, err := h.Deny(t.Context(), h.person("admin"), rule.PipelineID, "label", "")
	require.NoError(t, err)
	seen := func(name string) int {
		rules, err := h.StandingRules(t.Context(), h.principal(name))
		require.NoError(t, err)
		return len(rules)
	}
	assert.Equal(t, []int{2, 2, 0}, []int{seen("admin"), seen("alice"), seen("bob")})
	require.ErrorIs(t, h.Withdraw(t.Context(), h.person("bob"), rule.ID), ErrNoRule)
	require.ErrorIs(t, h.Withdraw(t.Context(), h.person("alice"), deny.ID), ErrNotAllowed)
	require.ErrorIs(t, h.Withdraw(asAssistant(t.Context()), h.person("admin"), deny.ID), ErrNotSignedIn)
	require.NoError(t, h.Withdraw(t.Context(), h.person("alice"), rule.ID), "the pipeline's owner can have the question back")
	require.ErrorIs(t, h.Withdraw(t.Context(), h.person("alice"), rule.ID), ErrNoRule)
	require.NoError(t, h.Withdraw(t.Context(), h.person("admin"), deny.ID))
	assert.Zero(t, seen("admin"))
}

func TestTheDatabaseKeepsAStandingApprovalToWhatItMayBe(t *testing.T) {
	h := newStanding(t)
	p := h.propose(h.request("bob", "delete_deployment"))
	_, err := h.pool.Exec(t.Context(), `UPDATE task_action_proposals SET approval_rule = 'standing', standing_rule_id = $2 WHERE id = $1`, p.ID, uuid.NewString())
	require.ErrorContains(t, err, "task_action_proposals_standing_check")
	h.dontAsk("alice", "scale")
	_, err = h.pool.Exec(t.Context(), `UPDATE action_rules SET expires_at = expires_at + INTERVAL '1 day'`)
	require.ErrorContains(t, err, "action_rules_allow_check")
}

// Scaling to nothing stops what runs, which nobody agreed to by agreeing to other numbers.
func TestSettingANumberToNothingIsAskedAboutEachTime(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	req := h.request("bob", "scale")
	req.Params["replicas"] = float64(0)
	p := h.propose(req)
	require.Equal(t, StatusPending, p.Status)
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	assert.True(t, can[p.ID].Approve.Allowed)
	assert.ErrorIs(t, can[p.ID].DontAskAgain.Err, ErrNotInAdvance)
	assert.Contains(t, can[p.ID].DontAskAgain.Reason, "sets replicas to 0")
	_, err = h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.ErrorIs(t, err, ErrNotInAdvance)
	p, err = h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, p.Status)
	assert.Equal(t, StatusSucceeded, h.propose(h.request("bob", "scale")).Status, "the rule still stands for other numbers")

	// The number of what is restarted is a name, not an amount
	h.hub.respecify("rollout_restart", func(s *pluginsdk.ToolSpec) {
		s.Params = append([]pluginsdk.ToolParam{{Name: "task", Description: "Task", Type: pluginsdk.ParamInt, Required: true, Min: 0, Max: 9}}, s.Params...)
	})
	req = h.request("bob", "rollout_restart")
	req.Params["task"] = float64(0)
	p = h.propose(req)
	_, err = h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	req.Origin = Origin(OriginChatTurn, "00000000-0000-4000-8000-000000000001")
	assert.Equal(t, StatusSucceeded, h.propose(req).Status)
}

func TestWhatASentenceSaysAToolDoes(t *testing.T) {
	for _, tc := range []struct{ title, kind, want string }{
		{"Scale", "deployment", "scale x/y"},
		{"Restart deployment", "deployment", "restart deployment x/y"},
		{"Merge pull request", "", "merge pull request on x/y"},
		{"DAG pause", "", "DAG pause on x/y"},
		{"", "", "drop it on x/y"},
	} {
		assert.Equal(t, tc.want, doing(&servedTool{spec: pluginsdk.ToolSpec{Name: "drop_it", Title: tc.title}}, tc.kind, "x/y"))
	}
}

// readBefore is req as an agent makes it whose run read something first.
func readBefore(req Request) Request {
	req.Rule.Because, req.Rule.BecauseRead = "Used what Status on k8s returned", true
	return req
}

func TestAfterAReadAnApprovalInAdvanceCoversTheExactChangeOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		runs   bool
		change func(h *harness, req *Request)
	}{
		"the same change":    {runs: true, change: func(*harness, *Request) {}},
		"another number":     {change: func(_ *harness, req *Request) { req.Params["replicas"] = float64(5) }},
		"a rule from before": {change: func(h *harness, _ *Request) { h.exec(`UPDATE action_rules SET params = NULL`) }},
		"a reason that is more than a read": {change: func(_ *harness, req *Request) {
			req.Rule.BecauseRead = false
		}},
		"two approvals": {change: func(_ *harness, req *Request) { req.Rule.Approvals = 2 }},
		"something manages it": {change: func(h *harness, _ *Request) {
			h.exec(`UPDATE assets SET metadata = '{"managed_by": [{"manager": "flux"}]}'`)
		}},
		"the tool changed since": {change: func(h *harness, _ *Request) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Description = "x" })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			h.catalog("Deployment", "payments/api", nil, true)
			rule := h.dontAsk("alice", "scale")
			req := readBefore(h.request("bob", "scale"))
			tc.change(h, &req)
			p := h.propose(req)
			if !tc.runs {
				assert.Equal(t, StatusPending, p.Status)
				assert.Empty(t, p.StandingRuleID)
				return
			}
			require.Equal(t, StatusSucceeded, p.Status, p.Error)
			assert.Equal(t, rule.ID, p.StandingRuleID)
			lines := h.card(p).Lines(p)
			assert.Contains(t, lines, "Read before it: Used what Status on k8s returned")
			assert.Contains(t, lines, "Why nobody was asked: it is exactly the change that was approved in advance")
			applied := h.detail(p.ID, EventRuleApplied)
			assert.Equal(t, "Used what Status on k8s returned", applied["read"])
			assert.Equal(t, "It is exactly the change that was approved", applied["held_because"])
			h.logVerifies()
		})
	}
}

// Whoever approves in advance on a card of a run that read something agrees to that change and to no other, also when a later run read nothing.
func TestAnApprovalInAdvanceGivenAfterAReadIsForTheExactChange(t *testing.T) {
	h := newStanding(t)
	first := h.propose(readBefore(h.request("bob", "scale")))
	require.Equal(t, StatusPending, first.Status)
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), first.ID)
	require.NoError(t, err)
	require.True(t, can[first.ID].DontAskAgain.Allowed)
	says := "Until " + h.clock.Add(standingFor).Format("2 January") + ", Marmot may scale payments/api for any person or agent without asking, but only this exact change."
	assert.Equal(t, says, can[first.ID].Says)
	_, err = h.ApproveWith(t.Context(), h.person("alice"), first.ID, first.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)

	assert.Equal(t, StatusSucceeded, h.propose(readBefore(h.request("bob", "scale"))).Status)
	assert.Equal(t, StatusSucceeded, h.propose(h.request("bob", "scale")).Status)
	other := h.request("bob", "scale")
	other.Params["replicas"] = float64(5)
	assert.Equal(t, StatusPending, h.propose(other).Status, "it was not what alice agreed to")
	h.logVerifies()
}

// The comparison is made again when the change is sent.
func TestTheExactChangeIsComparedAgainWhenItIsSent(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	p := h.propose(readBefore(h.request("bob", "scale")))
	require.Equal(t, StatusSucceeded, p.Status, p.Error)
	sa, err := h.lookup(t.Context(), p.Source, p.Action)
	require.NoError(t, err)
	_, err = h.signedInAdvance(t.Context(), p, sa)
	require.NoError(t, err)
	h.exec(`UPDATE action_rules SET params = '{"namespace": "payments", "name": "api", "replicas": 5}'`)
	_, err = h.signedInAdvance(t.Context(), p, sa)
	require.Error(t, err)
}

// The card of a change that waits because its approval was just used says so, and the plan it is approved by is the one it shows.
func TestAChangeThatWaitsBecauseItsApprovalRestsSaysSo(t *testing.T) {
	h := newStanding(t)
	h.exactly(readBefore(h.request("bob", "scale")))
	first := h.propose(readBefore(h.request("bob", "scale")))
	require.Equal(t, StatusSucceeded, first.Status)
	at := h.clock.UTC().Format("15:04")
	h.clock = h.clock.Add(24 * time.Minute)
	p := h.propose(readBefore(h.request("bob", "scale")))
	require.Equal(t, StatusPending, p.Status)
	assert.Equal(t, "It was approved in advance, and that approval was already used at "+at+" UTC, less than 25 minutes before. Check whether it helped. "+first.ApprovalReason, p.ApprovalReason)
	assert.True(t, p.ApprovalReasonRead)
	p, err := h.Approve(t.Context(), h.person("alice"), p.ID, "")
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, p.Status, p.Error)
	h.logVerifies()
}

// Requests that come at once are not all let through before the first is seen to have run.
func TestAnApprovalAfterAReadIsUsedOnceByManyAtOnce(t *testing.T) {
	h := newStanding(t)
	h.exactly(readBefore(h.request("bob", "scale")))
	before := h.executes()
	var wg sync.WaitGroup
	for range 12 {
		req := readBefore(h.request("bob", "scale"))
		wg.Go(func() {
			_, err := h.Propose(context.Background(), req)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.Equal(t, 1, h.executes()-before)
}

// A plugin that gives no state after the change is held to what its plan says instead.
func TestTheSameParametersForAnotherChangeAskWithoutAStateToo(t *testing.T) {
	h, running := newRollback(t)
	plan := h.hub.plan
	h.hub.plan = func(p *pluginsdk.ToolPlan) { plan(p); p.After = nil }
	h.exactly(readBefore(h.request("bob", "rollout_undo")))
	require.Equal(t, "app:v1", running())
	assert.Equal(t, StatusPending, h.propose(readBefore(h.request("bob", "rollout_undo"))).Status)
	assert.Equal(t, "app:v1", running())
}

func TestTheEndOfAChangeNamesWhatItTakesAway(t *testing.T) {
	end := func(before, after string, warnings ...string) string {
		out, err := endOf(&Proposal{Plan: &Plan{Before: json.RawMessage(before), After: json.RawMessage(after), Warnings: warnings}})
		require.NoError(t, err)
		return string(out)
	}
	changed := end(`{"image":"v2"}`, `{"image":"v1"}`)
	assert.JSONEq(t, `{"image":"v1"}`, changed)
	assert.Equal(t, changed, end(`{"image":"v3"}`, `{"image":"v1"}`), "from another state to the same one")
	seen := map[string]string{}
	for _, before := range []string{`{}`, `{"a":{"b":1}}`, `{"a":{"c":1}}`, `{"a.b":1}`, `{"a":{"b":{"c":1}}}`, `{"a":[1]}`, `{"a":[1,2]}`, `{"a":null}`} {
		got := end(before, `{}`)
		assert.Empty(t, seen[got], "%s and %s look the same", before, seen[got])
		seen[got] = before
	}
	assert.Equal(t, end(`{"a":1}`, `{}`), end(`{"a":2}`, `{}`), "gone is gone, whatever it was")
	assert.Empty(t, end(`{}`, `{}`, "The state before the change is too large to show."))
}
