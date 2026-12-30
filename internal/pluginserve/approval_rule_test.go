package pluginserve

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	gproto "google.golang.org/protobuf/proto"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

func TestAnApprovalWithNoRuleIsSignedAsBefore(t *testing.T) {
	approvers := []Approver{{UserID: alice.id, Name: "alice", ApprovedAt: time.Unix(1000, 0)}}
	digest := []byte("digest")
	plain := ApprovalSignedMessage(digest, approvers)
	assert.Equal(t, plain, ApprovalSignedMessageUnder("", digest, approvers))
	assert.Equal(t, append(append([]byte{}, plain...), "\x00\x00\x00\x0asole_admin"...), ApprovalSignedMessageUnder(ApprovalRuleSoleAdmin, digest, approvers))
}

func TestApprovalRulesAreKnownAndNameOnePerson(t *testing.T) {
	hub := &Hub{keyring: newTestKeyring(t)}
	call := (&toolServer{source: "s"}).call("scale", map[string]any{"namespace": "payments", "replicas": 3})
	call.Request.Precondition = "1"
	one := Approver{UserID: alice.id, Name: "alice", ApprovedAt: time.Now()}
	two := Approver{UserID: bob.id, Name: "bob", ApprovedAt: time.Now()}
	for name, tc := range map[string]struct {
		rule      string
		approvers []Approver
		want      string
	}{
		"unknown":    {"because", []Approver{one}, "not known"},
		"two people": {ApprovalRuleSoleAdmin, []Approver{one, two}, "exactly one"},
	} {
		t.Run(name, func(t *testing.T) {
			a := &Approval{ExpiresAt: time.Now().Add(time.Minute), Approvers: tc.approvers, Rule: tc.rule}
			require.ErrorContains(t, hub.SignApproval(call, a), tc.want)
			a.Signature = []byte("x")
			_, err := encodeApproval(a)
			require.ErrorContains(t, err, tc.want)
		})
	}
	a := &Approval{ExpiresAt: time.Now().Add(time.Minute), Approvers: []Approver{one}, Rule: ApprovalRuleSoleAdmin}
	require.NoError(t, hub.SignApproval(call, a))
	data, err := encodeApproval(a)
	require.NoError(t, err)
	var msg pb.Approval
	require.NoError(t, gproto.Unmarshal(data, &msg))
	assert.Equal(t, ApprovalRuleSoleAdmin, msg.Rule)
}

// dropSpec is a tool of the highest risk.
func dropSpec() pluginsdk.ToolSpec {
	return pluginsdk.ToolSpec{
		Name: "drop", Version: 1, Title: "Drop", Description: "Deletes a deployment",
		Targets:       []pluginsdk.TargetKind{"test/deployment"},
		Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskDestructive,
		Params: []pluginsdk.ToolParam{{Name: "namespace", Description: "Namespace", Type: pluginsdk.ParamString, Required: true, MaxLength: 63}},
	}
}

const soleAdminPolicy = `
approvals:
  trust: marmot
  max_age: 15m
  sole_admin: true
sources:
  SOURCE:
    tools:
      drop: {approvals: 2}
      scale: {approvals: 2}
      rollout_restart: {}
`

