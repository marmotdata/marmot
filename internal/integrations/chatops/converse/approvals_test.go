package converse

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// scaler is a runner with one deployment to scale or delete.
type scaler struct {
	mu  sync.Mutex
	ran int
	// before is what the target reads when it is planned.
	before string
	fails  bool
}

func (f *scaler) ServedTools(context.Context, string) (*pluginserve.ServedTools, bool, error) {
	targets := []pluginsdk.TargetKind{"kubernetes/deployment"}
	m := []pluginsdk.ToolSpec{
		{Name: "delete", Version: 1, Title: "Delete", Description: "Delete it", Targets: targets, Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskDestructive},
		{Name: "scale", Version: 1, Title: "Scale", Description: "Change replicas", Targets: targets, Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: "scale",
			Params: []pluginsdk.ToolParam{{Name: "replicas", Description: "Replicas", Type: pluginsdk.ParamInt, Required: true, Max: 20}}},
	}
	return &pluginserve.ServedTools{Manifest: m, ManifestDigest: pluginsdk.ManifestDigest(m), Policy: pluginserve.PolicySummary{
		ToolsAllowed: true, SoleAdmin: true, ApprovalTrust: "marmot", ApprovalMaxAge: "15m0s",
		Tools: []pluginserve.ToolSummary{{Name: "delete", Approvals: 2}, {Name: "scale", Approvals: 1}},
	}}, true, nil
}

func (f *scaler) PlanTool(_ context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	before, _ := json.Marshal(map[string]string{"replicas": f.before}) //nolint:errcheck // a map of text
	return &pluginsdk.ToolPlan{Target: "shop/web", TargetKind: "kubernetes/deployment", Summary: call.Request.Tool + " shop/web", Before: before, Precondition: string(before)}, &pluginserve.ToolReceipt{Status: "verified"}, nil
}

func (f *scaler) ExecuteTool(context.Context, pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails {
		// With a receipt, since without one nobody can say that it did not run
		return nil, &pluginserve.ToolReceipt{Status: "verified", Error: "the cluster said no"}, status.Error(codes.InvalidArgument, "the cluster said no")
	}
	f.ran++
	return &pluginsdk.ToolResult{Target: "shop/web", TargetKind: "kubernetes/deployment", Summary: "done"}, &pluginserve.ToolReceipt{Status: "verified"}, nil
}

func (f *scaler) SignApproval(call pluginserve.ToolCall, a *pluginserve.Approval) error {
	subject, err := pluginserve.ApprovalSubjectFor(call, a.ExpiresAt)
	if err != nil {
		return err
	}
	digest, err := pluginserve.ApprovalDigest(subject)
	sum := sha256.Sum256(digest)
	a.Signature = sum[:]
	return err
}

func (f *scaler) times() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ran
}

type toolsOn struct{}

func (toolsOn) ToolOn(context.Context, string, string) (bool, error) { return true, nil }

type bindings struct{ db *pgxpool.Pool }

func (b bindings) Binding(_ context.Context, id string) (*pluginserve.Binding, error) {
	return pluginserve.NewBinding(bytes.Repeat([]byte{1}, 32), id, "kubernetes", map[string]any{})
}

type inMarmot struct {
	mu   sync.Mutex
	told []string
}

func (n *inMarmot) Waiting(_ context.Context, _ *actions.Proposal, ids []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.told = append(n.told, ids...)
}
func (n *inMarmot) Ended(context.Context, *actions.Proposal) {}

// approving is a world with the pipeline prod, which alice owns, and the real broker behind it.
type approving struct {
	*world
	runner *scaler
	broker *actions.Service
	marmot *inMarmot
}

