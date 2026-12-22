package pluginserve

import (
	"testing"
	"time"

	"github.com/google/uuid"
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

// A serving process that does not read the rule must refuse the approval, even for a tool one approver is enough for, and stripping the rule on the way does not help.
func TestAnApprovalWithARuleIsRefusedWhereTheRuleIsNotUnderstood(t *testing.T) {
	h := newHarness(t)
	hub := h.startHub()
	a := h.serveTools(hub, true, scalePolicy)
	call := a.planned(t, hub, a.call("scale", map[string]any{"namespace": "payments", "replicas": 3}))
	approval := &Approval{ExpiresAt: time.Now().Add(5 * time.Minute).Truncate(time.Second), Rule: ApprovalRuleSoleAdmin,
		Approvers: []Approver{{UserID: alice.id, Name: "alice", ApprovedAt: time.Now().Truncate(time.Second)}}}
	require.NoError(t, hub.SignApproval(call, approval))
	for _, rule := range []string{ApprovalRuleSoleAdmin, ""} {
		sent := *approval
		sent.Rule = rule
		call.Approval, call.ID = &sent, uuid.NewString()
		_, _, err := hub.ExecuteTool(h.ctx, call)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		require.ErrorContains(t, err, "not signed by Marmot's approval key")
	}
	_, executes := a.runner.calls()
	assert.Zero(t, executes)
}