func TestASoleAdminsApprovalIsAcceptedOnlyAsSignedAndAllowed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	specs := append(testToolManifest(), dropSpec())
	accepts := h.serveToolsWith(hub, true, soleAdminPolicy, specs)
	strict := h.serveToolsWith(hub, true, strings.Replace(soleAdminPolicy, "  sole_admin: true\n", "", 1), specs)
	named := h.serveToolsWith(hub, true, strings.Replace(soleAdminPolicy, "drop: {approvals: 2}", "drop: {approvals: 2, approvers: [bob, carol]}", 1), specs)
	drop, restart := map[string]any{"namespace": "payments"}, map[string]any{"namespace": "payments"}
	scale := map[string]any{"namespace": "payments", "replicas": 3}

	served, _, err := hub.ServedTools(h.ctx, accepts.source)
	require.NoError(t, err)
	assert.True(t, served.Policy.SoleAdmin)
	served, _, err = hub.ServedTools(h.ctx, strict.source)
	require.NoError(t, err)
	assert.False(t, served.Policy.SoleAdmin, "a policy that does not say so does not accept one")

	ready := func(t *testing.T, on *toolServer, tool string, params map[string]any) ToolCall {
		call := on.call(tool, params)
		call.ManifestDigest = pluginsdk.ManifestDigest(specs)
		return on.planned(t, hub, call)
	}
	// signed approves call under rule with Marmot's own key, whatever the rule is.
	signed := func(t *testing.T, call ToolCall, rule string, ttl time.Duration, people ...testApprover) *Approval {
		t.Helper()
		a := &Approval{ExpiresAt: time.Now().Add(ttl).Truncate(time.Second), Approvers: approversOf(people), Rule: rule}
		subject, err := ApprovalSubjectFor(call, a.ExpiresAt)
		require.NoError(t, err)
		digest, err := ApprovalDigest(subject)
		require.NoError(t, err)
		a.Signature, err = h.keyring.SignApproval(ApprovalSignedMessageUnder(rule, digest, a.Approvers))
		require.NoError(t, err)
		return a
	}

	for name, tc := range map[string]struct {
		on     *toolServer
		tool   string
		params map[string]any
		rule   string
		people []testApprover
		ttl    time.Duration
		change func(*Approval)
		want   string
	}{
		"one approver and no rule":                                             {on: accepts, people: []testApprover{alice}, want: "needs 2 distinct approvers"},
		"the rule stripped":                                                    {on: accepts, rule: ApprovalRuleSoleAdmin, people: []testApprover{alice}, change: func(a *Approval) { a.Rule = "" }, want: "not signed by Marmot's approval key"},
		"the rule added after signing":                                         {on: accepts, people: []testApprover{alice}, change: func(a *Approval) { a.Rule = ApprovalRuleSoleAdmin }, want: "not signed by Marmot's approval key"},
		"a policy that does not allow it":                                      {on: strict, rule: ApprovalRuleSoleAdmin, people: []testApprover{alice}, want: "does not accept a sole admin"},
		"someone the tool's rule leaves out":                                   {on: named, rule: ApprovalRuleSoleAdmin, people: []testApprover{alice}, want: "the approval has 0"},
		"a tool that is not of the highest risk, whose operator asked for two": {on: accepts, tool: "scale", params: scale, rule: ApprovalRuleSoleAdmin, people: []testApprover{alice}, want: "only a tool of the highest risk"},
		"a tool one approver is enough for":                                    {on: accepts, tool: "rollout_restart", params: restart, rule: ApprovalRuleSoleAdmin, people: []testApprover{alice}, want: "only a tool of the highest risk"},
		"expired":                                                              {on: accepts, rule: ApprovalRuleSoleAdmin, people: []testApprover{alice}, ttl: -time.Minute, want: "expired"},
		"beyond max_age":                                                       {on: accepts, rule: ApprovalRuleSoleAdmin, people: []testApprover{alice}, ttl: 50 * time.Minute, want: "max_age"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			if tc.tool == "" {
				tc.tool, tc.params = "drop", drop
			}
			if tc.ttl == 0 {
				tc.ttl = 5 * time.Minute
			}
			call := ready(t, tc.on, tc.tool, tc.params)
			call.Approval = signed(t, call, tc.rule, tc.ttl, tc.people...)
			if tc.change != nil {
				tc.change(call.Approval)
			}
			_, receipt, err := hub.ExecuteTool(h.ctx, call)
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, receipt)
			_, executes := tc.on.runner.calls()
			assert.Zero(t, executes)
		})
	}

	t.Run("runs once, and the log and the receipt say why one was enough", func(t *testing.T) {
		call := ready(t, accepts, "drop", drop)
		call.Approval = signed(t, call, ApprovalRuleSoleAdmin, 5*time.Minute, alice)
		_, receipt, err := hub.ExecuteTool(h.ctx, call)
		require.NoError(t, err)
		require.True(t, receipt.Verified(), receipt.Problem)
		assert.Equal(t, ApprovalRuleSoleAdmin, receipt.ApprovalRule)
		require.Len(t, receipt.Approvers, 1)
		entries := readAuditLog(t, accepts.auditPath)
		for i, event := range []string{AuditToolIntent, AuditToolExecute} {
			e := entries[len(entries)-2+i]
			assert.Equal(t, event, e.Event)
			assert.Equal(t, ApprovalRuleSoleAdmin, e.ApprovalRule)
		}
		_, _, err = hub.ExecuteTool(h.ctx, call)
		require.ErrorContains(t, err, "already been used")
	})
	t.Run("two people still need no rule", func(t *testing.T) {
		for _, on := range []*toolServer{accepts, strict} {
			call := ready(t, on, "drop", drop)
			call.Approval = signed(t, call, "", 5*time.Minute, alice, bob)
			_, receipt, err := hub.ExecuteTool(h.ctx, call)
			require.NoError(t, err)
			assert.True(t, receipt.Verified(), receipt.Problem)
			assert.Empty(t, receipt.ApprovalRule)
		}
	})
}

