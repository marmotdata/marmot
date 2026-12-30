package actions

import (
	"context"
	"fmt"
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

// Attacks by somebody who did not build this that did not work when they were written.

func (h *harness) left() (rules, approvals int) {
	h.t.Helper()
	require.NoError(h.t, h.pool.QueryRow(h.t.Context(), `SELECT (SELECT COUNT(*) FROM action_rules), (SELECT COUNT(*) FROM task_action_approvals)`).Scan(&rules, &approvals))
	return rules, approvals
}

// Each is tried before the change is asked for and again between its start and its sending.
func TestTesterARuleEndsWithWhatItRestedOn(t *testing.T) {
	for name, change := range map[string]func(h *harness){
		"tool:approve taken from the role": func(h *harness) {
			h.exec(`DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE resource_type = 'tool' AND action = 'approve')`)
		},
		"tool:use taken from the role": func(h *harness) {
			h.exec(`DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE resource_type = 'tool' AND action = 'use') AND role_id = (SELECT id FROM roles WHERE name = 'user')`)
			h.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'admin'`, h.users["bob"].ID)
		},
		"left the owning team": func(h *harness) { h.exec(`DELETE FROM team_members`) },
		"deactivated":          func(h *harness) { h.deactivate("alice") },
		"deleted, and somebody new has the name": func(h *harness) {
			h.exec(`DELETE FROM users WHERE username = 'alice'`)
			h.addUser("alice", "user")
			h.exec(`UPDATE ingestion_schedules SET owner_team_id = NULL, owner_user_id = $1`, h.users["alice"].ID)
		},
		"the pipeline is another of the same name": func(h *harness) {
			h.exec(`DELETE FROM ingestion_schedules`)
			h.exec(`INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, owner_user_id) VALUES ($1, 'kubernetes', '', $2)`, pipeline, h.users["alice"].ID)
		},
		"the tool is undone by another": func(h *harness) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Inverse = "label" })
		},
		"the tool cannot be undone": func(h *harness) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Reversibility, s.Inverse = pluginsdk.ReversibilityIrreversible, "" })
		},
		"the tool costs less": func(h *harness) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Risk = pluginsdk.RiskBounded })
		},
		"the policy wants two": func(h *harness) {
			h.hub.policy("scale", func(t *pluginserve.ToolSummary) { t.Approvals = 2 })
		},
	} {
		setUp := func(t *testing.T) *harness {
			h := newStanding(t)
			h.exec(`INSERT INTO teams (id, name, created_by) VALUES ('7e57e570-0000-4000-8000-000000000001', 'platform', $1)`, h.users["admin"].ID)
			h.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ('7e57e570-0000-4000-8000-000000000001', $1, 'member', 'manual')`, h.users["alice"].ID)
			h.exec(`UPDATE ingestion_schedules SET owner_user_id = NULL, owner_team_id = '7e57e570-0000-4000-8000-000000000001'`)
			h.catalog("Deployment", "payments/api", nil, true)
			h.dontAsk("alice", "scale")
			require.Equal(t, StatusSucceeded, h.propose(h.request("bob", "scale")).Status, "it holds at first")
			return h
		}
		t.Run(name+", before it is asked for", func(t *testing.T) {
			h := setUp(t)
			before := h.executes()
			change(h)
			out, err := h.Propose(t.Context(), h.request("bob", "scale"))
			if err == nil {
				assert.NotEqual(t, StatusSucceeded, out.Proposal.Status)
				assert.NotEqual(t, RuleStanding, out.Proposal.ApprovalRule)
			}
			assert.Equal(t, before, h.executes())
			h.logVerifies()
		})
		t.Run(name+", before it is sent", func(t *testing.T) {
			h := setUp(t)
			before, seen := h.executes(), 0
			s := h.server(h.hub)
			s.deps.Switches = switchFunc(func() {
				if seen++; seen == 2 {
					change(h)
				}
			})
			out, err := s.Propose(t.Context(), h.request("bob", "scale"))
			if err == nil {
				assert.NotEqual(t, StatusSucceeded, out.Proposal.Status)
			}
			assert.Equal(t, 2, seen, "the change came at the moment it was meant to")
			assert.Equal(t, before, h.executes())
			h.logVerifies()
		})
	}
}