func withTools(t *testing.T, replies ...any) *approving {
	t.Helper()
	w := newWorld(t, replies...)
	a := &approving{world: w, runner: &scaler{before: "1"}, marmot: &inMarmot{}}
	w.exec(`INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, owner_user_id) VALUES ('prod', 'kubernetes', '', $1)`, w.people["alice"].ID)
	w.exec(`INSERT INTO pipeline_tools (schedule_id, tools) SELECT id, '{delete,scale}' FROM ingestion_schedules`)
	announcer := NewAnnouncer(a.marmot)
	a.broker = actions.NewService(actions.Config{}, actions.Deps{
		DB: w.db, Hub: a.runner, Switches: toolsOn{}, Bindings: bindings{w.db}, Tokens: w.api.auth, OnBehalf: origin.IsAssistant, Announcer: announcer,
		ChatApprovals: func(ctx context.Context) (bool, error) {
			set, err := w.bots.Settings(ctx)
			return set.ApproveFromChat, err
		},
	})
	for _, kind := range []actions.OriginKind{actions.OriginChatTurn, actions.OriginMCPCall, actions.OriginTaskRun} {
		require.NoError(t, a.broker.SetGuard(kind, actions.Unguarded{}))
	}
	w.svc.deps.Actions, w.svc.deps.Users = a.broker, w.users
	w.chat.WithTools(assistant.JoinTools(assistant.ToolSet{Name: "tools", Tools: brokerTools{a.broker}}))
	announcer.Use(w.svc)
	return a
}

// brokerTools offers run_action as the server does, without the catalog around it.
type brokerTools struct{ broker *actions.Service }

func (brokerTools) Defs(context.Context, assistant.Caller) []llm.ToolDef {
	return []llm.ToolDef{{Name: "run_action", Description: "Run a tool", Schema: map[string]any{"tool": map[string]any{"type": "string"}, "params": map[string]any{"type": "object"}}, Required: []string{"tool"}}}
}

func (b brokerTools) Call(ctx context.Context, c assistant.Caller, turnID string, call llm.ToolCall) (modelconn.Result, *assistant.Action) {
	var in struct {
		Tool   string         `json:"tool"`
		Params map[string]any `json:"params"`
	}
	_ = json.Unmarshal(call.Input, &in)
	out, err := b.broker.Propose(ctx, actions.Request{By: c.Principal, Origin: actions.Origin(actions.OriginChatTurn, turnID), Pipeline: "prod", Tool: in.Tool, Params: in.Params})
	if err != nil {
		return modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID, Content: err.Error(), IsError: true}}, nil
	}
	p := out.Proposal
	return modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID, Content: "It waits."}}, &assistant.Action{Ref: p.ID, Stays: true, Summary: p.Plan.Summary, ExpiresAt: p.ExpiresAt, Display: &assistant.Display{Title: p.Plan.Summary}}
}

func (b brokerTools) Decide(ctx context.Context, c assistant.Caller, ref string, d assistant.Decision) (*assistant.ActionState, error) {
	who, err := b.broker.ChatPerson(ctx, c.UserID, c.Via.Surface)
	if err != nil {
		return nil, err
	}
	if c.Via.Direct {
		who = who.Directly()
	}
	if d.Approve {
		_, err = b.broker.Approve(ctx, who, ref, d.Version, "")
	} else {
		_, err = b.broker.Reject(ctx, who, ref, "")
	}
	if err != nil {
		_, message, _ := actions.CodeOf(err)
		return nil, &assistant.Refusal{Status: 409, Code: "refused", Message: message}
	}
	return b.State(ctx, c, []string{ref})[ref], nil
}

func (b brokerTools) Undo(context.Context, assistant.Caller, string) (*assistant.Action, error) {
	return nil, assistant.ErrUnavailable
}

