package actions

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
)

func (h *harness) inChat(name string) Person {
	h.t.Helper()
	p, err := h.ChatPerson(h.t.Context(), h.users[name].ID, "slack")
	require.NoError(h.t, err)
	return p
}

// logged is how many entries the log has.
func (h *harness) logged() int {
	h.t.Helper()
	var n int
	require.NoError(h.t, h.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM task_action_events`).Scan(&n))
	return n
}

func TestWhoIsAPersonInChat(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.addUser("dave", "user")
	h.addUser("erin", "user")
	h.addUser("system", "admin")
	h.deactivate("carol")
	h.exec(`UPDATE users SET must_change_password = true WHERE username = 'dave'`)
	h.exec(`INSERT INTO user_invites (user_id, email, token_hash, expires_at) VALUES ($1, 'erin@example.com', 'x', NOW() + interval '1 day')`, h.users["erin"].ID)
	for name, c := range map[string]struct {
		ctx          context.Context
		id, platform string
	}{
		"nobody":                       {ctx, "", "slack"},
		"an account that is gone":      {ctx, uuid.NewString(), "slack"},
		"not an id":                    {ctx, "alice", "slack"},
		"someone deactivated":          {ctx, h.users["carol"].ID, "slack"},
		"someone with a password due":  {ctx, h.users["dave"].ID, "slack"},
		"someone only invited":         {ctx, h.users["erin"].ID, "slack"},
		"an account nobody signs into": {ctx, h.users["system"].ID, "slack"},
		"no platform":                  {ctx, h.users["alice"].ID, ""},
		"not a platform":               {ctx, h.users["alice"].ID, "Slack: approved"},
		"the assistant":                {asAssistant(ctx), h.users["alice"].ID, "slack"},
	} {
		who, err := h.ChatPerson(c.ctx, c.id, c.platform)
		require.ErrorIs(t, err, ErrNotSignedIn, name)
		assert.Equal(t, Person{}, who, name)
	}
	who := h.inChat("alice")
	assert.Equal(t, h.users["alice"].ID, who.ID())
	assert.False(t, auth.SignedInRecently(who.authenticatedAt, h.clock), "nobody in chat is recently signed in")

	closed, err := pgxpool.New(ctx, h.pool.Config().ConnString())
	require.NoError(t, err)
	closed.Close()
	down := h.server(h.hub)
	down.db = closed
	_, err = down.ChatPerson(ctx, h.users["alice"].ID, "slack")
	require.Error(t, err)
}

// A chat turn's own token is no sign-in either, whatever a caller makes of it.
func TestAChatTokenIsNoSignIn(t *testing.T) {
	h := newHarness(t)
	in := h.signIn("alice", time.Minute)
	in.Credential.Type = auth.CredentialChat
	_, err := h.SignedIn(t.Context(), in)
	require.ErrorIs(t, err, ErrNotSignedIn)
	in.Credential.Type = auth.CredentialSession
	h.tokens[in.Token].ClientID = auth.ChatClientID
	_, err = h.SignedIn(t.Context(), in)
	require.ErrorIs(t, err, ErrNotSignedIn)
}

func TestNothingIsApprovedFromChat(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.exec(`UPDATE users SET must_change_password = false`)
	p := h.propose(h.request("bob", "scale"))
	done := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	before, ran := h.logged(), h.executes()
	for _, name := range []string{"alice", "admin"} {
		who := h.inChat(name)
		for what, do := range map[string]func() error{
			"approve": func() error { _, err := h.Approve(ctx, who, p.ID, "api"); return err },
			"replan":  func() error { _, err := h.Replan(ctx, who, p.ID); return err },
			"undo":    func() error { _, err := h.Undo(ctx, who, done.ID); return err },
			"resume":  func() error { _, err := h.Resume(ctx, who, ""); return err },
		} {
			require.ErrorIs(t, do(), ErrDecideInMarmot, "%s by %s", what, name)
		}
	}
	assert.Equal(t, StatusPending, h.reload(p.ID).Status)
	assert.Equal(t, before, h.logged())
	assert.Equal(t, ran, h.executes())
	code, _, known := CodeOf(ErrDecideInMarmot)
	assert.True(t, known)
	assert.Equal(t, "decide_in_marmot", code)
}

func TestAChangeIsTurnedDownFromChat(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.addUser("dave", "user")
	h.exec(`DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE resource_type = 'tool' AND action = 'approve') AND role_id <> (SELECT id FROM roles WHERE name = 'admin')`)
	h.exec(`INSERT INTO roles (name, description) VALUES ('approver', '')`)
	h.exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'approver' AND p.resource_type = 'tool' AND p.action = 'approve'`)
	h.exec(`INSERT INTO user_roles (user_id, role_id) SELECT u.id, r.id FROM users u, roles r WHERE u.username IN ('alice', 'carol') AND r.name = 'approver'`)

	via := func(id string) string {
		es := h.events(id)
		last := es[len(es)-1]
		require.Equal(t, EventRejected, last.Kind)
		var d map[string]any
		require.NoError(t, json.Unmarshal(last.Detail, &d))
		s, _ := d["via"].(string)
		return last.Actor + " " + s
	}
	for name, want := range map[string]string{"bob": "user:bob chat:slack", "alice": "user:alice chat:slack"} {
		p := h.propose(h.request("bob", "scale"))
		got, err := h.Reject(ctx, h.inChat(name), p.ID, "not now")
		require.NoError(t, err, name)
		assert.Equal(t, StatusRejected, got.Status)
		assert.Equal(t, want, via(p.ID))
		_, err = h.Reject(ctx, h.inChat(name), p.ID, "")
		require.ErrorIs(t, err, ErrClosed, "it is decided once")
	}
	p := h.propose(h.request("bob", "scale"))
	_, err := h.Reject(ctx, h.person("alice"), p.ID, "")
	require.NoError(t, err)
	assert.Equal(t, "user:alice marmot", via(p.ID))

	p = h.propose(h.request("bob", "scale"))
	_, err = h.Reject(ctx, h.inChat("dave"), p.ID, "")
	require.ErrorIs(t, err, ErrNotAllowed, "it is none of dave's business")
	_, err = h.Reject(ctx, h.inChat("carol"), p.ID, "")
	require.ErrorIs(t, err, ErrNotFound, "she may approve, but not this")
	_, err = h.Reject(asAssistant(ctx), h.inChat("bob"), p.ID, "")
	require.ErrorIs(t, err, ErrNotSignedIn)

	alice, bob := h.inChat("alice"), h.inChat("bob")
	h.exec(`DELETE FROM user_roles WHERE user_id = $1 AND role_id = (SELECT id FROM roles WHERE name = 'approver')`, h.users["alice"].ID)
	_, err = h.Reject(ctx, alice, p.ID, "")
	require.ErrorIs(t, err, ErrNotFound, "she lost the right to since")
	h.deactivate("bob")
	_, err = h.Reject(ctx, bob, p.ID, "")
	require.ErrorIs(t, err, ErrNotFound, "he was deactivated since")
	assert.Equal(t, StatusPending, h.reload(p.ID).Status)
	h.logVerifies()
}
