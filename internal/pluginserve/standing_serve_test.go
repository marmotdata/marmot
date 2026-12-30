package pluginserve

import (
	"context"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

const standingPolicy = `
approvals:
  trust: marmot
  max_age: 15m
  sole_admin: true
  standing: true
sources:
  SOURCE:
    tools:
      scale: {}
      rollout_restart: {}
      purge: {}
      drop: {approvals: 1}
      failover: {approvals: 1}
      read_status: {}
`

func standingSpecs() []pluginsdk.ToolSpec {
	purge, failover := dropSpec(), testToolManifest()[1]
	purge.Name, purge.Risk = "purge", pluginsdk.RiskCostly
	failover.Name, failover.Risk = "failover", pluginsdk.RiskDestructive
	return append(testToolManifest(), dropSpec(), purge, failover)
}

// sendAnyway is ExecuteTool without what Marmot itself checks, as a Marmot somebody has taken over would send it.
func (h *harness) sendAnyway(hub *Hub, on *toolServer, call ToolCall) error {
	fq, err := forwardedTool(pb.Operation_OPERATION_TOOL_EXECUTE, call, false)
	require.NoError(h.t, err)
	_, _, err = hub.tool(h.ctx, fq, Owner{Type: string(on.principal.Type()), ID: on.principal.ID()}, true)
	return err
}

func TestAStandingApprovalRunsWhereThePolicySaysSo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	specs := standingSpecs()
	with := func(old, now string) *toolServer {
		require.Contains(t, standingPolicy, old)
		return h.serveToolsWith(hub, true, strings.Replace(standingPolicy, old, now, 1), specs)
	}
	accepts := h.serveToolsWith(hub, true, standingPolicy, specs)

	ready := func(t *testing.T, on *toolServer, tool string) (ToolCall, *Approval) {
		params := map[string]any{"namespace": "payments"}
		if tool == "scale" {
			params["replicas"] = 3
		}
		call := on.call(tool, params)
		call.ManifestDigest = pluginsdk.ManifestDigest(specs)
		return on.planned(t, hub, call), standingApproval()
	}

	t.Run("once, and the log and the receipt say whose it is", func(t *testing.T) {
		for _, tool := range []string{"scale", "rollout_restart"} {
			call, a := ready(t, accepts, tool)
			require.NoError(t, hub.SignApproval(call, a))
			call.Approval = a
			_, receipt, err := hub.ExecuteTool(h.ctx, call)
			require.NoError(t, err)
			require.True(t, receipt.Verified(), receipt.Problem)
			assert.Equal(t, ApprovalRuleStanding, receipt.ApprovalRule)
			require.NotNil(t, receipt.Standing)
			assert.Equal(t, a.Standing.RuleID, receipt.Standing.RuleID)
			assert.Equal(t, a.Standing.Target, receipt.Standing.Target)
			assert.True(t, a.Standing.Until.Equal(receipt.Standing.Until))
			require.Len(t, receipt.Approvers, 1)
			assert.Equal(t, "alice", receipt.Approvers[0].Name)
			assert.True(t, a.Approvers[0].ApprovedAt.Equal(receipt.Approvers[0].ApprovedAt), "when she agreed, not when it was used")
			entries := readAuditLog(t, accepts.auditPath)
			for i, event := range []string{AuditToolIntent, AuditToolExecute} {
				e := entries[len(entries)-2+i]
				assert.Equal(t, event, e.Event)
				assert.Equal(t, ApprovalRuleStanding, e.ApprovalRule)
				assert.Equal(t, a.Standing.RuleID, e.StandingRule)
				assert.Equal(t, a.Standing.Target, e.Target)
			}
			_, _, err = hub.ExecuteTool(h.ctx, call)
			require.ErrorContains(t, err, "already been used")
		}
	})

	for name, tc := range map[string]struct {
		on     *toolServer
		tool   string
		change func(*Approval)
		after  func(*Approval)
		want   string
	}{
		"where the policy does not say so":              {on: with("  standing: true\n", ""), want: "does not accept those"},
		"for a tool that cannot be undone":              {tool: "purge", want: "each time"},
		"for the highest risk":                          {tool: "drop", want: "each time"},
		"for the highest risk that mends itself":        {tool: "failover", want: "each time"},
		"where two people are wanted":                   {on: with("scale: {}", "scale: {approvals: 2}"), want: "wants 2 people"},
		"of someone the tool's rule leaves out":         {on: with("scale: {}", "scale: {approvers: [bob]}"), want: "the approval has 0"},
		"for another version":                           {change: func(a *Approval) { a.Standing.ToolVersion = 2 }, want: "for version 2 of the tool"},
		"for another target":                            {change: func(a *Approval) { a.Standing.Target = "deployment/checkout/api" }, want: `this would change "deployment/payments/api"`},
		"for a target that looks the same":              {change: func(a *Approval) { a.Standing.Target += " " }, want: "this would change"},
		"for all targets":                               {change: func(a *Approval) { a.Standing.Target = "*" }, want: "this would change"},
		"signed in the future":                          {change: func(a *Approval) { a.Standing.SignedAt = time.Now().Add(time.Hour) }, want: "signed in the future"},
		"beyond max_age":                                {change: func(a *Approval) { a.ExpiresAt = a.ExpiresAt.Add(time.Hour) }, want: "max_age"},
		"whose target was changed after it was signed":  {after: func(a *Approval) { a.Standing.Target = "deployment/checkout/api" }, want: "not signed by Marmot"},
		"whose date was changed after it was signed":    {after: func(a *Approval) { a.Standing.Until = a.Standing.Until.Add(time.Hour) }, want: "not signed by Marmot"},
		"whose version was changed after it was signed": {after: func(a *Approval) { a.Standing.ToolVersion = 5 }, want: "not signed by Marmot"},
		"whose setter was changed after it was signed":  {after: func(a *Approval) { a.Approvers[0].UserID = bob.id }, want: "not signed by Marmot"},
		"passed off as one for this very change":        {after: func(a *Approval) { a.Rule, a.Standing = "", nil }, want: "not signed by Marmot"},
	} {
		t.Run("not "+name, func(t *testing.T) {
			on := tc.on
			if on == nil {
				on = accepts
			}
			if tc.tool == "" {
				tc.tool = "scale"
			}
			call, a := ready(t, on, tc.tool)
			if tc.change != nil {
				tc.change(a)
			}
			require.NoError(t, hub.SignApproval(call, a))
			if tc.after != nil {
				tc.after(a)
			}
			call.Approval = a
			_, before := on.runner.calls()
			err := h.sendAnyway(hub, on, call)
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			require.ErrorContains(t, err, tc.want)
			_, executes := on.runner.calls()
			assert.Equal(t, before, executes)
			entries := readAuditLog(t, on.auditPath)
			assert.Equal(t, AuditRefused, entries[len(entries)-1].Event)
		})
	}

	t.Run("Marmot sends none to a runner that does not say it takes them", func(t *testing.T) {
		off := with("  standing: true\n", "")
		call, a := ready(t, off, "scale")
		require.NoError(t, hub.SignApproval(call, a))
		call.Approval = a
		lines := len(readAuditLog(t, off.auditPath))
		_, _, err := hub.ExecuteTool(h.ctx, call)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		require.ErrorContains(t, err, "takes no standing approvals")
		assert.Len(t, readAuditLog(t, off.auditPath), lines)

		call.Approval = approve(t, hub, call, 5*time.Minute, alice)
		_, _, err = hub.ExecuteTool(h.ctx, call)
		require.NoError(t, err, "a person's own approval still does")
	})

	t.Run("stopped while the plugin is asked for the target, nothing runs", func(t *testing.T) {
		on := h.serveToolsWith(hub, true, standingPolicy, specs)
		call, a := ready(t, on, "scale")
		require.NoError(t, hub.SignApproval(call, a))
		call.Approval = a
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		on.runner.during = func(running context.Context, _ string) { cancel(); <-running.Done() }
		_, _, err := hub.ExecuteTool(ctx, call)
		assert.Equal(t, codes.Canceled, status.Code(err))
		// Marmot is done with the call before the runner has written it down.
		require.Eventually(t, func() bool {
			entries := readAuditLog(t, on.auditPath)
			return entries[len(entries)-1].Event == AuditRefused
		}, 5*time.Second, 10*time.Millisecond)
		_, executes := on.runner.calls()
		assert.Zero(t, executes)
	})
}