func (b brokerTools) State(ctx context.Context, c assistant.Caller, refs []string) map[string]*assistant.ActionState {
	out := map[string]*assistant.ActionState{}
	for _, ref := range refs {
		p, err := b.broker.Get(actions.InConversation(ctx, c.ConversationID), c.Principal, ref)
		if err != nil {
			continue
		}
		st := &assistant.ActionState{Status: assistant.ActionWaiting, ExpiresAt: p.ExpiresAt, DecidedAt: p.DecidedAt, OutcomeUnknown: p.OutcomeUnknown, Details: p}
		who, _ := b.broker.ChatPerson(ctx, c.UserID, "discord")
		can, _ := b.broker.CanAs(ctx, who.Directly(), ref)
		switch {
		case p.Status == actions.StatusSucceeded:
			st.Status = assistant.ActionDone
		case p.Status == actions.StatusRejected:
			st.Status = assistant.ActionRejected
		case p.Status == actions.StatusFailed:
			st.Status = assistant.ActionFailed
		case can[ref].Approve.Allowed:
			st.Status = assistant.ActionPending
		}
		out[ref] = st
	}
	return out
}

func scales() *llm.Reply {
	return &llm.Reply{Calls: []llm.ToolCall{{ID: "s1", Name: "run_action", Input: json.RawMessage(`{"tool":"scale","params":{"replicas":3}}`)}}, Stop: llm.StopToolUse}
}

// proposes has an agent that runs as someone ask for a change, which waits for the approvers named.
func (a *approving) proposes(by, tool string, approvers ...actions.ApproverRef) *actions.Proposal {
	a.t.Helper()
	req := actions.Request{By: auth.NewUserPrincipal(a.people[by]), Origin: actions.Origin(actions.OriginTaskRun, uuid.NewString()), Pipeline: "prod", Tool: tool, Rule: actions.Rule{Approvers: approvers}}
	if tool == "scale" {
		req.Params = map[string]any{"replicas": 3}
	}
	out, err := a.broker.Propose(a.ctx, req)
	require.NoError(a.t, err)
	a.settle()
	return out.Proposal
}

func (a *approving) ofTeam(members ...string) actions.ApproverRef {
	a.t.Helper()
	for _, m := range members {
		if a.people[m] == nil {
			a.person(m, "user")
		}
		a.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, a.team, a.people[m].ID)
	}
	return actions.ApproverRef{Type: actions.ApproverTeam, ID: a.team}
}

// inbox is what someone's direct message shows, newest last.
func (a *approving) inbox(name string) []chat.Outgoing {
	var order []chat.Ref
	now := map[chat.Ref]chat.Outgoing{}
	for _, c := range a.platform.Calls() {
		if c.Err != nil || c.Ref.ChannelID != "dm-"+name && c.To.ChannelID != "dm-"+name {
			continue
		}
		if c.Op == "send" {
			order = append(order, c.Ref)
		}
		now[c.Ref] = c.Out
		if c.Op == "delete" {
			delete(now, c.Ref)
		}
	}
	var out []chat.Outgoing
	for _, r := range order {
		if o, ok := now[r]; ok {
			out = append(out, o)
		}
	}
	return out
}

func (a *approving) theirCard(name string) chat.Outgoing {
	a.t.Helper()
	box := a.inbox(name)
	for i := len(box) - 1; i >= 0; i-- {
		if box[i].Card != nil && box[i].Card.Kind == "change" {
			return box[i]
		}
	}
	a.t.Fatalf("%s has no message about a change", name)
	return chat.Outgoing{}
}

// presses has someone press a button of the last change they were sent.
func (a *approving) presses(name, label string) string {
	a.t.Helper()
	id := buttonOf(a.theirCard(name), label)
	require.NotEmpty(a.t, id, "%s has no button %s", name, label)
	return a.press(name, id, a.where(id)).Reply
}

func (a *approving) where(id string) chat.Ref {
	for _, c := range a.platform.Calls() {
		for _, b := range c.Out.Buttons {
			if b.ID == id {
				return c.Ref
			}
		}
	}
	return chat.Ref{}
}

func buttonOf(o chat.Outgoing, label string) string {
	for _, b := range o.Buttons {
		if b.Label == label {
			return b.ID
		}
	}
	return ""
}

func (a *approving) status(p *actions.Proposal) string {
	return a.text(`SELECT status FROM task_action_proposals WHERE id = $1`, p.ID)
}