// What Marmot's own encoder would not send is refused where it arrives too.
func TestVerifyApprovalRefusesARuleItDoesNotKnow(t *testing.T) {
	marmot, subject, now := newP256(t), testSubject(), time.Now()
	keys := []*ecdsa.PublicKey{&marmot.PublicKey}
	ap := &ApprovalsPolicy{Trust: ApprovalTrustMarmot, MaxAge: 15 * time.Minute, SoleAdmin: true}
	need := approvalNeed{required: 2, destructive: true}
	data := func(rule string, people ...testApprover) []byte {
		subject.ExpiresAt = now.Add(5 * time.Minute).Truncate(time.Second)
		digest, err := ApprovalDigest(subject)
		require.NoError(t, err)
		msg := &pb.Approval{Version: ApprovalDigestVersion, ExpiresAtUnix: subject.ExpiresAt.Unix(), Rule: rule}
		for _, a := range approversOf(people) {
			msg.Approvers = append(msg.Approvers, &pb.Approver{UserId: a.UserID, Name: a.Name, ApprovedAtUnix: a.ApprovedAt.Unix()})
		}
		sum := sha256.Sum256(ApprovalSignedMessageUnder(rule, digest, approversOf(people)))
		msg.Signature, err = ecdsa.SignASN1(rand.Reader, marmot, sum[:])
		require.NoError(t, err)
		out, err := gproto.Marshal(msg)
		require.NoError(t, err)
		return out
	}
	for _, rule := range []string{"because", "SOLE_ADMIN", "sole_admin ", "none"} {
		// Two people would be enough, and the rule is refused all the same.
		_, err := ap.verifyApproval(data(rule, alice, bob), subject, need, keys, now)
		require.ErrorContains(t, err, "does not know", rule)
	}
	_, err := ap.verifyApproval(data(ApprovalRuleSoleAdmin, alice, bob), subject, need, keys, now)
	require.ErrorContains(t, err, "exactly one")
	v, err := ap.verifyApproval(data(ApprovalRuleSoleAdmin, alice), subject, need, keys, now)
	require.NoError(t, err)
	assert.Equal(t, ApprovalRuleSoleAdmin, v.rule)
}

// A runner from before the rule checks the signature over the message without it, so a newer Marmot's sole-admin approval never verifies there, whether or not the rule is stripped.
func TestAnOldRunnerRefusesASoleAdminsApproval(t *testing.T) {
	marmot := newP256(t)
	digest, people := []byte("digest"), approversOf([]testApprover{alice})
	sum := sha256.Sum256(ApprovalSignedMessageUnder(ApprovalRuleSoleAdmin, digest, people))
	signature, err := ecdsa.SignASN1(rand.Reader, marmot, sum[:])
	require.NoError(t, err)
	keys := []*ecdsa.PublicKey{&marmot.PublicKey}
	assert.False(t, signedByAny(keys, nil, ApprovalSignedMessage(digest, people), signature))
	assert.True(t, signedByAny(keys, nil, ApprovalSignedMessageUnder(ApprovalRuleSoleAdmin, digest, people), signature))
}