func TestTesterARuleRunsOutBetweenItsStartAndItsSending(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	h.clock = h.clock.Add(standingFor - time.Second)
	before, seen := h.executes(), 0
	s := h.server(h.hub)
	s.deps.Switches = switchFunc(func() {
		if seen++; seen == 2 {
			h.clock = h.clock.Add(time.Second)
		}
	})
	out, err := s.Propose(t.Context(), h.request("bob", "scale"))
	require.NoError(t, err)
	assert.Equal(t, StatusRefused, out.Proposal.Status)
	assert.Equal(t, before, h.executes())
	h.logVerifies()
}

func TestTesterATargetThatIsOnlyCloseIsAskedAbout(t *testing.T) {
	for _, target := range []string{"deployment/payments/API", "Deployment/payments/api", "deployment/payments/api ", " deployment/payments/api", "deployment/payments//api", "deployment/payments/\u0430pi", "deployment/payments/api\u00a0", "deployment/payments/api\u2060", "deployment/payments/api\n", "deployment/payments/api2", "deployment/payments/ap"} {
		t.Run(fmt.Sprintf("%q", target), func(t *testing.T) {
			h := newStanding(t)
			h.dontAsk("alice", "scale")
			h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target = target }
			assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
		})
	}
}

func TestTesterAPipelineServedFromOutsideAndHandedOnIsAskedAbout(t *testing.T) {
	h := newStanding(t)
	h.exec(`UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = $1`, h.users["bob"].ID)
	h.dontAsk("alice", "scale")
	require.Equal(t, StatusSucceeded, h.propose(h.request("bob", "scale")).Status)
	h.exec(`UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = $1`, h.users["carol"].ID)
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
	h.exec(`UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL`)
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status, "and so is one Marmot serves itself now")
}

// Whatever Can says, doing it has to end the same way, and what is refused leaves nothing.
func TestTesterCanAndTheServiceAgree(t *testing.T) {
	setUps := map[string]func(h *harness){
		"as it is": nil,
		"managed": func(h *harness) {
			h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "flux"}}}, true)
		},
		"runner takes none": func(h *harness) { h.hub.served.Policy.Standing = false },
		"runner is away":    func(h *harness) { h.hub.offline = true },
		"policy wants two":  func(h *harness) { h.hub.policy("scale", func(t *pluginserve.ToolSummary) { t.Approvals = 2 }) },
		"served from outside": func(h *harness) {
			h.exec(`UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = $1`, h.users["bob"].ID)
		},
	}
	for name, setUp := range setUps {
		for _, tool := range []string{"label", "scale", "rollout_restart", "delete_deployment"} {
			t.Run(name+", "+tool, func(t *testing.T) {
				h := newStanding(t)
				if setUp != nil && name != "runner is away" {
					setUp(h)
				}
				for _, who := range []string{"alice", "bob", "admin"} {
					for _, ago := range []time.Duration{time.Minute, 5 * time.Hour} {
						p := h.propose(h.request("bob", tool))
						if name == "runner is away" {
							setUp(h)
						}
						in := h.signIn(who, ago)
						can, err := h.Can(t.Context(), in, p.ID)
						require.NoError(t, err)
						o := can[p.ID].DontAskAgain
						person, err := h.SignedIn(t.Context(), in)
						require.NoError(t, err)
						rules, approvals := h.left()
						_, err = h.ApproveWith(t.Context(), person, p.ID, p.Version, ApproveOptions{DontAskAgain: true})
						if o.Allowed && len(o.Needs) == 0 {
							assert.NoError(t, err, "%s after %s", who, ago)
						} else {
							assert.Error(t, err, "%s after %s", who, ago)
							r, a := h.left()
							assert.Equal(t, []int{rules, approvals}, []int{r, a}, "a refusal leaves nothing")
							assert.Equal(t, StatusPending, h.reload(p.ID).Status)
						}
						h.hub.offline = false
						// So that the next one asks again
						h.exec(`UPDATE action_rules SET revoked_at = NOW() WHERE revoked_at IS NULL`)
					}
				}
				h.logVerifies()
			})
		}
	}
}