func TestATeamIsAskedAndTheFirstDecisionSettlesIt(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol", "dan", "erin"))
	for _, m := range []string{"carol", "dan", "erin"} {
		require.Len(t, a.inbox(m), 1, m)
		card := a.theirCard(m)
		assert.Equal(t, "scale shop/web", card.Card.Title)
		assert.Contains(t, card.Card.Body, "Asked for by bob")
		assert.Contains(t, card.Card.Body, "`replicas`: `3`", "the whole plan")
		assert.NotEmpty(t, buttonOf(card, "Approve"))
		assert.NotEmpty(t, buttonOf(card, "Decline"))
	}
	assert.Empty(t, a.inbox("bob"))
	assert.Empty(t, a.inbox("alice"), "the owner is not asked where others are named")
	assert.Len(t, a.marmot.told, 3, "and they are told in Marmot as before")

	danApprove := buttonOf(a.theirCard("dan"), "Approve")
	assert.Empty(t, a.presses("carol", "Approve"))
	assert.Equal(t, actions.StatusSucceeded, a.status(p))
	assert.Equal(t, 1, a.runner.times())
	for _, m := range []string{"carol", "dan", "erin"} {
		card := a.theirCard(m)
		assert.Contains(t, card.Card.Body, "Approved by carol. Done.", m)
		assert.Empty(t, card.Buttons, m)
	}
	assert.Equal(t, pressedLate, a.press("dan", danApprove, a.where(danApprove)).Reply)
	assert.Equal(t, 1, a.runner.times())
	assert.Contains(t, a.text(`SELECT string_agg(body::text, ' ') FROM task_action_events`), "discord", "the log says where it was approved")
}

func TestOneOfATeamDeclines(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol", "dan"))
	assert.Empty(t, a.presses("dan", "Decline"))
	assert.Equal(t, actions.StatusRejected, a.status(p))
	assert.Contains(t, a.theirCard("carol").Card.Body, "Declined by dan. Nothing changed.")
	assert.Zero(t, a.runner.times())
}

func TestTwoPressAtOnce(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol", "dan"))
	var wg sync.WaitGroup
	for _, m := range []string{"carol", "dan"} {
		id := buttonOf(a.theirCard(m), "Approve")
		on := a.where(id)
		wg.Go(func() {
			a.svc.Press(a.ctx, a.conn, chat.Press{EventID: m, Actor: account(m), ButtonID: id, On: on, Direct: true})
		})
	}
	wg.Wait()
	a.settle()
	a.svc.refresh(a.ctx, "")
	assert.Equal(t, actions.StatusSucceeded, a.status(p))
	assert.Equal(t, 1, a.runner.times(), "it runs once")
	for _, m := range []string{"carol", "dan"} {
		assert.Contains(t, a.theirCard(m).Card.Body, "Done.")
		assert.Empty(t, a.theirCard(m).Buttons)
	}
}

func TestSomeoneWhoLeftTheTeamDecidesNothing(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol", "dan"))
	a.exec(`DELETE FROM team_members WHERE user_id = $1`, a.people["carol"].ID)
	assert.Empty(t, a.presses("carol", "Approve"))
	assert.Equal(t, actions.StatusPending, a.status(p))
	assert.Zero(t, a.runner.times())
	assert.Empty(t, buttonOf(a.theirCard("carol"), "Approve"))
	assert.NotEmpty(t, buttonOf(a.theirCard("dan"), "Approve"), "it still waits for the others")
}