// After an audit log was lost, what counts for a standing approval is when Marmot applied it, not when somebody gave it.
func TestAStandingApprovalOutlivesALostAuditLog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	lost := time.Now().Add(-time.Hour)
	on := h.serveToolsWith(hub, true, standingPolicy, standingSpecs(), func(o *ServeOptions) { o.ApprovedAfter = lost })
	send := func(signedAt time.Time) error {
		call := on.call("rollout_restart", map[string]any{"namespace": "payments"})
		call.ManifestDigest = pluginsdk.ManifestDigest(standingSpecs())
		call = on.planned(t, hub, call)
		a := standingApproval()
		a.Standing.SignedAt = signedAt
		require.NoError(t, hub.SignApproval(call, a))
		call.Approval = a
		_, _, err := hub.ExecuteTool(h.ctx, call)
		return err
	}
	require.NoError(t, send(time.Now()))
	assert.True(t, IsApprovedTooEarly(send(lost.Add(-time.Minute))))
}

func TestAStandingApprovalEndsOnItsDate(t *testing.T) {
	ap := &ApprovalsPolicy{Trust: ApprovalTrustMarmot, MaxAge: 15 * time.Minute, Standing: true}
	need := approvalNeed{required: 1, standable: true, version: 1}
	a := standingApproval()
	a.Standing.Until = a.ExpiresAt
	require.NoError(t, ap.acceptsStanding(a, need, a.Standing.SignedAt))
	require.NoError(t, ap.acceptsStanding(a, need, a.Standing.Until))
	require.ErrorContains(t, ap.acceptsStanding(a, need, a.Standing.Until.Add(time.Second)), "ended")
	require.ErrorContains(t, ap.acceptsStanding(a, need, a.Standing.SignedAt.Add(-time.Hour)), "in the future", "this process's clock was put back")
}

func TestOnlyToolsKnownToBeSafeEnoughRunOnAStandingApproval(t *testing.T) {
	for _, risk := range []pluginsdk.RiskTier{-1, 0, 1, 2, 3, 4} {
		for _, r := range []pluginsdk.Reversibility{"", "reversible", "self_healing", "irreversible", "read_only", "mostly"} {
			want := (risk == 1 || risk == 2) && (r == "reversible" || r == "self_healing")
			assert.Equal(t, want, mayStand(pluginsdk.ToolSpec{Risk: risk, Reversibility: r}), "%d %s", risk, r)
		}
	}
}

func TestThePolicyKeyForStandingApprovals(t *testing.T) {
	p, err := effective(t, 2, DefaultLocalPolicy)
	require.NoError(t, err)
	assert.True(t, p.Approvals.Standing, "the file Marmot writes says so")
	assert.True(t, p.summarise("prod cluster", true, localSpecs).Standing)
	p, err = effective(t, 2, "")
	require.NoError(t, err)
	assert.False(t, p.Approvals.Standing, "a file that does not say so does not")
}
