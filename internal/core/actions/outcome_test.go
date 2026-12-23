package actions

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// inbox saves notifications as the notifications service does.
type inbox struct{ h *harness }

func (i inbox) Create(ctx context.Context, in notification.CreateNotificationInput) error {
	data, err := json.Marshal(in.Data)
	if err != nil {
		return err
	}
	for _, r := range in.Recipients {
		i.h.exec(`INSERT INTO notifications (user_id, recipient_type, recipient_id, type, title, message, data) VALUES ($1::uuid, $2, $1::uuid, $3, $4, $5, $6)`, r.ID, r.Type, in.Type, in.Title, in.Message, data)
	}
	return nil
}

type notified struct {
	title, message string
	read           bool
}

func (h *harness) told(name, change string) []notified {
	h.t.Helper()
	rows, err := h.pool.Query(h.t.Context(), `SELECT title, message, read FROM notifications WHERE user_id = $1 AND data->>'proposal_id' = $2 ORDER BY created_at, id`, h.users[name].ID, change)
	require.NoError(h.t, err)
	defer rows.Close()
	out := []notified{}
	for rows.Next() {
		var s notified
		require.NoError(h.t, rows.Scan(&s.title, &s.message, &s.read))
		out = append(out, s)
	}
	require.NoError(h.t, rows.Err())
	return out
}

func TestANotificationThatAsksAboutAChangeSaysWhatBecameOfIt(t *testing.T) {
	const about = `"scale deployment/payments/api" on k8s. Can cost money or interrupt work. Asked for by bob. `
	h := newHarness(t)
	ctx := t.Context()
	h.deps.Announcer = NewAnnouncer(inbox{h})
	h.exec(`UPDATE users SET name = 'Alice Moss' WHERE username = 'alice'`)
	ask := func() *Proposal { return h.propose(h.request("bob", "scale")) }

	p := ask()
	assert.Equal(t, []notified{{"Approval needed", about + "Approve or decline it in Marmot.", false}}, h.told("admin", p.ID))
	// As the owner of an agent is told, who has nothing to decide
	h.exec(`INSERT INTO notifications (user_id, recipient_type, recipient_id, type, title, message, data) VALUES ($1::uuid, 'user', $1::uuid, 'system', 'A change waits for approval', 'It waits.', jsonb_build_object('proposal_id', $2::text, 'status', 'pending', 'about', 'Desk asked.'))`, h.users["carol"].ID, p.ID)
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	assert.Equal(t, []notified{{"A change was made", "Desk asked. Approved by Alice Moss. Done.", false}}, h.told("carol", p.ID), "news they have not read yet")
	for _, name := range []string{"alice", "admin"} {
		assert.Equal(t, []notified{{"A change was made", about + "Approved by Alice Moss. Done.", true}}, h.told(name, p.ID), name)
	}

	undo, err := h.Undo(ctx, h.person("bob"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, "A change was made", h.told("admin", p.ID)[0].title, "asking to undo it undoes nothing")
	_, err = h.approve("alice", undo.ID)
	require.NoError(t, err)
	assert.Equal(t, []notified{{"A change was undone", about + "Approved by Alice Moss. It ran and was undone later.", true}}, h.told("admin", p.ID))
	assert.Equal(t, "An undo was made", h.told("admin", undo.ID)[0].title)

	p = ask()
	_, err = h.Reject(ctx, h.person("alice"), p.ID, "")
	require.NoError(t, err)
	assert.Equal(t, []notified{{"A change was declined", about + "Declined by Alice Moss. Nothing changed.", true}}, h.told("admin", p.ID))

	p = ask()
	got, err := h.Reject(ctx, h.person("bob"), p.ID, "")
	require.NoError(t, err)
	assert.True(t, got.Cancelled)
	assert.Equal(t, []notified{{"A change was cancelled", about + "Cancelled by bob. Nothing changed.", true}}, h.told("admin", p.ID))

	// Nobody presses anything when a change runs out, so the sweep says it
	p = ask()
	h.exec(`UPDATE task_action_proposals SET expires_at = $2 WHERE id = $1`, p.ID, h.clock.Add(-time.Second))
	require.NoError(t, h.Sweep(ctx))
	require.NoError(t, h.settleNotices(ctx, "", false))
	assert.Equal(t, []notified{{"A change expired", about + "Nobody decided in time, so nothing changed.", true}}, h.told("admin", p.ID))
}

func TestWhoeverApprovedOneOfTwoIsNotAskedAgain(t *testing.T) {
	h := newHarness(t)
	h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvals = 2 })
	h.deps.Announcer = NewAnnouncer(inbox{h})
	p := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	mine, theirs := h.told("alice", p.ID), h.told("admin", p.ID)
	require.Len(t, mine, 1)
	require.Len(t, theirs, 1)
	assert.True(t, mine[0].read)
	assert.False(t, theirs[0].read, "it still waits for the admin")
	assert.Equal(t, "Approval needed", theirs[0].title)
	assert.Contains(t, mine[0].message, "You approved it. It still needs someone else.")

	// Her approval lapsed, so it waits for her again
	h.exec(`UPDATE task_action_proposals SET approval_expires_at = $2 WHERE id = $1`, p.ID, h.clock.Add(-time.Second))
	require.NoError(t, h.Sweep(t.Context()))
	require.NoError(t, h.settleNotices(t.Context(), "", false))
	mine = h.told("alice", p.ID)
	assert.False(t, mine[0].read)
	assert.Contains(t, mine[0].message, "Approve or decline it in Marmot.")
	assert.NotContains(t, mine[0].message, "You approved it")
}

// One planned again asks afresh and leaves nothing of the last time behind.
func TestAChangePlannedAgainAsksOnce(t *testing.T) {
	h := newHarness(t)
	h.deps.Announcer = NewAnnouncer(inbox{h})
	p := h.propose(h.request("bob", "scale"))
	_, err := h.Replan(t.Context(), h.person("bob"), p.ID)
	require.NoError(t, err)
	got := h.told("admin", p.ID)
	require.Len(t, got, 1)
	assert.False(t, got[0].read)
}

// The owner of an agent hears once of a change that did not go ahead: in a notification of its own when it was sent, and otherwise in the one that said it waits.
func TestAnOwnerHearsOnceOfAChangeThatDidNotGoAhead(t *testing.T) {
	h := newHarness(t)
	ask := func() string {
		p := h.propose(h.request("bob", "scale"))
		h.exec(`INSERT INTO notifications (user_id, recipient_type, recipient_id, type, title, message, data) VALUES ($1::uuid, 'user', $1::uuid, 'system', 'A change waits for approval', 'It waits.', jsonb_build_object('proposal_id', $2::text, 'status', 'pending', 'about', 'Desk asked.'))`, h.users["carol"].ID, p.ID)
		return p.ID
	}
	h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		return nil, nil, pluginserve.ErrNotConnected
	}
	id := ask()
	_, err := h.approve("alice", id)
	require.NoError(t, err)
	assert.Equal(t, []notified{{"A change failed", "Desk asked. Approved by alice. It did not work.", true}}, h.told("carol", id))

	id = ask()
	h.exec(`UPDATE task_action_proposals SET status = 'refused', updated_at = $2 WHERE id = $1`, id, h.clock)
	require.NoError(t, h.settleNotices(t.Context(), "", false))
	assert.Equal(t, []notified{{"A change was refused", "Desk asked. Marmot did not run it. Its page says why.", false}}, h.told("carol", id))
}