func TestNobodyOfTheTeamIsLinked(t *testing.T) {
	a := withTools(t, scales(), says("asked"))
	a.exec(`UPDATE ingestion_schedules SET owner_user_id = NULL, owner_team_id = $1`, a.team)
	a.ofTeam("carol", "dan")
	a.exec(`DELETE FROM chat_account_links WHERE external_user_id IN ('carol', 'dan')`)
	a.say(a.dm("bob", "Scale web to 3"))
	assert.NotEmpty(t, a.marmot.told)
	assert.Empty(t, a.inbox("carol"))
	card := a.theirCard("bob")
	assert.Contains(t, card.Card.Body, "could not reach anyone")
	assert.Contains(t, card.Card.URL, root+"/actions/")
	assert.Empty(t, buttonOf(card, "Approve"))
	assert.NotEmpty(t, buttonOf(card, "Cancel"))
}

func TestWhoeverAskedMayCancelAndNotApprove(t *testing.T) {
	a := withTools(t, scales(), says("asked"), says("Left it."))
	a.say(a.dm("bob", "Scale web to 3"))
	card := a.theirCard("bob")
	assert.Contains(t, card.Card.Body, "I asked alice in a direct message.")
	assert.Empty(t, buttonOf(card, "Approve"))
	assert.NotEmpty(t, buttonOf(a.theirCard("alice"), "Approve"))
	assert.Empty(t, a.presses("bob", "Cancel"))
	a.svc.refresh(a.ctx, "")
	assert.Contains(t, a.theirCard("bob").Card.Body, "Cancelled by bob")
	assert.Contains(t, a.theirCard("alice").Card.Body, "Cancelled by bob")
	assert.Empty(t, a.theirCard("alice").Buttons)
	assert.Zero(t, a.runner.times())
}

func TestAChannelReadsWhoApproved(t *testing.T) {
	a := withTools(t, scales(), says("asked"))
	a.answersIn("C1", "bob")
	a.say(a.mention("bob", "C1", "T1", "Scale web to 3"))
	card := a.card("change")
	assert.Contains(t, card.Body, "I asked alice")
	assert.Empty(t, a.presses("alice", "Approve"))
	assert.Equal(t, 1, a.runner.times())
	var there []string
	for _, c := range a.platform.Calls() {
		if c.Ref.ChannelID == "C1" && c.Out.Card != nil {
			assert.Empty(t, buttonOf(c.Out, "Approve"))
			there = append(there, c.Out.Card.Body)
		}
	}
	require.NotEmpty(t, there)
	assert.Contains(t, there[len(there)-1], "Approved by alice. Done.")
}

// A channel's message is edited for the team that reads the channel by then.
func TestAChannelThatChangedTeamsReadsOnlyHowAChangeStands(t *testing.T) {
	for name, change := range map[string]func(a *approving){
		"another team": func(a *approving) {
			a.exec(`INSERT INTO teams (name) VALUES ('Other')`)
			a.exec(`UPDATE chat_destinations SET team_id = (SELECT id FROM teams WHERE name = 'Other')`)
		},
		"nobody": func(a *approving) { a.exec(`UPDATE chat_destinations SET answers = FALSE`) },
	} {
		t.Run(name, func(t *testing.T) {
			a := withTools(t, scales(), says("asked"))
			a.answersIn("C1", "bob")
			a.say(a.mention("bob", "C1", "T1", "Scale web to 3"))
			change(a)
			before := len(a.platform.Calls())
			assert.Empty(t, a.presses("alice", "Approve"))
			assert.Equal(t, 1, a.runner.times())
			var there []*chat.Card
			for _, c := range a.platform.Calls()[before:] {
				if c.Ref.ChannelID == "C1" {
					there = append(there, c.Out.Card)
				}
			}
			require.NotEmpty(t, there)
			for _, c := range there {
				assert.Equal(t, "This change", c.Title)
				assert.NotContains(t, c.Body, "web")
				assert.NotContains(t, c.Body, "alice")
			}
			assert.Contains(t, there[len(there)-1].Body, "Approved. Done.")
			assert.Contains(t, a.theirCard("alice").Card.Body, "Approved by alice. Done.")
		})
	}
}

