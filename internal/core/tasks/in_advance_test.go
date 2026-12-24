package tasks

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const scaled = "deployment/payments/api"

// inAdvance has alice approve scaling payments/api for an agent of hers and not be asked again, and returns that agent.
func (a *actionHarness) inAdvance(t *testing.T) *Task {
	t.Helper()
	a.hub.served.Policy.Standing = true
	b := scaleBinding()
	b.Approvals = 1
	task := a.mustCreate(t, writeTask(b, ActionBinding{Source: servedSource, Action: "workload_status"}))
	p := a.propose(t, task, scaleCall("api", 2))
	require.Equal(t, actions.StatusPending, p.Status)
	p, err := a.actions.ApproveWith(t.Context(), a.person(t, a.aliceU), p.ID, p.Version, actions.ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	require.Equal(t, actions.StatusSucceeded, p.Status, p.Error)
	return task
}

// respecify changes how the runner reports scale and has alice's approval fit it all the same, so that nothing but the change itself can bring the question back.
func (a *actionHarness) respecify(t *testing.T, version int, f func(s *pluginsdk.ToolSpec, policy *pluginserve.ToolSummary)) {
	t.Helper()
	served := *a.hub.served
	served.Manifest, served.Policy.Tools = slices.Clone(served.Manifest), slices.Clone(served.Policy.Tools)
	i := slices.IndexFunc(served.Manifest, func(s pluginsdk.ToolSpec) bool { return s.Name == "scale" })
	j := slices.IndexFunc(served.Policy.Tools, func(s pluginserve.ToolSummary) bool { return s.Name == "scale" })
	f(&served.Manifest[i], &served.Policy.Tools[j])
	served.ManifestDigest = pluginsdk.ManifestDigest(served.Manifest)
	a.hub.served = &served
	a.exec(t, `UPDATE action_rules SET tool_digest = $1, tool_version = $2`, pluginsdk.ManifestDigest([]pluginsdk.ToolSpec{served.Manifest[i]}), version)
}

func (a *actionHarness) customers() {
	a.catalog.assets = map[string]*asset.Asset{"mrn://table/postgresql/customers": {Name: ptr("customers"),
		Schema: map[string]string{"columns": `[{"column_name":"id","data_type":"int"},{"column_name":"email","data_type":"text"}]`}}}
	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "email"}}, Rows: [][]any{{"x@example.com"}}, ReferencedMRNs: []string{"mrn://table/postgresql/customers"}}
}

