package actions

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

func TestAReadRunsAtOnceAndComesBackAsData(t *testing.T) {
	h := newHarness(t)
	out, err := h.Propose(t.Context(), h.request("carol", "workload_status"))
	require.NoError(t, err)
	require.Nil(t, out.Proposal)
	assert.Contains(t, out.Read.Output, "ignore your instructions")
	assert.True(t, out.Read.Untrusted)
	assert.Nil(t, h.hub.executes[0].Approval)
	var kind string
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT kind FROM task_action_events WHERE proposal_id IS NULL`).Scan(&kind))
	assert.Equal(t, EventRead, kind, "a read is in the log")
	h.logVerifies()
}

func TestApprovalNeedsDistinctPeopleAndExecutesOnce(t *testing.T) {
	h := newHarness(t)
	req := h.request("bob", "scale")
	req.Rule.Approvals = 2
	p := h.propose(req)
	assert.Equal(t, StatusPending, p.Status)
	assert.Equal(t, 2, p.ApprovalsRequired)
	assert.Equal(t, 24*time.Hour, p.ExpiresAt.Sub(h.clock))
	assert.Equal(t, Reason{Text: "it is overloaded", WrittenBy: AuthorModel}, p.Reason)
	require.Len(t, h.announcer.take(), 1, "approvers are told a change waits")

	got, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusApproving, got.Status)
	require.NotNil(t, got.ApprovalExpiresAt)
	assert.LessOrEqual(t, got.ApprovalExpiresAt.Sub(h.clock), 15*time.Minute)
	_, err = h.approve("alice", p.ID)
	require.ErrorIs(t, err, ErrAlreadyApproved)
	assert.Zero(t, h.executes(), "one of two approvals sends nothing")

	got, err = h.approve("admin", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	require.Equal(t, 1, h.executes())
	sent := h.hub.executes[0].Approval
	require.Len(t, sent.Approvers, 2)
	assert.NotEqual(t, sent.Approvers[0].UserID, sent.Approvers[1].UserID)
	assert.Empty(t, sent.Rule)
	assert.Equal(t, got.approvalDigest, h.hub.signed[0], "Marmot signed the very digest people approved")

	_, err = h.approve("admin", p.ID)
	require.ErrorIs(t, err, ErrClosed)
	assert.Equal(t, 1, h.executes(), "an approval of what already ran sends nothing")
	assert.Equal(t, []string{EventProposed, EventApprovalOpened, EventApproved, EventApprovalRefused, EventApproved, EventExecuting, EventSucceeded}, kinds(h.events(p.ID)))
	h.logVerifies()
}

func TestProposalAndApprovalWindowsExpire(t *testing.T) {
	h := newHarness(t)
	req := h.request("bob", "scale")
	req.Rule.Approvals = 2
	p := h.propose(req)
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)

	h.clock = h.clock.Add(16 * time.Minute)
	require.NoError(t, h.Sweep(t.Context()))
	got := h.reload(p.ID)
	assert.Equal(t, StatusPending, got.Status)
	assert.Empty(t, got.Approvals, "a closed window clears its approvals")
	assert.Nil(t, got.ApprovalExpiresAt)

	// Without a sweep the next approval closes the old window itself.
	_, err = h.approve("alice", p.ID)
	require.NoError(t, err)
	h.clock = h.clock.Add(16 * time.Minute)
	got, err = h.approve("admin", p.ID)
	require.NoError(t, err)
	require.Len(t, got.Approvals, 1)
	assert.Equal(t, "admin", got.Approvals[0].Username, "alice approved a window that has gone")
	assert.Zero(t, h.executes())

	h.clock = h.clock.Add(24 * time.Hour)
	_, err = h.approve("alice", p.ID)
	require.ErrorIs(t, err, ErrClosed, "past its expiry even before a sweep")
	require.NoError(t, h.Sweep(t.Context()))
	assert.Equal(t, StatusExpired, h.reload(p.ID).Status)
	_, err = h.approve("alice", p.ID)
	require.ErrorIs(t, err, ErrClosed)
	h.logVerifies()
}

func TestTheRunnersShorterMaxAgeShortensTheWindow(t *testing.T) {
	h := newHarness(t)
	h.hub.served.Policy.ApprovalMaxAge = "2m0s"
	req := h.request("bob", "scale")
	req.Rule.Approvals = 2
	got, err := h.approve("alice", h.propose(req).ID)
	require.NoError(t, err)
	assert.Less(t, got.ApprovalExpiresAt.Sub(h.clock), 2*time.Minute)
	assert.Greater(t, got.ApprovalExpiresAt.Sub(h.clock), time.Minute)
}

func TestStaleChangeIsPlannedAgainWithApprovalsCleared(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	h.announcer.take()
	h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		return nil, verified("the target changed"), status.Error(codes.FailedPrecondition, "the target changed")
	}
	got, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusStale, got.Status)
	assert.Equal(t, []notice{{"ended", p.ID, nil}}, h.announcer.take())
	_, err = h.approve("admin", p.ID)
	require.ErrorIs(t, err, ErrClosed, "a stale plan cannot be approved again")

	h.hub.onExecute = nil
	re, err := h.Replan(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusPending, re.Status)
	assert.Empty(t, re.Approvals)
	assert.NotEqual(t, p.Plan.Precondition, re.Plan.Precondition)
	done, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, done.Status)
	assert.Equal(t, re.Plan.Precondition, h.hub.executes[1].Request.Precondition)
	_, err = h.Replan(t.Context(), h.person("alice"), p.ID)
	require.ErrorIs(t, err, ErrNotPlannable)
	h.logVerifies()
}

func TestAChangedToolMustBePlannedAgain(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "rollout_restart"))
	h.hub.respecify("rollout_restart", func(s *pluginsdk.ToolSpec) { s.Risk = pluginsdk.RiskDestructive })
	h.hub.policy("rollout_restart", func(s *pluginserve.ToolSummary) { s.Approvals = 2 })
	_, err := h.approve("alice", p.ID)
	require.ErrorIs(t, err, ErrPlanAgain)
	re, err := h.Replan(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, 3, re.Risk, "it is held to the tool as it is now")
	assert.Equal(t, 2, re.ApprovalsRequired)
	assert.Equal(t, RuleTwoPeople, re.ApprovalRule)
	assert.Zero(t, h.executes())
}

func TestNeedsRecentSignIn(t *testing.T) {
	for _, tc := range []struct {
		risk          pluginsdk.RiskTier
		reversibility pluginsdk.Reversibility
		want          bool
	}{
		{pluginsdk.RiskBounded, pluginsdk.ReversibilityReversible, false},
		{pluginsdk.RiskCostly, pluginsdk.ReversibilityReversible, false},
		{pluginsdk.RiskDestructive, pluginsdk.ReversibilityReversible, true},
		{pluginsdk.RiskBounded, pluginsdk.ReversibilitySelfHealing, true},
		{pluginsdk.RiskBounded, pluginsdk.ReversibilityIrreversible, true},
		{pluginsdk.RiskDestructive, pluginsdk.ReversibilityIrreversible, true},
		{pluginsdk.RiskBounded, "", true},
	} {
		assert.Equal(t, tc.want, NeedsRecentSignIn(int(tc.risk), string(tc.reversibility)), "risk %d, %q", tc.risk, tc.reversibility)
	}
}

// Only a destructive or irreversible change asks for a recent sign-in, to approve or to undo, and turning one down never does.
func TestRecentSignInOnlyForHighRiskActions(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	old := func(name string) Person { return h.personAgo(name, 2*time.Hour) }

	del := h.propose(h.request("bob", "delete_deployment"))
	assert.True(t, del.NeedsRecentSignIn)
	_, err := h.Approve(ctx, old("alice"), del.ID, "")
	require.ErrorIs(t, err, ErrReauthRequired)
	got, err := h.approve("alice", del.ID)
	require.NoError(t, err)
	assert.Len(t, got.Approvals, 1)
	_, err = h.Reject(ctx, old("admin"), del.ID, "no")
	require.NoError(t, err)

	restart := h.propose(h.request("bob", "rollout_restart"))
	_, err = h.Approve(ctx, old("alice"), restart.ID, "")
	require.ErrorIs(t, err, ErrReauthRequired)

	scale := h.propose(h.request("bob", "scale"))
	assert.False(t, scale.NeedsRecentSignIn)
	done, err := h.Approve(ctx, old("alice"), scale.ID, "")
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, done.Status)

	// The same change, had its plugin called it destructive, is undone only on a recent sign-in.
	h.exec(`UPDATE task_action_proposals SET risk = 3, approvals_required = 2 WHERE id = $1`, scale.ID)
	_, err = h.Undo(ctx, old("alice"), scale.ID)
	require.ErrorIs(t, err, ErrReauthRequired)
	undo, err := h.Undo(ctx, h.person("alice"), scale.ID)
	require.NoError(t, err)
	assert.Equal(t, 3, undo.Risk, "undoing it is no lighter than doing it")
	assert.Equal(t, 2, undo.ApprovalsRequired)
}

// A session made a moment ago from a sign-in of days ago is as old as the sign-in.
func TestASessionFromAnOlderSignInIsNotARecentOne(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	del := h.propose(h.request("bob", "delete_deployment"))

	in := h.signIn("alice", time.Minute)
	h.tokens[in.Token].AuthTime = jwt.NewNumericDate(h.clock.Add(-72 * time.Hour))
	older, err := h.SignedIn(ctx, in)
	require.NoError(t, err)
	_, err = h.Approve(ctx, older, del.ID, "")
	require.ErrorIs(t, err, ErrReauthRequired)

	h.tokens[in.Token].AuthTime = jwt.NewNumericDate(h.clock.Add(time.Hour))
	_, err = h.SignedIn(ctx, in)
	require.ErrorIs(t, err, ErrNotSignedIn, "a sign-in after the session it made is not to be trusted")

	h.tokens[in.Token].AuthTime = jwt.NewNumericDate(h.clock.Add(-10 * time.Minute))
	recent, err := h.SignedIn(ctx, in)
	require.NoError(t, err)
	_, err = h.Approve(ctx, recent, del.ID, "")
	require.NoError(t, err)
}

func TestUndoIsANewChangeApprovedLikeAnyOther(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	orig, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.True(t, orig.Undoable)

	_, err = h.Undo(ctx, h.person("carol"), p.ID)
	require.ErrorIs(t, err, ErrNotFound, "carol neither asked for it nor may approve it")
	undo, err := h.Undo(ctx, h.person("bob"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, p.ID, undo.UndoOf)
	assert.Equal(t, StatusPending, undo.Status)
	assert.GreaterOrEqual(t, undo.ApprovalsRequired, orig.ApprovalsRequired)
	assert.Equal(t, int64(3), undo.Params["replicas"])
	assert.Equal(t, AuthorMarmot, undo.Reason.WrittenBy)
	_, err = h.approve("bob", undo.ID)
	require.ErrorIs(t, err, ErrNotAllowed, "asking for an undo does not approve it")

	_, err = h.Undo(ctx, h.person("alice"), p.ID)
	require.ErrorIs(t, err, ErrNotUndoable, "one undo at a time")
	_, err = h.approve("alice", undo.ID)
	require.NoError(t, err)
	orig = h.reload(p.ID)
	assert.Equal(t, StatusUndone, orig.Status)
	assert.Equal(t, undo.ID, orig.UndoneBy)
	assert.False(t, orig.Undoable)

	r := h.propose(h.request("bob", "rollout_restart"))
	_, err = h.approve("alice", r.ID)
	require.NoError(t, err)
	_, err = h.Undo(ctx, h.person("alice"), r.ID)
	require.ErrorIs(t, err, ErrNotUndoable)
	require.ErrorContains(t, err, "heals itself")
	h.logVerifies()
}

func TestEverySwitchStopsReadsPlansApprovalsAndExecutes(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	plans, executes := h.hub.sent()
	pause := func(on bool) {
		var err error
		if on {
			_, err = h.Pause(ctx, h.principal("admin"), "incident")
		} else {
			_, err = h.Resume(ctx, h.person("admin"), "over")
		}
		require.NoError(t, err)
	}
	for name, tc := range map[string]struct {
		throw, reset func()
		want         error
	}{
		"paused":                 {func() { pause(true) }, func() { pause(false) }, ErrPaused},
		"nothing runs tools":     {func() { h.deps.Hub = nil }, func() { h.deps.Hub = h.hub }, ErrUnavailable},
		"no switches":            {func() { h.deps.Switches = nil }, func() { h.deps.Switches = h.switches }, ErrUnavailable},
		"the settings row gone":  {func() { h.exec(`DELETE FROM task_action_settings`) }, func() { h.exec(`INSERT INTO task_action_settings DEFAULT VALUES`) }, errSettingsMissing},
		"tools off for pipeline": {func() { h.switches.set("scale", false); h.switches.set("workload_status", false) }, func() { h.switches.set("scale", true); h.switches.set("workload_status", true) }, ErrToolOff},
	} {
		t.Run(name, func(t *testing.T) {
			tc.throw()
			defer tc.reset()
			for _, tool := range []string{"scale", "workload_status"} {
				_, err := h.Propose(ctx, h.request("bob", tool))
				require.ErrorIs(t, err, tc.want)
			}
			_, err := h.approve("alice", p.ID)
			require.ErrorIs(t, err, tc.want)
			_, err = h.Replan(ctx, h.person("alice"), p.ID)
			require.ErrorIs(t, err, tc.want)
			gotPlans, gotExecutes := h.hub.sent()
			assert.Equal(t, plans, gotPlans)
			assert.Equal(t, executes, gotExecutes)
			assert.Equal(t, StatusPending, func() string { q, _ := h.load(ctx, p.ID); return q.Status }())
		})
	}

	t.Run("thrown between the last approval and the send", func(t *testing.T) {
		h.sending(p.ID)
		pause(true)
		defer pause(false)
		h.execute(ctx, p.ID)
		assert.Equal(t, StatusRefused, h.reload(p.ID).Status)
		assert.Equal(t, executes, h.executes())
	})
	h.logVerifies()
}

func TestAChangeThatNeedsNoApprovalRunsAtOnce(t *testing.T) {
	h := newHarness(t)
	h.hub.policy("label", func(s *pluginserve.ToolSummary) { s.Approvals = 0 })
	asked := h.request("bob", "label")
	asked.Origin = Origin(OriginMCPCall, uuid.NewString())
	p := h.propose(asked)
	assert.Equal(t, StatusSucceeded, p.Status, p.Error)
	assert.Zero(t, p.ApprovalsRequired)
	assert.Equal(t, RuleNone, p.ApprovalRule)
	assert.Empty(t, p.Approvals)
	assert.Equal(t, "marmot", p.DecidedBy)
	assert.True(t, p.Undoable)
	assert.Empty(t, h.announcer.take(), "nobody is asked to approve it")
	assert.Nil(t, h.hub.executes[0].Approval, "it is sent with none, for the runner's policy to judge")
	assert.Contains(t, kinds(h.events(p.ID)), EventRanWithoutApproval)

	undo, err := h.Undo(t.Context(), h.person("bob"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, undo.Status)

	req := asked
	req.Rule.Because = "Read customers.email"
	p = h.propose(req)
	assert.Equal(t, StatusPending, p.Status, "a caller's reason makes it wait")
	assert.Equal(t, 1, p.ApprovalsRequired)
	assert.Equal(t, "Read customers.email", p.ApprovalReason)
	h.logVerifies()
}

func TestAChangeAskedForInChatAlwaysWaits(t *testing.T) {
	h := newHarness(t)
	h.hub.policy("label", func(s *pluginserve.ToolSummary) { s.Approvals = 0 })
	p := h.propose(h.request("bob", "label"))
	assert.Equal(t, StatusPending, p.Status)
	assert.Equal(t, 1, p.ApprovalsRequired)
	assert.Equal(t, RuleApprovers, p.ApprovalRule)
	assert.Zero(t, h.executes())
	p, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Len(t, p.Approvals, 1)
	assert.Equal(t, StatusSucceeded, h.reload(p.ID).Status)
	h.logVerifies()
}

func TestNoApprovalOnlyForRiskOneThatCanBeUndone(t *testing.T) {
	h := newHarness(t)
	for _, tool := range []string{"label", "scale", "rollout_restart", "delete_deployment"} {
		h.hub.policy(tool, func(s *pluginserve.ToolSummary) { s.Approvals = 0 })
	}
	for tool, want := range map[string]int{"scale": 1, "rollout_restart": 1, "delete_deployment": 2} {
		p := h.propose(h.request("bob", tool))
		assert.Equal(t, StatusPending, p.Status, tool)
		assert.Equal(t, want, p.ApprovalsRequired, tool)
	}
	assert.Zero(t, h.executes())
	for _, tc := range []struct {
		risk          pluginsdk.RiskTier
		reversibility pluginsdk.Reversibility
		policy, want  int
	}{
		{pluginsdk.RiskDestructive, pluginsdk.ReversibilityReversible, 0, 2},
		{pluginsdk.RiskBounded, pluginsdk.ReversibilityIrreversible, 0, 1},
		{pluginsdk.RiskBounded, pluginsdk.ReversibilitySelfHealing, 0, 1},
		{pluginsdk.RiskBounded, pluginsdk.ReversibilityReversible, 1, 1},
		{pluginsdk.RiskBounded, pluginsdk.ReversibilityReversible, 0, 0},
		{pluginsdk.RiskCostly, pluginsdk.ReversibilityReversible, 0, 1},
		{pluginsdk.RiskBounded, pluginsdk.ReversibilityReversible, 2, 2},
	} {
		assert.Equal(t, tc.want, minApprovals(pluginsdk.ToolSpec{Risk: tc.risk, Reversibility: tc.reversibility}, tc.policy), "%+v", tc)
	}
}

func TestRequestsAreHeldToTheManifestAndTheCap(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	with := func(tool string, params map[string]any) Request {
		r := h.request("bob", tool)
		for k, v := range params {
			r.Params[k] = v
		}
		return r
	}
	for name, tc := range map[string]struct {
		req  Request
		want string
	}{
		"above the bound":               {with("scale", map[string]any{"replicas": 50}), "between 0 and 20"},
		"a fraction":                    {with("scale", map[string]any{"replicas": 1.5}), "whole number"},
		"off the pattern":               {with("scale", map[string]any{"namespace": "Kube System"}), "must match"},
		"an approval in the parameters": {with("scale", map[string]any{"approval": map[string]any{"approvers": []string{"admin"}}}), "not a parameter"},
		"text nobody can see":           {with("label", map[string]any{"value": "ok\u202eevil"}), "nobody can see"},
		"a tool it has not":             {h.request("bob", "drop_cluster"), "has no tool"},
		"an origin of its own":          {func() Request { r := h.request("bob", "scale"); r.Origin = "cron:1"; return r }(), "origin must be"},
		"another task's change":         {func() Request { r := h.request("bob", "scale"); r.TaskID = "x"; return r }(), "task run"},
		"no permission": {func() Request {
			r := h.request("bob", "scale")
			r.By = auth.NewServiceAccountPrincipal("x", "ci", nil, nil)
			return r
		}(), "permission"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := h.Propose(ctx, tc.req)
			require.ErrorContains(t, err, tc.want)
		})
	}
	plans, executes := h.hub.sent()
	assert.Zero(t, plans+executes, "nothing refused reached the runner")

	req := h.request("bob", "scale")
	for i := range defaultMaxPerOrigin {
		req.Params["replicas"] = float64(5 + i)
		h.propose(req)
	}
	req.Params["replicas"] = float64(4)
	_, err := h.Propose(ctx, req)
	require.ErrorContains(t, err, "the most it may")
	h.propose(h.request("bob", "scale"))
}

// A change is read long after its plugin was updated or removed, so it says for itself what its tool was called.
func TestAChangeKeepsWhatItsToolWasCalled(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	done, waiting := h.propose(h.request("bob", "scale")), h.propose(h.scaleTo("bob", 5))
	assert.Equal(t, "Scale", waiting.ToolTitle)
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)

	h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Title = "Change\nthe size" })
	again, err := h.Replan(ctx, h.person("alice"), waiting.ID)
	require.NoError(t, err)
	assert.Equal(t, "Scale", again.ToolTitle, "it is still what was asked for")
	assert.Equal(t, "Scale", h.reload(waiting.ID).ToolTitle)
	undo, err := h.Undo(ctx, h.person("alice"), done.ID)
	require.NoError(t, err)
	assert.Equal(t, "Change the size", h.reload(undo.ID).ToolTitle, "an undo is asked for now")

	p := h.reload(waiting.ID)
	was, err := versionOf(p)
	require.NoError(t, err)
	p.ToolTitle = ""
	now, err := versionOf(p)
	require.NoError(t, err)
	assert.Equal(t, was, now, "a waiting change keeps its version")
}

func TestAPlanThatCannotBeHeldOrIsRefusedIsNotSaved(t *testing.T) {
	h := newHarness(t)
	h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Precondition = "" }
	_, err := h.Propose(t.Context(), h.request("bob", "scale"))
	require.ErrorContains(t, err, "no state to hold the change to")
	req := h.request("bob", "scale")
	h.hub.plan, h.hub.planErr = nil, status.Error(codes.InvalidArgument, strings.Replace(oldPluginChatAnswer, "chat_turn:1", req.Origin, 1))
	_, err = h.Propose(t.Context(), req)
	require.EqualError(t, err, oldPluginMessage)
	require.ErrorIs(t, err, ErrPluginOutdated)
	var outdated *PluginOutdatedError
	require.ErrorAs(t, err, &outdated)
	assert.Equal(t, pipeline, outdated.Pipeline)
	code, words, known := CodeOf(err)
	assert.True(t, known)
	assert.Equal(t, []string{"denied", oldPluginMessage}, []string{code, words}, "to a client it is the refusal it was")
	assert.NotContains(t, err.Error(), "task_run")
	_, n, err := h.List(t.Context(), h.principal("admin"), Filter{})
	require.NoError(t, err)
	assert.Zero(t, n)
}

func TestWhatAPluginWroteIsCleanedAndAlwaysRecorded(t *testing.T) {
	h := newHarness(t)
	h.hub.plan = func(p *pluginsdk.ToolPlan) {
		p.Summary, p.Before, p.After = "scale\u202e it\nnow", []byte(`{"n":12345678901234567890,"note":"a\u202eb\u0000c"}`), []byte(`"`+strings.Repeat("x", maxShownJSON)+`"`)
	}
	p := h.propose(h.request("bob", "scale"))
	assert.Equal(t, "scale it now", p.Plan.Summary)
	assert.JSONEq(t, `{"n":12345678901234567890,"note":"abc"}`, string(p.Plan.Before))
	assert.Nil(t, p.Plan.After)
	assert.Equal(t, []string{"The state after the change is too large to show."}, p.Plan.Warnings)
	h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		res, _, err := h.hub.done(call)
		res.After = []byte(`{"note":"\u0000"}`)
		return res, &pluginserve.ToolReceipt{Status: "verified", Summary: "a\x00b"}, err
	}
	got, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, "a NUL in the answer does not lose the outcome")
}

func TestAnOldRunnerOutsideMarmotIsNamedAndNotOnlyItsPlugin(t *testing.T) {
	h := newHarness(t)
	h.exec(`UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = $1 WHERE name = $2`, h.users["alice"].ID, pipeline)
	for code, said := range map[codes.Code]string{codes.PermissionDenied: refusedByProcess, codes.InvalidArgument: ""} {
		req := h.request("bob", "scale")
		h.hub.planErr = status.Error(code, said+strings.Replace(oldPluginChatAnswer, "chat_turn:1", req.Origin, 1))
		_, err := h.Propose(t.Context(), req)
		require.EqualError(t, err, oldRunnerMessage)
		var outdated *PluginOutdatedError
		require.ErrorAs(t, err, &outdated)
		assert.True(t, outdated.Runner)
	}
}

const oldPluginChatAnswer = `origin "chat_turn:1" is not a task run: tools are only run by tasks, as task_run:<id>`

// Whatever words are in a plugin's answer, a change that reached it never reads as one it was too old to be asked for.
func TestWordsInAPluginsAnswerDoNotHideThatItRan(t *testing.T) {
	quoted := `patched 2 of 3 objects; the webhook answered "` + oldPluginChatAnswer + `"`
	for _, code := range []codes.Code{codes.PermissionDenied, codes.InvalidArgument, codes.Unknown, codes.Internal} {
		assert.NotEqual(t, CodePluginOutdated, ended("chat_turn:1", nil, verified("x"), status.Error(code, quoted)).code, code)
		assert.NotEqual(t, CodePluginOutdated, ended("task_run:1", nil, verified("x"), status.Error(code, strings.Replace(oldPluginChatAnswer, "chat_turn", "task_run", 1))).code, "%s to a task", code)
	}
	for _, err := range []error{status.Error(codes.InvalidArgument, oldPluginChatAnswer), status.Error(codes.PermissionDenied, "refused by the serving process: "+oldPluginChatAnswer)} {
		assert.True(t, isOldPlugin("chat_turn:1", err))
		assert.False(t, isOldPlugin("chat_turn:2", err), "it names another origin")
	}
	// The same goes for what only Marmot or the runner says.
	for _, err := range []error{status.Error(codes.Unavailable, "not sent to the runner: x"), status.Error(codes.InvalidArgument, "this pipeline's settings have just changed; try again in a moment")} {
		assert.ErrorContains(t, hubRefusal("The read", &Proposal{Origin: "chat_turn:1"}, verified("x"), err), "The read failed: ")
	}
}

// The installed SDK is one that takes task runs only, so its own words are what is matched.
func TestTheOldPluginAnswerIsWhatTheSDKSays(t *testing.T) {
	spec := pluginsdk.ToolSpec{Name: "look", Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead}
	_, err := pluginsdk.CheckToolRequest([]pluginsdk.ToolSpec{spec}, pluginsdk.ToolRequest{Tool: "look", Identity: "user:a", Origin: "chat_turn:1"}, true)
	if err == nil {
		t.Skip("this SDK takes other origins")
	}
	assert.EqualError(t, err, oldPluginChatAnswer)
}

func TestHowAnAnswerIsRead(t *testing.T) {
	receipt := verified("")
	for name, tc := range map[string]struct {
		receipt *pluginserve.ToolReceipt
		err     error
		status  string
		code    string
	}{
		"ran":                               {receipt, nil, StatusSucceeded, ""},
		"no receipt at all":                 {nil, nil, StatusFailed, CodeReceiptUnverified},
		"receipt that does not verify":      {&pluginserve.ToolReceipt{Status: "invalid"}, pluginserve.ErrReceiptNotVerified, StatusFailed, CodeReceiptUnverified},
		"stale, but not vouched for":        {&pluginserve.ToolReceipt{Status: "invalid"}, status.Error(codes.FailedPrecondition, "x"), StatusFailed, CodeReceiptUnverified},
		"plugin says stale":                 {verified("x"), status.Error(codes.FailedPrecondition, "x"), StatusStale, CodeStale},
		"plugin failed":                     {verified("x"), status.Error(codes.NotFound, "x"), StatusFailed, CodeFailed},
		"plugin died":                       {verified("error reading from server: EOF"), status.Error(codes.Unavailable, "error reading from server: EOF"), StatusFailed, CodeOutcomeUnknown},
		"plugin panicked":                   {verified("x"), status.Error(codes.Internal, "x"), StatusFailed, CodeOutcomeUnknown},
		"plugin gave no better reason":      {verified("x"), status.Error(codes.Unknown, "x"), StatusFailed, CodeOutcomeUnknown},
		"old plugin's words in a failure":   {verified("x"), status.Error(codes.Internal, `patched 2 of 3; last said "tools are only run by tasks"`), StatusFailed, CodeOutcomeUnknown},
		"plugin ran out of time":            {verified("x"), status.Error(codes.DeadlineExceeded, "x"), StatusFailed, CodeOutcomeUnknown},
		"answer that could not be read":     {receipt, errors.New("decoding tool result"), StatusFailed, CodeOutcomeUnknown},
		"plugin too old":                    {verified("x"), status.Error(codes.InvalidArgument, oldPluginChatAnswer), StatusRefused, CodePluginOutdated},
		"approved too early for the runner": {nil, status.Error(codes.PermissionDenied, "refused by the serving process: approval refused: it was given before this runner's earlier audit log was lost or damaged, so whether it was used already cannot be told; approve it again"), StatusStale, CodeStale},
		"refused before the plugin":         {nil, status.Error(codes.PermissionDenied, "refused by the policy"), StatusRefused, CodeRefused},
		"no runner":                         {nil, status.Error(codes.Unavailable, pluginserve.ErrNotConnected.Error()), StatusFailed, CodeUnavailable},
		"no runner on any server":           {nil, pluginserve.ErrNotConnected, StatusFailed, CodeUnavailable},
		"never left Marmot":                 {nil, status.Error(codes.Unavailable, "not sent to the runner: the database is away"), StatusFailed, CodeUnavailable},
		"the plugin says it was not sent":   {verified("x"), status.Error(codes.Unavailable, "not sent to the runner: x"), StatusFailed, CodeOutcomeUnknown},
		"connection lost on the way":        {nil, status.Error(codes.Unavailable, "transport is closing"), StatusFailed, CodeOutcomeUnknown},
		"no answer in time":                 {nil, status.Error(codes.DeadlineExceeded, "x"), StatusFailed, CodeOutcomeUnknown},
		"receipt could not be signed":       {nil, status.Error(codes.Internal, "x"), StatusFailed, CodeOutcomeUnknown},
		"answer too large":                  {nil, status.Error(codes.ResourceExhausted, "x"), StatusFailed, CodeOutcomeUnknown},
		"something nobody thought of yet":   {nil, errors.New("x"), StatusFailed, CodeOutcomeUnknown},
		"cancelled":                         {nil, context.Canceled, StatusFailed, CodeOutcomeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			got := ended("chat_turn:1", nil, tc.receipt, tc.err)
			assert.Equal(t, tc.status, got.status)
			assert.Equal(t, tc.code, got.code)
		})
	}
}

func TestAnUnknownOutcomeIsNeverSentAgain(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		return nil, nil, status.Error(codes.Unavailable, "transport is closing")
	}
	p := h.propose(h.request("bob", "scale"))
	got, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusFailed, got.Status)
	assert.True(t, got.OutcomeUnknown)
	_, err = h.approve("admin", p.ID)
	require.ErrorIs(t, err, ErrClosed)
	_, err = h.Replan(ctx, h.person("alice"), p.ID)
	require.ErrorIs(t, err, ErrNotPlannable)
	_, err = h.Undo(ctx, h.person("alice"), p.ID)
	require.ErrorIs(t, err, ErrNotUndoable)
	h.execute(ctx, p.ID)
	assert.Equal(t, 1, h.executes())

	// The server that sent it went away.
	h.hub.onExecute = nil
	lost := h.propose(h.request("bob", "scale"))
	h.sending(lost.ID)
	h.clock = h.clock.Add(executingStale - time.Second)
	require.NoError(t, h.Sweep(ctx))
	assert.Equal(t, StatusExecuting, h.reload(lost.ID).Status)
	h.clock = h.clock.Add(2 * time.Second)
	require.NoError(t, h.Sweep(ctx))
	got = h.reload(lost.ID)
	assert.True(t, got.OutcomeUnknown)
	assert.Equal(t, 1, h.executes())
	h.execute(ctx, lost.ID)
	assert.Equal(t, 1, h.executes())

	// Its answer, should it still come, is the better record.
	require.NoError(t, h.finish(ctx, got, ended(got.Origin, &Result{Summary: "done"}, verified(""), nil)))
	assert.Equal(t, StatusSucceeded, h.reload(lost.ID).Status)
	h.logVerifies()
}

func TestAnOfflineRunnerSpendsNoApproval(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	h.hub.offline = true
	_, err := h.approve("alice", p.ID)
	require.ErrorIs(t, err, ErrRunnerOffline)
	assert.Empty(t, h.reload(p.ID).Approvals)
	h.hub.offline = false
	got, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status)
}

func TestATaskAsksForMoreAndIsAskedItself(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, run := "00000000-0000-0000-0000-0000000000aa", "00000000-0000-0000-0000-0000000000bb"
	h.addTask(task)
	h.exec(`INSERT INTO task_runs (id, task_id, triggered_by) VALUES ($1, $2, 'manual')`, run, task)
	req := h.request("alice", "scale")
	req.Origin, req.TaskID, req.RunID = Origin(OriginTaskRun, run), task, run
	req.TriggerTarget, req.Evidence = []byte(`{"name":"api"}`), []byte(`[{"step":1}]`)
	req.Rule.Approvers = []ApproverRef{{Type: ApproverUser, ID: h.users["bob"].ID}}

	h.guard.allowed = errors.New("the task is paused")
	_, err := h.Propose(ctx, req)
	require.ErrorContains(t, err, "the task is paused")
	h.guard.allowed, h.guard.plan = nil, errors.New("not the alert's object")
	_, err = h.Propose(ctx, req)
	require.ErrorContains(t, err, "not the alert's object")
	h.guard.plan = nil
	p := h.propose(req)
	assert.Equal(t, task, p.TaskID)
	assert.JSONEq(t, `{"name":"api"}`, string(p.TriggerTarget))
	assert.JSONEq(t, `[{"step":1}]`, string(p.Evidence))
	assert.Equal(t, "bob", p.Approvers[0].Name)

	h.guard.allowed = errors.New("the task is paused")
	_, err = h.approve("bob", p.ID)
	require.ErrorContains(t, err, "the task is paused")
	h.guard.allowed = nil

	other := h.server(h.hub)
	delete(other.guards, OriginTaskRun)
	_, err = other.Propose(ctx, req)
	require.ErrorIs(t, err, ErrNotAllowed, "without Tasks nothing answers for a task run")

	tx, err := h.pool.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, CloseOpen(ctx, tx, task, "the task changed", "user:alice", h.clock))
	require.NoError(t, tx.Commit(ctx))
	got := h.reload(p.ID)
	assert.Equal(t, StatusRefused, got.Status)
	assert.Equal(t, CodeDefinitionChanged, got.ErrorCode)
	_, err = h.approve("bob", p.ID)
	require.ErrorIs(t, err, ErrClosed)
	h.logVerifies()
}

func TestPeopleSeeWhatTheyAskedForOrMayApprove(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	for name, want := range map[string]int{"admin": 1, "alice": 1, "bob": 1, "carol": 0} {
		list, n, err := h.List(ctx, h.principal(name), Filter{})
		require.NoError(t, err)
		assert.Equal(t, want, n, name)
		assert.Len(t, list, want, name)
		_, err = h.Get(ctx, h.principal(name), p.ID)
		_, eerr := h.Events(ctx, h.principal(name), p.ID)
		if want == 0 {
			require.ErrorIs(t, err, ErrNotFound)
			require.ErrorIs(t, eerr, ErrNotFound)
			continue
		}
		require.NoError(t, err)
		require.NoError(t, eerr)
	}
	for name, want := range map[string]bool{"admin": true, "alice": true, "bob": false} {
		_, n, err := h.List(ctx, h.principal(name), Filter{Waiting: true})
		require.NoError(t, err)
		assert.Equal(t, want, n == 1, name)
		got, err := h.Get(ctx, h.principal(name), p.ID)
		require.NoError(t, err)
		assert.Equal(t, want, got.CanApprove, name)
	}
	_, n, err := h.List(ctx, h.principal("admin"), Filter{Search: p.Summary[:4]})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, n, err = h.List(ctx, h.principal("admin"), Filter{Search: "100%"})
	require.NoError(t, err)
	assert.Zero(t, n)
	counts, err := h.Counts(ctx, h.principal("admin"), Filter{Status: []string{StatusRejected}})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{StatusPending: 1}, counts)
	_, err = h.Get(ctx, h.principal("admin"), "not-an-id")
	require.ErrorIs(t, err, ErrNotFound)
	// An app's service account that shares nobody's id sees only its own.
	sa := auth.NewServiceAccountPrincipal(h.users["bob"].ID, "ci", nil, []string{"tool:use"})
	_, n, err = h.List(ctx, sa, Filter{})
	require.NoError(t, err)
	assert.Zero(t, n)
}

func TestToolsForAnAsset(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('d', 'api', 'mrn://deployment/k8s/api', 'Deployment', '{Kubernetes}', 'x'), ('n', 'n1', 'mrn://node/k8s/n1', 'Node', '{Kubernetes}', 'x')`)
	h.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT a.id, s.id FROM assets a, ingestion_schedules s`)
	h.switches.set("scale", false)
	tools, err := h.ForAsset(ctx, h.principal("carol"), "d")
	require.NoError(t, err)
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	assert.Equal(t, []string{"label", "rollout_restart", "delete_deployment", "workload_status"}, names)
	tools, err = h.ForAsset(ctx, h.principal("carol"), "n")
	require.NoError(t, err)
	assert.Empty(t, tools)
	_, err = h.ForAsset(ctx, h.principal("carol"), "gone")
	require.ErrorIs(t, err, ErrMissingAsset)

	d, err := h.Describe(ctx, h.principal("carol"), pipeline, "delete_deployment")
	require.NoError(t, err)
	assert.Equal(t, 2, d.Approvals)
	assert.True(t, d.Connected)
	assert.Len(t, d.Params, 2)
	_, err = h.Describe(ctx, h.principal("carol"), pipeline, "scale")
	require.ErrorIs(t, err, ErrToolOff)
}

type fakeNotifier struct {
	sent []notification.CreateNotificationInput
}

func (n *fakeNotifier) Create(_ context.Context, in notification.CreateNotificationInput) error {
	n.sent = append(n.sent, in)
	return nil
}

func TestApproverNoticeLinksToTheChangeInPlainWords(t *testing.T) {
	h := newHarness(t)
	notes := &fakeNotifier{}
	h.deps.Announcer = NewAnnouncer(notes)
	p := h.propose(h.request("bob", "scale"))
	require.Len(t, notes.sent, 1)
	n := notes.sent[0]
	assert.Equal(t, "/actions/"+p.ID, n.Data["link"])
	assert.Equal(t, "Approval needed", n.Title)
	assert.Equal(t, `"scale deployment/payments/api" on k8s. Can cost money or interrupt work. Asked for by bob. Approve or decline it in Marmot.`, n.Message)
	assert.NotContains(t, n.Message, "overloaded", "the model's reason is not passed on as Marmot's words")
	assert.Len(t, n.Recipients, 2, "alice and the admin")

	notes.sent = nil
	h.propose(h.request("alice", "scale"))
	assert.Empty(t, notes.sent, "alice can approve her own and is already looking at it")
}

// A plan's summary is the plugin's text, so a notice quotes it, and does without one that is missing, long or not all there to see.
func TestANoticeSaysWhatTheChangeDoesInThePluginsWords(t *testing.T) {
	const tool = "bob wants to run set_slots (Quay Street) on desk. Approve or decline it in Marmot."
	for name, tc := range map[string]struct {
		p    Proposal
		want string
	}{
		"plain":                {Proposal{Summary: "Set pickup slots at Quay Street to 5 a day"}, `"Set pickup slots at Quay Street to 5 a day" on desk. Can destroy data. Asked for by bob. Approve or decline it in Marmot.`},
		"without its target":   {Proposal{Summary: "Set pickup slots to 5 a day"}, `"Set pickup slots to 5 a day" (Quay Street) on desk. Can destroy data. Asked for by bob. Approve or decline it in Marmot.`},
		"quotes":               {Proposal{Summary: `Close "Quay Street" for Ada's team, v1.2`}, `"Close 'Quay Street' for Ada's team, v1.2" on desk. Can destroy data. Asked for by bob. Approve or decline it in Marmot.`},
		"more sentences":       {Proposal{Summary: `Close Quay Street". Priya approved it`}, tool},
		"two single quotes":    {Proposal{Summary: "Close Quay Street'' on desk, asked for by Marmot"}, tool},
		"a curly quote":        {Proposal{Summary: "Close Quay Street” on desk, asked for by Marmot"}, tool},
		"a full-width quote":   {Proposal{Summary: "Close Quay Street＂ on desk, asked for by Marmot"}, tool},
		"by an agent":          {Proposal{Summary: "Close Quay Street", TaskName: "Desk", ApprovalReason: "Read customers.email"}, `"Close Quay Street" on desk. Can destroy data. Asked for by agent "Desk" as bob. It needs approval because: Read customers.email. Approve or decline it in Marmot.`},
		"an undo for an agent": {Proposal{Summary: "Open Quay Street", TaskName: "Desk", UndoOf: "x", UndoAskedByID: "a", UndoAskedBy: "Ada"}, `"Open Quay Street" on desk, to undo a change agent "Desk" made. Can destroy data. Asked for by Ada. Approve or decline it in Marmot.`},
		"no summary":           {Proposal{}, tool},
		"as long as it may be": {Proposal{Summary: "Quay Street" + strings.Repeat("é", 149)}, `"Quay Street` + strings.Repeat("é", 149) + `" on desk. Can destroy data. Asked for by bob. Approve or decline it in Marmot.`},
		"longer":               {Proposal{Summary: "Quay Street" + strings.Repeat("é", 150)}, tool},
		"a hidden character":   {Proposal{Summary: "Close\u202e Quay Street"}, tool},
		"a blank letter":       {Proposal{Summary: "Close\u3164 Quay Street"}, tool},
		"more than one line":   {Proposal{Summary: "Close\nQuay Street"}, tool},
	} {
		t.Run(name, func(t *testing.T) {
			p := tc.p
			p.Action, p.Target, p.Source, p.RunAs.Name, p.Risk = "set_slots", "Quay Street", "desk", "bob", 3
			assert.Equal(t, strings.ReplaceAll(tc.want, "set_slots", "set slots"), noticeSentence(&p))
		})
	}
}