// An owner whose one approval is enough is asked alone, as on the page.
func TestAnOwnerApprovesTheirOwn(t *testing.T) {
	a := withTools(t, scales(), says("It ran."), scales())
	a.say(a.dm("alice", "Scale web to 3"))
	assert.Empty(t, a.inbox("bob"))
	assert.Empty(t, a.marmot.told)
	assert.Empty(t, a.presses("alice", "Approve"))
	assert.Equal(t, 1, a.runner.times())
	assert.Contains(t, a.theirCard("alice").Card.Body, "Approved by alice. Done.")

	// From a channel it is sent to them apart, since nothing is approved in one
	a.answersIn("C1", "alice", "bob")
	a.say(a.mention("alice", "C1", "T1", "Scale web to 3"))
	for _, c := range a.platform.Calls() {
		if c.To.ChannelID == "C1" {
			assert.Empty(t, buttonOf(c.Out, "Approve"))
		}
	}
	assert.Empty(t, a.presses("alice", "Approve"))
	assert.Equal(t, 2, a.runner.times())
	a.svc.refresh(a.ctx, "")
	assert.Contains(t, a.sent(), "I sent it to you in a direct message")
}

func TestTwoApprovalsStayInMarmot(t *testing.T) {
	a := withTools(t)
	a.person("ada", "admin")
	p := a.proposes("bob", "delete")
	card := a.theirCard("ada")
	assert.Empty(t, buttonOf(card, "Approve"))
	assert.Contains(t, card.Card.URL, root+"/actions/"+p.ID)
	assert.NotEmpty(t, card.Card.Body)
}

func TestAPlanMadeAgainIsShownAgain(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol"))
	old := buttonOf(a.theirCard("carol"), "Approve")
	a.runner.mu.Lock()
	a.runner.before = "2"
	a.runner.mu.Unlock()
	token, err := a.api.auth.GenerateToken(a.ctx, a.people["carol"], nil)
	require.NoError(t, err)
	in, err := a.broker.SignedIn(a.ctx, actions.SignIn{Principal: auth.NewUserPrincipal(a.people["carol"]), Credential: auth.Credential{Type: auth.CredentialSession}, Token: token})
	require.NoError(t, err)
	_, err = a.broker.Replan(a.ctx, in, p.ID)
	require.NoError(t, err)
	a.settle()
	a.svc.refresh(a.ctx, "")
	require.Len(t, a.inbox("carol"), 1, "the message is edited, not sent again")
	now := a.theirCard("carol")
	assert.Contains(t, now.Card.Body, "`replicas`: `\"2\"`")
	assert.NotEqual(t, old, buttonOf(now, "Approve"))
	assert.Equal(t, pressedLate, a.press("carol", old, a.where(old)).Reply, "the old plan is approved no more")
	assert.Zero(t, a.runner.times())
	assert.Empty(t, a.presses("carol", "Approve"))
	assert.Equal(t, 1, a.runner.times())
}

func TestTheListeningReplicaEditsWhatWasDecidedElsewhere(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol"))
	a.svc.changesEvery = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(a.ctx)
	a.svc.TookOver(ctx)
	a.exec(`UPDATE task_action_proposals SET expires_at = NOW() - INTERVAL '1 minute', status = 'expired' WHERE id = $1`, p.ID)
	require.Eventually(t, func() bool { return a.theirCard("carol").Card.Body != "" && len(a.theirCard("carol").Buttons) == 0 }, 5*time.Second, 10*time.Millisecond)
	cancel()
	a.settle()
	assert.Contains(t, a.theirCard("carol").Card.Body, "Nobody decided in time")
	assert.Equal(t, "done", a.text(`SELECT state FROM chat_posts`))
}