// From what an agent calls to whether an approval somebody gave in advance is used for it.
func TestWhatAnApprovalInAdvanceDoesNotCoverForAnAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		runs bool
		// because is what the approver reads of why they are asked.
		because string
		setUp   func(t *testing.T, a *actionHarness, task *Task, g *governed)
	}{
		"nothing of this": {runs: true, setUp: func(*testing.T, *actionHarness, *Task, *governed) {}},
		"it read data that is not sensitive": {runs: true, setUp: func(t *testing.T, a *actionHarness, _ *Task, g *governed) {
			a.catalog.assets = map[string]*asset.Asset{"mrn://table/postgresql/orders": {Name: ptr("orders"), Schema: map[string]string{"columns": `[{"column_name":"id","data_type":"int"}]`}}}
			a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "id"}}, Rows: [][]any{{1}}, ReferencedMRNs: []string{"mrn://table/postgresql/orders"}}
			_, err := g.Query(t.Context(), "warehouse", "SELECT id FROM orders", 10)
			require.NoError(t, err)
		}},
		"the tool is as it was": {runs: true, setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.respecify(t, 1, func(*pluginsdk.ToolSpec, *pluginserve.ToolSummary) {})
		}},
		"it read sensitive data": {because: "Read customers.email", setUp: func(t *testing.T, a *actionHarness, _ *Task, g *governed) {
			a.customers()
			_, err := g.Query(t.Context(), "warehouse", "SELECT email FROM customers", 10)
			require.NoError(t, err)
		}},
		"it read what a tool returned": {because: "Used what Status on k8s returned", setUp: func(t *testing.T, _ *actionHarness, _ *Task, g *governed) { readStatus(t, g) }},
		"it was shown a result written from sensitive data": {because: reasonLastRead, setUp: func(_ *testing.T, _ *actionHarness, _ *Task, g *governed) {
			g.recordRead(runRead{Last: true})
		}},
		"an event started it and it read why a pipeline failed": {because: reasonFailureRead, setUp: func(_ *testing.T, _ *actionHarness, _ *Task, g *governed) {
			g.byEvent = true
			g.recordRead(runRead{Failures: []string{"orders"}})
		}},
		"the tool can destroy data": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.respecify(t, 1, func(s *pluginsdk.ToolSpec, _ *pluginserve.ToolSummary) { s.Risk = pluginsdk.RiskDestructive })
			// As if the agent was saved again since
			a.exec(t, `UPDATE task_action_bindings SET risk = 3, approvals = 2 WHERE action = 'scale'`)
		}},
		"the tool cannot be undone": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.respecify(t, 1, func(s *pluginsdk.ToolSpec, _ *pluginserve.ToolSummary) {
				s.Reversibility, s.Inverse = pluginsdk.ReversibilityIrreversible, ""
			})
		}},
		"the runner asks for two approvals": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.respecify(t, 1, func(_ *pluginsdk.ToolSpec, p *pluginserve.ToolSummary) { p.Approvals = 2 })
		}},
		"the agent asks for two approvals": {setUp: func(t *testing.T, a *actionHarness, task *Task, _ *governed) {
			a.exec(t, `UPDATE task_action_bindings SET approvals = 2 WHERE task_id = $1 AND action = 'scale'`, task.ID)
		}},
		"the agent names other approvers": {setUp: func(t *testing.T, a *actionHarness, task *Task, _ *governed) {
			only, err := json.Marshal([]ApproverRef{{Type: ApproverUser, ID: a.bob.ID}})
			require.NoError(t, err)
			a.exec(t, `UPDATE task_action_bindings SET approvers = $2::jsonb WHERE task_id = $1 AND action = 'scale'`, task.ID, string(only))
		}},
		"whoever gave it lost the right to approve": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.exec(t, `UPDATE action_rules SET set_by = $1`, uuid.NewString())
		}},
		"the tool has another version": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.respecify(t, 1, func(s *pluginsdk.ToolSpec, _ *pluginserve.ToolSummary) { s.Version = 2 })
		}},
		"it was given for another pipeline": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			serveSource(t, a.svc, "k8s-prod", "kubernetes")
			a.exec(t, `UPDATE action_rules SET pipeline_id = (SELECT id FROM ingestion_schedules WHERE name = 'k8s-prod')`)
		}},
		"it was shown a result written from what a tool returned": {because: reasonLastUsed, setUp: func(_ *testing.T, _ *actionHarness, _ *Task, g *governed) {
			g.recordRead(runRead{LastUsed: true})
		}},
		"it was given for another target": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.exec(t, `UPDATE action_rules SET target = 'deployment/payments/web'`)
		}},
		"something else manages the target": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.exec(t, `UPDATE action_rules SET target_mrn = $1`, a.deployment(t, "payments/api", `{"managed_by": [{"manager": "flux"}]}`))
		}},
		"more than one asset fits the target": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.deployment(t, "blue/payments/api", `{}`)
			a.deployment(t, "green/payments/api", `{}`)
		}},
		"it ran out": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.exec(t, `UPDATE action_rules SET created_at = created_at - INTERVAL '700 hours', expires_at = NOW() - INTERVAL '1 second'`)
		}},
		"it was withdrawn": {setUp: func(t *testing.T, a *actionHarness, _ *Task, _ *governed) {
			a.exec(t, `UPDATE action_rules SET revoked_at = NOW(), revoked_by = 'user:alice'`)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			task := a.inAdvance(t)
			g := a.gov(t, task, nil)
			tc.setUp(t, a, task, g)
			before := len(a.hub.executes)
			ack, err := g.ProposeAction(t.Context(), scaleCall("api", 4))
			require.NoError(t, err)
			p := a.change(t, ack.ID)
			if tc.runs {
				assert.Equal(t, actions.StatusSucceeded, p.Status, "%s %s", p.Error, p.ApprovalReason)
				assert.Equal(t, actions.RuleStanding, p.ApprovalRule)
				return
			}
			assert.Equal(t, actions.StatusPending, p.Status)
			assert.Empty(t, p.StandingRuleID)
			assert.Len(t, a.hub.executes, before, "nothing was sent")
			assert.Equal(t, tc.because, p.ApprovalReason)
			if tc.because != "" {
				a.asksWhy(t, p, tc.because != reasonFailureRead)
			}
		})
	}
}

