package converse

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/discord"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/internal/integrations/telegram"
)

var platforms = map[string]chat.Limits{"slack": slack.New().Limits(), "discord": discord.New().Limits(), "telegram": telegram.New().Limits()}

func (a *approving) asset(kind, name, metadata string) string {
	a.t.Helper()
	mrn := "mrn://asset/" + strings.ToLower(kind) + "/kubernetes/" + name
	a.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, $4, '{Kubernetes}', $5::jsonb, 'test')`, uuid.NewString(), name, mrn, kind, metadata)
	return mrn
}

func (a *approving) edge(from, to, kind string) {
	a.t.Helper()
	event := uuid.NewString()
	a.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, NOW(), 'COMPLETE', '{}')`, event)
	a.exec(`INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type) VALUES ($1, $2, $3, $4, $5)`, uuid.NewString(), from, to, event, kind)
}

func TestTesterAnApproverIsToldOnceWhyItNeedsApproval(t *testing.T) {
	a := withTools(t)
	out, err := a.broker.Propose(a.ctx, actions.Request{By: auth.NewUserPrincipal(a.people["bob"]), Origin: actions.Origin(actions.OriginTaskRun, uuid.NewString()), Pipeline: "prod", Tool: "scale", Params: map[string]any{"replicas": 3}, Rule: actions.Rule{Because: "It read data marked sensitive"}})
	require.NoError(t, err)
	a.settle()
	p := out.Proposal
	require.Equal(t, "It read data marked sensitive", p.ApprovalReason)
	body := chat.Visible(a.theirCard("alice").Card.Body, "")
	assert.Equal(t, 1, strings.Count(body, p.ApprovalReason), body)
	assert.Equal(t, 1, strings.Count(strings.ToLower(body), "needs approval because"), body)
}

// An approval is for a path and all that Marmot read of it, so a message that leaves a manager out has no button to approve.
func TestTesterNothingIsApprovedWhereAManagerIsLeftOut(t *testing.T) {
	a := withTools(t)
	web := a.deployment("shop/web", `{"managed_by": [{"manager": "helm", "name": "web", "namespace": "shop", "key": "meta.helm.sh/release-name"}]}`)
	for i, name := range []string{"checkout-production-eu-west-1", "checkout-production-us-east-1", "zz-emergency-freeze"} {
		app := a.asset("Application", name, fmt.Sprintf(`{"repo_urls": ["https://gitlab.internal.example.com/platform/deployments/checkout-%d.git", "https://gitlab.internal.example.com/platform/shared-values.git"], "path": "clusters/production/checkout/overlays"}`, i))
		a.edge(app, web, "DEPLOYS")
	}
	p := a.proposes("bob", "scale")
	require.Len(t, p.PathEvidence, 4)
	card := a.theirCard("alice")
	body := chat.Visible(card.Card.Body, "")
	if buttonOf(card, "Approve") == "" {
		return
	}
	for _, e := range p.PathEvidence {
		assert.Contains(t, body, e.Says, "it can be approved here")
	}
}

// How many depend on a target is what an approver needs most, so long names never push it out.
func TestTesterHowManyDependOnItIsNeverCut(t *testing.T) {
	a := withTools(t)
	web := a.deployment("shop/web", `{}`)
	for i := range 45 {
		a.edge(web, a.asset("Table", fmt.Sprintf("analytics_production_eu_west_1.customer_order_history_enriched_with_payments.daily_partitioned_snapshot_version_%02d", i), `{}`), "DEPENDS_ON")
	}
	a.proposes("bob", "scale")
	card := a.theirCard("alice")
	require.NotEmpty(t, buttonOf(card, "Approve"))
	assert.Contains(t, chat.Visible(card.Card.Body, ""), "40 more")
}

// Someone who decides in Marmot still reads in chat what the plugin warns of, or that there is more to read.
func TestTesterWarningsAreNotDroppedWithoutASign(t *testing.T) {
	p := &actions.Proposal{Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a", Risk: 3, Target: "shop/web", Source: "prod", ApprovalReason: "Something else manages its target",
		PathEvidence: []actions.Evidence{{About: "a", Says: "Application checkout deploys it from https://gitlab.internal.example.com/platform/deployments/checkout.git, folder clusters/production"}}, Plan: &actions.Plan{Summary: "delete shop/web"}}
	for i := range 8 {
		p.Plan.Warnings = append(p.Plan.Warnings, fmt.Sprintf("Warning number %d: %s", i, strings.Repeat("this loses data. ", 25)))
	}
	card := &actions.Card{How: "Directly, and whatever manages it may undo this.", Dependents: &actions.Dependents{Count: 2, Assets: []actions.CardAsset{{Name: "shop/checkout"}, {Name: "shop/basket"}}}, Owners: []string{"Payments"}, Risk: "Can destroy data", Undo: "Cannot be undone."}
	for name, l := range platforms {
		t.Run(name, func(t *testing.T) {
			v := changeView{url: root + "/actions/x", note: "To approve it, sign in again in Marmot."}
			v.title, v.brief, v.full = toolChange(p)
			before, _ := v.message(l, root)
			require.Contains(t, before.Card.Body, "Warning number 7", "without the facts all of it fits")
			v.facts = factsOf(card, p)
			out, _ := v.message(l, root)
			require.NoError(t, chat.Fit(l, out))
			body := chat.Visible(out.Card.Body, root)
			t.Log(body)
			if !strings.Contains(body, "Warning number 7") {
				assert.Regexp(t, `(?i)too long|more in marmot|left out|warning`, body, "the warnings are gone and nothing says so")
			}
		})
	}
}