func TestTesterWhoCannotMakeARule(t *testing.T) {
	h := newStanding(t)
	p := h.propose(h.request("bob", "scale"))
	try := func(ctx context.Context, who Person) error {
		_, err := h.ApproveWith(ctx, who, p.ID, p.Version, ApproveOptions{DontAskAgain: true})
		return err
	}
	require.ErrorIs(t, try(t.Context(), Person{}), ErrNotSignedIn)
	require.ErrorIs(t, try(asAssistant(t.Context()), h.person("alice")), ErrNotSignedIn)
	require.Error(t, try(t.Context(), h.person("bob")), "he asked for it and may not approve it")
	key := h.signIn("alice", time.Minute)
	key.Credential.Type = "api_key"
	_, err := h.SignedIn(t.Context(), key)
	require.ErrorIs(t, err, ErrNotSignedIn)

	chat, err := h.ChatPerson(t.Context(), h.users["alice"].ID, "slack")
	require.NoError(t, err)
	require.ErrorIs(t, try(t.Context(), chat.Directly()), ErrDecideInMarmot, "chat may not approve here")
	h.deps.ChatApprovals = func(context.Context) (bool, error) { return true, nil }
	require.ErrorIs(t, try(t.Context(), chat), ErrDecideInMarmot, "nor where others read")
	restart := h.propose(h.request("bob", "rollout_restart"))
	_, err = h.ApproveWith(t.Context(), chat.Directly(), restart.ID, restart.Version, ApproveOptions{DontAskAgain: true})
	require.ErrorIs(t, err, ErrDecideInMarmot, "nor what needs a recent sign-in")
	can, err := h.CanAs(t.Context(), chat.Directly(), restart.ID)
	require.NoError(t, err)
	assert.False(t, can[restart.ID].DontAskAgain.Allowed)
	_, err = h.Deny(t.Context(), chat.Directly(), p.PipelineID, "", "")
	require.ErrorIs(t, err, ErrDecideInMarmot)
	rules, approvals := h.left()
	assert.Equal(t, []int{0, 0}, []int{rules, approvals})
	h.logVerifies()
}

