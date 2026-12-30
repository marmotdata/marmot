package pluginserve

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gproto "google.golang.org/protobuf/proto"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// standingApproval is alice's, given yesterday for the target the fake plugin names.
func standingApproval() *Approval {
	now := time.Now().Truncate(time.Second)
	return &Approval{
		ExpiresAt: now.Add(5 * time.Minute),
		Approvers: []Approver{{UserID: alice.id, Name: "alice", ApprovedAt: now.Add(-24 * time.Hour)}},
		Rule:      ApprovalRuleStanding,
		Standing:  &Standing{RuleID: "7b1f6a52-7a0e-4a55-9b0e-0d6f3f0a9c11", Target: "deployment/payments/api", ToolVersion: 1, Until: now.Add(30 * 24 * time.Hour), SignedAt: now},
	}
}

func TestAStandingApprovalIsSignedWhole(t *testing.T) {
	a := &Approval{
		Approvers: []Approver{{UserID: alice.id, Name: "alice", ApprovedAt: time.Unix(1000, 0)}}, Rule: ApprovalRuleStanding,
		Standing: &Standing{RuleID: "id", Target: "t/x", ToolVersion: 3, Until: time.Unix(256, 0), SignedAt: time.Unix(1, 0)},
	}
	digest := []byte("digest")
	want := append(ApprovalSignedMessageUnder("standing", digest, a.Approvers), "\x00\x00\x00\x02id\x00\x00\x00\x03t/x"+
		"\x00\x00\x00\x00\x00\x00\x00\x03"+"\x00\x00\x00\x00\x00\x00\x01\x00"+"\x00\x00\x00\x00\x00\x00\x00\x01"...)
	assert.Equal(t, want, a.SignedMessage(digest))

	a.Rule, a.Standing = ApprovalRuleSoleAdmin, nil
	assert.Equal(t, ApprovalSignedMessageUnder(ApprovalRuleSoleAdmin, digest, a.Approvers), a.SignedMessage(digest))
	a.Rule = ""
	assert.Equal(t, ApprovalSignedMessage(digest, a.Approvers), a.SignedMessage(digest))
}

func TestMarmotSignsNoStandingApprovalThatSaysTooLittle(t *testing.T) {
	hub := &Hub{keyring: newTestKeyring(t)}
	call := (&toolServer{source: "s"}).call("rollout_restart", map[string]any{"namespace": "payments"})
	call.Request.Precondition = "1"
	for name, tc := range map[string]struct {
		change func(*Approval)
		want   string
	}{
		"nothing said":            {func(a *Approval) { a.Standing = nil }, "says which rule"},
		"no rule id":              {func(a *Approval) { a.Standing.RuleID = "" }, "says which rule"},
		"no target":               {func(a *Approval) { a.Standing.Target = "" }, "says which rule"},
		"no version":              {func(a *Approval) { a.Standing.ToolVersion = 0 }, "says which rule"},
		"no date":                 {func(a *Approval) { a.Standing.Until = time.Time{} }, "says which rule"},
		"not when":                {func(a *Approval) { a.Standing.SignedAt = time.Time{} }, "says which rule"},
		"a target of two lines":   {func(a *Approval) { a.Standing.Target = "a\nb" }, "not valid"},
		"two people":              {func(a *Approval) { a.Approvers = append(a.Approvers, Approver{UserID: bob.id}) }, "exactly one"},
		"nobody knows since when": {func(a *Approval) { a.Approvers[0].ApprovedAt = time.Time{} }, "before it was given"},
		"signed first":            {func(a *Approval) { a.Approvers[0].ApprovedAt = time.Now().Add(time.Hour) }, "before it was given"},
		"outliving its date":      {func(a *Approval) { a.Standing.Until = a.ExpiresAt.Add(-time.Second) }, "expires after"},
		"under no rule":           {func(a *Approval) { a.Rule = "" }, "not a standing one"},
		"under another rule":      {func(a *Approval) { a.Rule = ApprovalRuleSoleAdmin }, "not a standing one"},
	} {
		t.Run(name, func(t *testing.T) {
			a := standingApproval()
			tc.change(a)
			require.ErrorContains(t, hub.SignApproval(call, a), tc.want)
			a.Signature = []byte("x")
			_, err := encodeApproval(a)
			require.ErrorContains(t, err, tc.want)
		})
	}
	a := standingApproval()
	require.NoError(t, hub.SignApproval(call, a))
	data, err := encodeApproval(a)
	require.NoError(t, err)
	var msg pb.Approval
	require.NoError(t, gproto.Unmarshal(data, &msg))
	assert.Equal(t, a.Standing.RuleID, standingOf(msg.Standing).RuleID)
	assert.True(t, a.Standing.Until.Equal(standingOf(msg.Standing).Until))
}