// A press is spent before the change is decided, and the server may stop in between.
func TestAButtonThatCameToNothingIsMadeAgain(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol"))
	old := buttonOf(a.theirCard("carol"), "Approve")
	a.exec(`UPDATE chat_buttons SET used_at = NOW()`)
	a.svc.refresh(a.ctx, "")
	assert.Equal(t, old, buttonOf(a.theirCard("carol"), "Approve"), "it may still be being decided")

	a.exec(`UPDATE chat_buttons SET used_at = NOW() - INTERVAL '6 minutes'`)
	a.svc.refresh(a.ctx, "")
	now := buttonOf(a.theirCard("carol"), "Approve")
	require.NotEmpty(t, now)
	assert.NotEqual(t, old, now)
	edits := len(a.platform.Calls())
	a.svc.refresh(a.ctx, "")
	assert.Len(t, a.platform.Calls(), edits, "made again once")
	assert.Equal(t, pressedLate, a.press("carol", old, a.where(old)).Reply)
	assert.Empty(t, a.presses("carol", "Approve"))
	assert.Equal(t, 1, a.runner.times())
	assert.Equal(t, actions.StatusSucceeded, a.status(p))
}

// The same for the card of a change someone asked for themselves, which belongs to their conversation.
func TestAButtonInAConversationThatCameToNothingIsMadeAgain(t *testing.T) {
	a := withTools(t, scales(), says("asked"), says("It ran."))
	a.say(a.dm("alice", "scale web"))
	old := buttonOf(a.theirCard("alice"), "Approve")
	require.NotEmpty(t, old)
	a.exec(`UPDATE chat_buttons SET used_at = NOW() - INTERVAL '6 minutes'`)
	a.svc.refresh(a.ctx, "")
	now := buttonOf(a.theirCard("alice"), "Approve")
	require.NotEmpty(t, now)
	assert.NotEqual(t, old, now)
	assert.Empty(t, a.presses("alice", "Approve"))
	assert.Equal(t, 1, a.runner.times())
}

func TestAChangeThatFailsSaysSo(t *testing.T) {
	a := withTools(t)
	a.runner.fails = true
	a.proposes("bob", "scale", a.ofTeam("carol"))
	assert.Empty(t, a.presses("carol", "Approve"))
	assert.Contains(t, a.theirCard("carol").Card.Body, "Approved by carol. It did not work.")
}

// A run that was cut off, or that nothing answered for, may have changed something: neither the person who approved it nor the one who asked is told it did not work.
func TestAPluginsChangeThatNobodyHeardTheEndOfIsNotCalledAFailure(t *testing.T) {
	const cutOff = `UPDATE task_action_proposals SET status = 'failed', error_code = 'outcome_unknown', error = 'Marmot stopped while this was being sent.'`
	t.Run("approved for an agent", func(t *testing.T) {
		a := withTools(t)
		a.proposes("bob", "scale", a.ofTeam("carol"))
		a.exec(cutOff)
		a.svc.refresh(a.ctx, "")
		body := a.theirCard("carol").Card.Body
		assert.Contains(t, body, "It may or may not have run.")
		assert.NotContains(t, body, "did not work")
	})
	t.Run("asked for in a conversation", func(t *testing.T) {
		a := withTools(t, scales(), says("asked"), says("It ran."))
		a.say(a.dm("alice", "scale web"))
		require.NotEmpty(t, buttonOf(a.theirCard("alice"), "Approve"))
		a.exec(cutOff)
		a.svc.refresh(a.ctx, "")
		body := a.theirCard("alice").Card.Body
		assert.Contains(t, body, "It may or may not have run.")
		assert.NotContains(t, body, "did not work")
	})
}

func TestAPluginsChangeSaysThatItWasUndoneSince(t *testing.T) {
	a := withTools(t)
	a.proposes("bob", "scale", a.ofTeam("carol"))
	assert.Empty(t, a.presses("carol", "Approve"))
	require.Contains(t, a.theirCard("carol").Card.Body, "Approved by carol. Done.")
	a.exec(`UPDATE task_action_proposals SET status = 'undone', updated_at = NOW()`)
	edits := len(a.platform.Calls())
	for range 3 {
		require.NoError(t, chatops.ReopenUndone(a.ctx, a.db, a.svc.now()))
		a.svc.refresh(a.ctx, "")
	}
	assert.Contains(t, a.theirCard("carol").Card.Body, "Approved by carol. It ran and was undone later.")
	assert.Len(t, a.platform.Calls(), edits+1, "it is said once")
}