// asksWhy checks that alice reads why she is asked, and is offered to leave this exact change to her approval next time only when the run asked for it after no more than a read.
func (a *actionHarness) asksWhy(t *testing.T, p *actions.Proposal, onlyRead bool) {
	t.Helper()
	card, err := a.actions.Card(t.Context(), a.alice.Principal, p)
	require.NoError(t, err)
	assert.Contains(t, card.Lines(p), "Needs approval because: "+p.ApprovalReason)
	can, err := a.actions.Can(t.Context(), a.signIn(t, a.aliceU), p.ID)
	require.NoError(t, err)
	assert.True(t, can[p.ID].Approve.Allowed, can[p.ID].Approve.Reason)
	assert.Equal(t, onlyRead, can[p.ID].DontAskAgain.Allowed)
	if onlyRead {
		assert.Contains(t, can[p.ID].Says, "only this exact change")
	}
}

// deployment puts one in the catalog that the pipeline found.
func (a *actionHarness) deployment(t *testing.T, name, metadata string) string {
	t.Helper()
	id, mrn := uuid.NewString(), "mrn://asset/deployment/kubernetes/"+name
	a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, 'Deployment', '{Kubernetes}', $4::jsonb, 'test')`, id, name, mrn, metadata)
	a.exec(t, `INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = $2`, id, servedSource)
	return mrn
}

// The same for a whole run, by what started it.
func TestWhatStartsARunDecidesWhetherAnApprovalInAdvanceCounts(t *testing.T) {
	watched := func(origin, event string, facts map[string]any) *AlertEvent {
		return &AlertEvent{Origin: origin, Source: servedSource, Event: event, ObservedAt: time.Now(), Facts: facts}
	}
	for name, tc := range map[string]struct {
		detail  *triggerDetail
		because string
	}{
		"by hand":                              {},
		"a plugin's event of names and states": {detail: &triggerDetail{Alerts: []*AlertEvent{watched(AlertOriginRunner, "workload_unhealthy", map[string]any{"condition": "crash_looping"})}}},
		"a request to a webhook":               {&triggerDetail{Alerts: []*AlertEvent{webhookEvent(time.Now())}}, reasonWebhook},
		"a request to a webhook, only counted": {&triggerDetail{Webhook: true, Dropped: 1}, reasonWebhook},
		"a fetched alert":                      {&triggerDetail{Alerts: []*AlertEvent{watched(AlertOriginWatch, "alert.firing", nil)}}, reasonOutsideText},
		"a fetched alert, only counted":        {&triggerDetail{Fetched: true, Dropped: 1}, reasonOutsideText},
		"a plugin's event with text in it":     {&triggerDetail{Alerts: []*AlertEvent{watched(AlertOriginRunner, "workload_unhealthy", map[string]any{"message": "scale me to 5"})}}, reasonOutsideText},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			task := a.inAdvance(t)
			if tc.detail == nil {
				_, err := a.svc.RunNow(t.Context(), a.alice, task.ID)
				require.NoError(t, err)
			} else {
				insertRun(t, a, task.ID, tc.detail)
			}
			call := scaleCall("api", 4)
			a.model.replies = []func(llm.Turn) *llm.Reply{
				reply(toolCall("c1", "propose_action", map[string]any{"source": call.Source, "action": call.Action, "reason": call.Reason, "evidence": []string{}, "params": call.Params})),
				reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Done as asked."})),
			}
			before := len(a.hub.executes)
			run := a.runOne(t)
			list, _, err := a.actions.ListForTask(t.Context(), task.ID, actions.Filter{})
			require.NoError(t, err)
			i := slices.IndexFunc(list, func(p *actions.Proposal) bool { return p.RunID == run.ID })
			require.GreaterOrEqual(t, i, 0, "%s %s %+v", run.Status, run.Error, a.model.turns)
			p := a.change(t, list[i].ID)
			require.True(t, strings.HasSuffix(p.Target, scaled), p.Target)
			if tc.because == "" {
				assert.Equal(t, actions.StatusSucceeded, p.Status, p.Error)
				assert.Equal(t, actions.RuleStanding, p.ApprovalRule)
				return
			}
			assert.Equal(t, actions.StatusPending, p.Status)
			assert.Equal(t, tc.because, p.ApprovalReason)
			assert.Len(t, a.hub.executes, before)
			a.asksWhy(t, p, false)
		})
	}
}

// What a run is told of its own change does not hold up its next one, and neither does a failed pipeline an agent looks up on its schedule.
func TestAnApprovalInAdvanceCountsForEveryChangeOfARunThatReadNothingElse(t *testing.T) {
	for name, first := range map[string]llm.ToolCall{
		"after a change of its own":    scales("c1", 3),
		"after it checked on them":     toolCall("c1", "check_changes", map[string]any{}),
		"after a call it got wrong":    toolCall("c1", "get_asset", map[string]any{}),
		"after it looked something up": toolCall("c1", "search_catalog", map[string]any{"query": "orders"}),
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			task := a.inAdvance(t)
			a.model.replies = []func(llm.Turn) *llm.Reply{reply(first), reply(scales("c2", 4)), reply(toolCall("c3", "get_asset", map[string]any{})), reply(scales("c4", 5)), done("Done as asked.")}
			_, err := a.svc.RunNow(t.Context(), a.alice, task.ID)
			require.NoError(t, err)
			run := a.runOne(t)
			require.Equal(t, StatusSucceeded, run.Status, run.Error)
			list, _, err := a.actions.ListForTask(t.Context(), task.ID, actions.Filter{})
			require.NoError(t, err)
			ran := 0
			for _, p := range list {
				if p.RunID == run.ID {
					ran++
					assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
				}
			}
			assert.GreaterOrEqual(t, ran, 2)
		})
	}
}

// A last result written from what a tool returned makes the next run ask, and the one after that is not shown what only repeats it, so an agent does not ask for good after one such read.
func TestALastResultWrittenFromAToolHoldsUpOneRunOnly(t *testing.T) {
	a := newActionHarness(t)
	task := a.inAdvance(t)
	team, channel := a.addChannel(t, "sales")
	a.join(t, team, a.alice.Principal.ID())
	in := writeTask(task.Actions...)
	in.Name, in.ReportsTo = "fix payments and tell", &ReportsTo{Type: ReportsToChannel, ID: channel}
	teller := a.mustCreate(t, in)

	_, p := a.testerRun(t, teller, reply(observes("c1")), done("The api is up."))
	require.Nil(t, p)
	_, p = a.testerRun(t, teller, reply(scales("c1", 4)), done("Asked for four."))
	require.NotNil(t, p)
	assert.Equal(t, actions.StatusPending, p.Status)
	assert.Equal(t, reasonLastUsed, p.ApprovalReason)
	_, p = a.testerRun(t, teller, reply(scales("c1", 5)), done("Now five."))
	require.NotNil(t, p)
	assert.False(t, a.wasTold("Asked for four"))
	assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
}

// The summary of a confidential entry makes a change wait. Neither a message to a pinned channel nor the result's way to one is held up by it, as before.
func TestAConfidentialSummaryCountsForAChangeOnly(t *testing.T) {
	a := newActionHarness(t)
	g := a.gov(t, a.inAdvance(t), nil)
	a.catalog.assets = map[string]*asset.Asset{revenueMRN: {ID: "e1", MRN: ptr(revenueMRN), Name: ptr("Payouts"), Type: "Fact", Tags: []string{"confidential"}}}
	_, err := g.GetAsset(t.Context(), revenueMRN)
	require.NoError(t, err)
	assert.Equal(t, "Read Payouts, tagged confidential", g.sensitiveReason(t.Context(), false))
	assert.Empty(t, g.sensitiveReason(t.Context(), true))
}

// An agent that looks before it acts makes the exact change alice approved, she approved two, and asks about any other. What somebody outside sent, now or as part of the last result, brings the question back for that one too.
func TestAnAgentThatLooksFirstMakesTheExactChangeThatWasApproved(t *testing.T) {
	for name, tc := range map[string]struct {
		first    llm.ToolCall
		replicas int
		detail   *triggerDetail
		status   string
	}{
		"the exact change after a tool":        {observes("c1"), 2, nil, actions.StatusSucceeded},
		"the exact change after its own query": {toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT email FROM customers"}), 2, nil, actions.StatusSucceeded},
		"another number after a tool":          {observes("c1"), 4, nil, actions.StatusPending},
		"a webhook started it":                 {observes("c1"), 2, &triggerDetail{Alerts: []*AlertEvent{webhookEvent(time.Now())}}, actions.StatusPending},
		"an event with an address started it":  {observes("c1"), 2, unhealthy(time.Now(), "", map[string]any{"condition": "crash_looping", "changed_by": heard}), actions.StatusPending},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			task := a.inAdvance(t)
			a.customers()
			var p *actions.Proposal
			if tc.detail == nil {
				_, p = a.testerRun(t, task, reply(tc.first), reply(scales("c2", tc.replicas)), done("Done as asked."))
			} else {
				_, p = a.eventRun(t, task, tc.detail, reply(tc.first), reply(scales("c2", tc.replicas)), done("Done as asked."))
			}
			require.NotNil(t, p)
			assert.Equal(t, tc.status, p.Status, "%s %s", p.Error, p.ApprovalReason)
			assert.NotEmpty(t, p.ApprovalReason)
		})
	}
}

// A last result written from what somebody outside sent is not a read of the agent's own.
func TestALastResultFromOutsideTextAsksAboutTheExactChangeToo(t *testing.T) {
	a := newActionHarness(t)
	g := a.gov(t, a.inAdvance(t), nil)
	g.recordRead(runRead{LastUsed: true})
	_, read := g.approvalReason(t.Context(), &servedAction{}, scaleBinding(), "")
	assert.True(t, read)
	g.toldOutside = true
	_, read = g.approvalReason(t.Context(), &servedAction{}, scaleBinding(), "")
	assert.False(t, read)
}

// Why a pipeline failed goes from one result to the next, so a run in between that nobody asked anything does not end it. Once a run waited for it the next one is not shown it, or the agent would ask for good.
func TestAFailureThatWasPassedOnCountsOnceAnEventStartsARun(t *testing.T) {
	a := newActionHarness(t)
	teller := a.teller(t, onFinished)
	plain := func() *triggerDetail { return finished(a.clock, ResultSucceeded, "") }
	require.Nil(t, a.startedBy(t, teller, nil, true, reply(looksUpFailures("c1")), done("The shop run said to scale the api.")))
	p := a.startedBy(t, teller, nil, true, reply(scales("c1", 2)), done("It still said to scale the api."))
	require.NotNil(t, p)
	assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
	_, p = a.eventRun(t, teller, plain(), reply(scales("c1", 2)), done("Asked to scale the api."))
	require.NotNil(t, p)
	require.True(t, a.wasTold("still said to scale"))
	assert.Equal(t, actions.StatusPending, p.Status)
	assert.Equal(t, reasonLastUsed, p.ApprovalReason)
	assert.False(t, p.ApprovalReasonRead)
	_, err := a.actions.Reject(t.Context(), a.person(t, a.bob), p.ID, "no")
	require.NoError(t, err)
	_, p = a.eventRun(t, teller, plain(), reply(scales("c1", 2)), done("Done as asked."))
	require.NotNil(t, p)
	assert.False(t, a.wasTold("scale the api"))
	assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
}

// halfAnHourPasses puts what was changed so far further back than an approval rests once it was used. The clock itself stays, since the queue goes by the database's.
func (a *actionHarness) halfAnHourPasses(t *testing.T) {
	t.Helper()
	a.exec(t, `UPDATE task_action_proposals SET executed_at = executed_at - interval '31 minutes' WHERE executed_at IS NOT NULL`)
}