// Carol may approve only what names her, so what she says of the next one counts only when it names her too.
func TestTesterSomebodyNamedForOneChangeSaysNothingOfOthers(t *testing.T) {
	h := newStanding(t)
	named := func() Request {
		req := h.request("bob", "scale")
		req.Origin = Origin(OriginTaskRun, uuid.NewString())
		req.Rule.Approvers = []ApproverRef{{Type: ApproverUser, ID: h.users["carol"].ID}}
		return req
	}
	p := h.propose(named())
	_, err := h.ApproveWith(t.Context(), h.person("carol"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status, "one that does not name her")
	assert.Equal(t, StatusSucceeded, h.propose(named()).Status)
	h.guard.approvers = func(Queryer, *Proposal) ([]ApproverRef, error) { return nil, nil }
	assert.Equal(t, StatusPending, h.propose(named()).Status, "one whose agent no longer names her")
}

// Rules are withdrawn while two servers keep asking: nothing asked for afterwards runs, and the log holds.
func TestTesterWithdrawalAgainstTwoServers(t *testing.T) {
	h := newStanding(t)
	servers := []*Service{h.Service, h.server(h.hub)}
	for range 8 {
		rule := h.dontAsk("alice", "scale")
		who := h.person("alice")
		var wg sync.WaitGroup
		reqs := []Request{h.request("bob", "scale"), h.request("bob", "scale"), h.request("carol", "scale"), h.request("carol", "scale")}
		for i, req := range reqs {
			wg.Go(func() {
				_, err := servers[i%2].Propose(context.Background(), req)
				assert.NoError(t, err)
			})
		}
		wg.Go(func() { assert.NoError(t, servers[1].Withdraw(context.Background(), who, rule.ID)) })
		wg.Wait()
		after := h.executes()
		assert.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
		assert.Equal(t, after, h.executes())
	}
	var stuck int
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM task_action_proposals WHERE status = 'executing'`).Scan(&stuck))
	assert.Zero(t, stuck)
	h.logVerifies()
}

func TestTesterAStaleChangeThatRanInAdvanceIsAskedAboutWhenPlannedAgain(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		return nil, verified("it moved"), status.Error(codes.FailedPrecondition, "it moved")
	}
	p := h.propose(h.request("bob", "scale"))
	h.hub.onExecute = nil
	require.Equal(t, StatusStale, p.Status)
	again, err := h.Replan(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusPending, again.Status)
	assert.Empty(t, again.StandingRuleID)
	assert.Empty(t, again.Approvals)
}

func TestTesterAWaitingChangeFromBeforeCanStillBeApproved(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	h.exec(`UPDATE task_action_proposals SET path = DEFAULT, path_evidence = DEFAULT, target_mrn = DEFAULT, for_target = DEFAULT WHERE id = $1`, p.ID)
	done, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, done.Status)
	assert.Empty(t, h.card(done).How)
}

// A change said to be for another asset neither makes a rule nor runs on one.
func TestTesterARuleMadeForARepositoryKeepsToItsTool(t *testing.T) {
	h := newStanding(t)
	api := h.catalog("Deployment", "payments/api", map[string]any{"managed_by": []any{map[string]any{"manager": "flux", "source": "https://github.com/acme/deploy"}}}, false)
	h.catalog("Repository", "acme/deploy", map[string]any{"url": "https://github.com/acme/deploy"}, true)
	h.pullRequests("acme/deploy")
	req := h.request("bob", "scale")
	req.ForTarget = api
	p := h.propose(req)
	require.Equal(t, PathSource, p.Path)
	_, err := h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.ErrorIs(t, err, ErrNotInAdvance)

	h.dontAsk("alice", "scale")
	assert.Equal(t, StatusSucceeded, h.propose(h.request("bob", "scale")).Status, "it says nothing of another asset")
	assert.Equal(t, StatusPending, h.propose(req).Status)
	assert.Equal(t, StatusPending, h.propose(h.request("bob", "label")).Status)
}

func TestTesterNeverChangingAnythingStillLetsReadsThrough(t *testing.T) {
	h := newStanding(t)
	var id string
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT id::text FROM ingestion_schedules`).Scan(&id))
	rule, err := h.Deny(t.Context(), h.person("alice"), id, "", "")
	require.NoError(t, err)
	require.Equal(t, "Marmot never changes anything through k8s.", rule.Says)
	_, err = h.Propose(t.Context(), h.request("bob", "workload_status"))
	require.NoError(t, err, "a read changes nothing")
}

// Recorded, not judged: a rule sleeps while its person may not approve, and wakes when they may again.
func TestTesterARuleComesBackWithItsPerson(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	h.deactivate("alice")
	require.Equal(t, StatusPending, h.propose(h.request("bob", "scale")).Status)
	require.Len(t, h.rulesOf("admin"), 1)
	t.Logf("while she is deactivated the list says: %s", h.rulesOf("admin")[0].Says)
	h.exec(`UPDATE users SET active = true WHERE username = 'alice'`)
	t.Logf("once she is active again: %s", h.propose(h.request("bob", "scale")).Status)
}