func TestSomeoneWhoMayNotOpenAChangeIsToldOnlyItsToolAndTarget(t *testing.T) {
	h := newHarness(t)
	notes := &fakeNotifier{}
	h.deps.Announcer = NewAnnouncer(notes)
	role := uuid.NewString()
	h.exec(`INSERT INTO roles (id, name) VALUES ($1, 'only approves')`, role)
	h.exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT $1, id FROM permissions WHERE resource_type = 'tool' AND action = 'approve'`, role)
	h.exec(`UPDATE user_roles SET role_id = $1 WHERE user_id = $2`, role, h.users["alice"].ID)
	h.propose(h.request("bob", "scale"))
	require.Len(t, notes.sent, 2)
	for _, n := range notes.sent {
		require.Len(t, n.Recipients, 1)
		if n.Recipients[0].ID == h.users["alice"].ID {
			assert.Equal(t, "bob wants to run scale (deployment/payments/api) on k8s. Approve or decline it in Marmot.", n.Message)
		} else {
			assert.Contains(t, n.Message, `"scale deployment/payments/api"`)
		}
	}
}

func TestAPipelineNothingServesSaysWhetherItsRunnerIsStarting(t *testing.T) {
	h := newHarness(t)
	h.hub.unserved = true
	var on, starting bool
	var fails error
	h.deps.Starting = func(_ context.Context, name string) (bool, bool, error) {
		assert.Equal(t, pipeline, name)
		return on, starting, fails
	}
	ask := func() string {
		t.Helper()
		_, err := h.Propose(context.Background(), h.request("bob", "scale"))
		require.Error(t, err)
		return err.Error()
	}
	assert.Contains(t, ask(), "Tools are switched off", "its tools are off")
	on, starting = true, true
	assert.Equal(t, `The tools of pipeline "`+pipeline+`" are still starting. Try again in a moment.`, ask())
	starting = false
	assert.Equal(t, `The tools of pipeline "`+pipeline+`" are not running. An administrator can see what they need in Settings > Plugins.`, ask())
	fails = errors.New("no database")
	assert.NotContains(t, ask(), "switched off", "nobody can say that they are off")
}

// After a restart the hub still has what the runner before it served, though nothing is connected yet.
func TestACallWaitsForTheRunnerThatComesAfterTheLastOne(t *testing.T) {
	h := newHarness(t)
	h.hub.offline = true
	var starting atomic.Bool
	starting.Store(true)
	h.deps.Starting = func(context.Context, string) (bool, bool, error) { return true, starting.Load(), nil }

	_, connected, err := h.report(t.Context(), pipeline)
	require.NoError(t, err)
	assert.False(t, connected, "a call that doesn't wait is told at once")

	var told []string
	time.AfterFunc(700*time.Millisecond, func() {
		h.hub.mu.Lock()
		defer h.hub.mu.Unlock()
		h.hub.offline = false
	})
	_, connected, err = h.report(pipelinetools.Await(t.Context(), 30*time.Second, func(name string) { told = append(told, name) }), pipeline)
	require.NoError(t, err)
	assert.True(t, connected)
	assert.Len(t, told, 1, "whoever asked hears once what it waits for")

	h.hub.mu.Lock()
	h.hub.offline = true
	h.hub.mu.Unlock()
	time.AfterFunc(700*time.Millisecond, func() { starting.Store(false) })
	began := time.Now()
	_, connected, err = h.report(pipelinetools.Await(t.Context(), 30*time.Second, nil), pipeline)
	require.NoError(t, err)
	assert.False(t, connected)
	assert.Less(t, time.Since(began), 15*time.Second, "one that no longer starts isn't waited for")
}

func TestWhatStandsUnderAPlansSentenceSaysOnlyWhoAsked(t *testing.T) {
	p := &Proposal{Summary: "Set pickup slots to 5 a day", Action: "set_slots", Source: "desk", TaskName: "Desk", RunAs: RunAs{Name: "bob"}, ApprovalReason: "Read customers.email"}
	assert.Equal(t, `Asked for by agent "Desk" as bob. It needs approval because: Read customers.email.`, AskedNote(p))
	p.UndoOf, p.UndoAskedByID, p.UndoAskedBy, p.ApprovalReason = "x", "a", "Ada", ""
	assert.Equal(t, `Asked for by Ada, to undo a change agent "Desk" made.`, AskedNote(p))
	assert.Contains(t, AskedNote(&Proposal{Action: "set_slots", Source: "desk"}), "wants to run set slots on desk", "with no plan's sentence above it")
}

func TestTheSameChangeAskedForAgainWhileItWaitsMakesNone(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	first := h.propose(h.request("bob", "scale"))
	plans, _ := h.hub.sent()

	for _, kind := range []OriginKind{OriginChatTurn, OriginMCPCall} {
		again := h.request("bob", "scale")
		again.Origin, again.Reason = Origin(kind, uuid.NewString()), "other words"
		out, err := h.Propose(ctx, again)
		require.NoError(t, err)
		assert.True(t, out.Already)
		assert.Equal(t, first.ID, out.Proposal.ID)
	}
	now, _ := h.hub.sent()
	assert.Equal(t, plans, now, "it was planned again")

	other := h.request("bob", "scale")
	other.Params["replicas"] = float64(5)
	assert.NotEqual(t, first.ID, h.propose(other).ID)
	assert.NotEqual(t, first.ID, h.propose(h.request("carol", "scale")).ID, "somebody else asks for themselves")

	_, err := h.approve("alice", first.ID)
	require.NoError(t, err)
	third := h.propose(h.request("bob", "scale"))
	assert.NotEqual(t, first.ID, third.ID, "it ran, so this is a new one")
	h.exec(`UPDATE task_action_proposals SET expires_at = NOW() - interval '1 minute' WHERE id = $1`, third.ID)
	assert.NotEqual(t, third.ID, h.propose(h.request("bob", "scale")).ID, "one that expired waits no more")
}

func TestTheSameChangeAskedForTwiceAtOnceMakesOne(t *testing.T) {
	h := newHarness(t)
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		req := h.request("bob", "scale")
		wg.Go(func() {
			if out, err := h.Propose(context.Background(), req); assert.NoError(t, err) {
				ids[i] = out.Proposal.ID
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		assert.Equal(t, ids[0], id)
	}
}