func TestAPluginsChangeSaysThatItMayHaveBeenUndone(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol"))
	assert.Empty(t, a.presses("carol", "Approve"))
	undo := a.proposes("bob", "scale")
	a.exec(`UPDATE task_action_proposals SET undo_of = $2, status = 'failed', error_code = 'outcome_unknown', updated_at = NOW() WHERE id = $1`, undo.ID, p.ID)
	for range 3 {
		require.NoError(t, chatops.ReopenUndone(a.ctx, a.db, a.svc.now()))
		a.svc.refresh(a.ctx, "")
	}
	var said []string
	for _, o := range a.platform.Screen() {
		if o.Card != nil {
			said = append(said, o.Card.Body)
		}
	}
	assert.Contains(t, strings.Join(said, "\n"), "Approved by carol. "+actions.MayBeUndone)
}

func TestAnUndoThatIsHeardLateToHaveFailedLeavesTheChangeDone(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol"))
	assert.Empty(t, a.presses("carol", "Approve"))
	undo := a.proposes("bob", "scale")
	told := func(code string) string {
		a.exec(`UPDATE task_action_proposals SET undo_of = $2, status = 'failed', error_code = $3, updated_at = NOW() WHERE id = $1`, undo.ID, p.ID, code)
		require.NoError(t, chatops.ReopenUndone(a.ctx, a.db, a.svc.now()))
		a.svc.refresh(a.ctx, "")
		var said []string
		for _, o := range a.platform.Screen() {
			if o.Card != nil {
				said = append(said, o.Card.Body)
			}
		}
		return strings.Join(said, "\n")
	}
	require.Contains(t, told("outcome_unknown"), actions.MayBeUndone)
	after := told("tool_failed")
	assert.NotContains(t, after, actions.MayBeUndone)
	assert.Contains(t, after, "Approved by carol. Done.")
}

func TestApprovingIsSwitchedOffAfterTheyWereAsked(t *testing.T) {
	a := withTools(t)
	p := a.proposes("bob", "scale", a.ofTeam("carol"))
	_, err := a.bots.SetApproveFromChat(a.ctx, false, a.people["alice"].ID)
	require.NoError(t, err)
	assert.Empty(t, a.presses("carol", "Approve"))
	assert.Equal(t, actions.StatusPending, a.status(p))
	assert.Empty(t, buttonOf(a.theirCard("carol"), "Approve"))
	body := a.theirCard("carol").Card.Body
	assert.Equal(t, 1, strings.Count(body, "Approve this change in Marmot\\: approving from chat is switched off."), body)
	assert.Equal(t, 1, strings.Count(body, "switched off"), body)
}

func TestClaimIsPassedOn(t *testing.T) {
	a := withTools(t)
	a.exec(`INSERT INTO chat_buttons (id, connection_id, kind, ref, expires_at) VALUES ('claim1', $1, 'claim', 'the-change', NOW() + INTERVAL '1 hour')`, a.conn)
	on := chat.Ref{ChannelID: "C1", MessageID: "m1"}
	assert.Equal(t, pressedLate, a.press("alice", "claim1", on).Reply)
	a.svc.deps.Claim = func(_ context.Context, connectionID, userID, proposalID string, ref chat.Ref) (string, *chat.Outgoing, error) {
		assert.Equal(t, []string{a.conn, a.people["alice"].ID, "the-change"}, []string{connectionID, userID, proposalID})
		assert.Equal(t, on, ref)
		return "Yours.", &chat.Outgoing{Text: "alice looks at it"}, nil
	}
	res := a.press("alice", "claim1", on)
	assert.Equal(t, "Yours.", res.Reply)
	assert.Equal(t, "alice looks at it", res.Update.Text)
}