// A thread's message is edited for what its team may see by then, and a direct message for what its person may.
func TestTesterAMessageEditedLaterFollowsWhoMaySeeAssets(t *testing.T) {
	a := withTools(t, scales(), says("asked"))
	web := a.deployment("shop/web", `{"managed_by": [{"manager": "helm", "name": "secret-release"}]}`)
	a.edge(web, a.asset("Service", "shop/secret-checkout", `{}`), "DEPENDS_ON")
	a.answersIn("C1", "bob")
	a.say(a.mention("bob", "C1", "T1", "Scale web to 3"))
	assert.Contains(t, a.card("change").Body, "secret\\-checkout")
	before := len(a.platform.Calls())
	a.exec(`DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE resource_type = 'assets' AND action = 'view')`)
	assert.Empty(t, a.presses("alice", "Approve"))
	a.svc.refresh(a.ctx, "")
	calls := a.platform.Calls()[before:]
	require.NotEmpty(t, calls)
	there := 0
	for _, c := range calls {
		if c.Out.Card == nil {
			continue
		}
		there++
		assert.NotContains(t, c.Out.Card.Body, "checkout", c.Ref.ChannelID)
		assert.NotContains(t, c.Out.Card.Body, "release", c.Ref.ChannelID)
	}
	assert.NotZero(t, there)
}

// Somebody who may not view assets joins the team of the channel, though the person who asked still may.
func TestTesterAThreadIsNotToldWhatItsTeamMayNotSee(t *testing.T) {
	a := withTools(t, scales(), says("asked"))
	web := a.deployment("shop/web", `{"managed_by": [{"manager": "helm", "name": "secret-release"}]}`)
	a.edge(web, a.asset("Service", "shop/secret-checkout", `{}`), "DEPENDS_ON")
	a.exec(`INSERT INTO roles (name, description) VALUES ('blind', '')`)
	a.exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.permission_id FROM roles r, role_permissions p JOIN roles u ON u.id = p.role_id AND u.name = 'user' WHERE r.name = 'blind' AND p.permission_id NOT IN (SELECT id FROM permissions WHERE resource_type = 'assets')`)
	a.person("zoe", "blind")
	a.answersIn("C1", "bob")
	a.say(a.mention("bob", "C1", "T1", "Scale web to 3"))
	require.Contains(t, a.card("change").Body, "secret\\-checkout")
	before := len(a.platform.Calls())
	a.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, a.team, a.people["zoe"].ID)
	assert.Empty(t, a.presses("alice", "Approve"))
	a.svc.refresh(a.ctx, "")
	there := 0
	for _, c := range a.platform.Calls()[before:] {
		if c.Out.Card == nil || !strings.HasPrefix(c.Ref.ChannelID+c.To.ChannelID, "C1") {
			continue
		}
		there++
		assert.NotContains(t, c.Out.Card.Body, "checkout")
		assert.NotContains(t, c.Out.Card.Body, "release")
	}
	assert.NotZero(t, there)
}

// A name that is the address of another change is not a way there from the message somebody approves this one in.
func TestTesterANameInACardIsNoLinkToAnotherChange(t *testing.T) {
	p := &actions.Proposal{Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a"}
	card := &actions.Card{Dependents: &actions.Dependents{Count: 1, Assets: []actions.CardAsset{{Name: root + "/actions/another"}}}}
	for _, b := range chat.Parse(factsOf(card, p), chat.ParseOptions{LinkBase: root}) {
		for _, s := range b.Spans {
			assert.Empty(t, s.URL, "a name is shown as a link")
		}
	}
}

// How much of a small change's facts an approver can be shown before the button goes, which nobody who names an asset should be able to bring about with a name of ordinary length.
func TestTesterOrdinaryNamesDoNotTakeTheButtonAway(t *testing.T) {
	names := make([]actions.CardAsset, 5)
	for i := range names {
		names[i].Name = "Research & Development / customer orders & returns <daily>"
	}
	card := &actions.Card{How: "Directly, and whatever manages it may undo this.", Dependents: &actions.Dependents{Count: 9, Unsure: 2, Assets: names}, Owners: []string{"Research & Development", "Orders & Returns"}, Risk: "Can cost money or interrupt work", Undo: "Can be undone afterwards."}
	p := &actions.Proposal{Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a", ApprovalReason: "It read data marked sensitive", PathEvidence: []actions.Evidence{{About: "a", Says: "Application orders & returns deploys it from https://gitlab.internal.example.com/platform/orders.git, folder production"}}, Params: map[string]any{"replicas": 3}, Target: "shop/web", Source: "prod"}
	for name, l := range platforms {
		t.Run(name, func(t *testing.T) {
			for _, diff := range []int{0, 1000, 2000} {
				p.Plan = &actions.Plan{Summary: "scale shop/web", Diff: strings.Repeat("+ a line\n", diff/9)}
				v := changeView{url: root + "/actions/x", note: "Nothing has changed yet.", facts: factsOf(card, p), approve: newButton("c", pressProposal, "x", "v", "u", p.ExpiresAt)}
				v.title, v.brief, v.full = toolChange(p)
				out, buttons := v.message(l, root)
				require.NoError(t, chat.Fit(l, out))
				assert.Len(t, buttons, 1, "a diff of %d characters", diff)
			}
		})
	}
}
