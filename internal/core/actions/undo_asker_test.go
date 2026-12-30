package actions

import (
	"testing"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// An undo acts for whoever asked for it: the runner's audit log and policy, the change log and everyone told of it get their name, never that of whoever asked for the change it undoes.
func TestAnUndoIsInTheNameOfWhoeverAskedForIt(t *testing.T) {
	account := uuid.NewString()
	for name, c := range map[string]struct {
		by      func(h *harness) Request
		subject string
		runAs   string
		// words is how the approvers' notice begins, and tells whether one is sent at all: someone who can approve what they ask for is looking at it already, while an agent's owner still hears of it.
		words string
		tells bool
	}{
		"of a change someone else asked for": {
			by:      func(h *harness) Request { return h.request("bob", "scale") },
			subject: "user:bob", runAs: "bob",
			words: "Ada Lovelace asked to undo a change: scale (deployment/payments/api) on k8s.",
		},
		"of a change its approver asked for": {
			by:      func(h *harness) Request { return h.request("alice", "scale") },
			subject: "user:alice", runAs: "alice",
			words: "Ada Lovelace asked to undo a change: scale (deployment/payments/api) on k8s.",
		},
		"of a change an agent asked for as a service account": {
			by: func(h *harness) Request {
				h.exec(`INSERT INTO service_accounts (id, name) VALUES ($1, 'reporter')`, account)
				h.exec(`INSERT INTO service_account_roles (service_account_id, role_id) SELECT $1, id FROM roles WHERE name = 'user'`, account)
				r := h.request("bob", "scale")
				r.By = auth.NewServiceAccountPrincipal(account, "reporter", []string{"user"}, []string{"tool:use", "assets:view"})
				r.Origin, r.TaskName = Origin(OriginTaskRun, uuid.NewString()), "On-call"
				return r
			},
			subject: "service_account:reporter", runAs: "reporter",
			words: `Ada Lovelace asked to undo a change agent "On-call" made: scale (deployment/payments/api) on k8s.`,
			tells: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			ctx := t.Context()
			h.addUser("ada", "admin")
			h.exec(`UPDATE users SET name = 'Ada Lovelace' WHERE username = 'ada'`)
			notes := &fakeNotifier{}
			h.deps.Announcer = NewAnnouncer(notes)

			p := h.propose(c.by(h))
			_, err := h.approve("admin", p.ID)
			require.NoError(t, err)
			assert.Equal(t, c.subject, h.hub.executes[0].Request.Identity, "the change itself is in the name of whoever asked for it")
			assert.Empty(t, h.reload(p.ID).UndoAskedBy)
			plans := len(h.hub.plans)

			notes.sent = nil
			undo, err := h.Undo(ctx, h.person("ada"), p.ID)
			require.NoError(t, err)
			assert.Equal(t, "Ada Lovelace", undo.UndoAskedBy)
			assert.Equal(t, h.users["ada"].ID, undo.UndoAskedByID)
			assert.Equal(t, RunAs{Type: ApproverUser, ID: h.users["ada"].ID, Name: "Ada Lovelace"}, undo.AskedBy())
			assert.Equal(t, c.runAs, undo.RunAs.Name, "it is still a change made as they were")

			assert.Equal(t, c.tells, len(notes.sent) == 1)
			for _, n := range notes.sent {
				assert.Equal(t, noticeSentence(undo), n.Message)
			}
			assert.Contains(t, ApprovalSentence(undo), c.words)

			_, err = h.approve("alice", undo.ID)
			require.NoError(t, err)
			require.Len(t, h.hub.executes, 2)
			for _, call := range append(h.hub.plans[plans:], h.hub.executes[1]) {
				assert.Equal(t, "user:ada", call.Request.Identity, "what the runner checks its policy on, signs and writes down")
			}
			var actors []string
			for _, e := range h.events(undo.ID) {
				actors = append(actors, e.Kind+" by "+e.Actor)
			}
			assert.Equal(t, []string{EventUndoProposed + " by user:ada", EventApprovalOpened + " by user:alice", EventApproved + " by user:alice", EventExecuting + " by user:alice", EventSucceeded + " by " + byMarmot}, actors)
			h.logVerifies()
		})
	}
}

// Whoever may approve an undo is told who asked for it.
func TestAnUndoIsAnnouncedInTheNameOfWhoeverAskedForIt(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	notes := &fakeNotifier{}
	h.deps.Announcer = NewAnnouncer(notes)
	// Bob owns nothing here: he may ask for an undo of what he asked for and not approve it.
	p := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	notes.sent = nil
	_, err = h.Undo(ctx, h.person("bob"), p.ID)
	require.NoError(t, err)
	require.Len(t, notes.sent, 1)
	assert.Equal(t, `"scale deployment/payments/api" on k8s, to undo an earlier change. Can cost money or interrupt work. Asked for by bob. Approve or decline it in Marmot.`, notes.sent[0].Message)
	assert.Len(t, notes.sent[0].Recipients, 2, "alice and the admin")
}

func TestAFailedUndoIsToldToWhoeverAskedForIt(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.addUser("ada", "admin")
	notes := &fakeNotifier{}
	h.deps.Announcer = NewAnnouncer(notes)
	p := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	undo, err := h.Undo(ctx, h.person("ada"), p.ID)
	require.NoError(t, err)
	h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		return nil, nil, pluginserve.ErrNotConnected
	}
	notes.sent = nil
	h.sending(undo.ID)
	h.execute(ctx, undo.ID)
	require.Len(t, notes.sent, 1)
	require.Len(t, notes.sent[0].Recipients, 1)
	assert.Equal(t, h.users["ada"].ID, notes.sent[0].Recipients[0].ID, "not bob, who did not ask for it")

	h.exec(`UPDATE task_action_proposals SET undo_asked_by = $1 WHERE id = $2`, uuid.NewString(), undo.ID)
	gone := h.reload(undo.ID)
	assert.Empty(t, gone.UndoAskedBy, "someone since deleted has no name")
	assert.Contains(t, ApprovalSentence(gone), "Someone asked to undo a change")
}
