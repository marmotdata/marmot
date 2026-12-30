package actions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

func (h *harness) inChat(name string) Person {
	h.t.Helper()
	p, err := h.ChatPerson(h.t.Context(), h.users[name].ID, "slack")
	require.NoError(h.t, err)
	return p.Directly()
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
	done := h.propose(h.scaleTo("bob", 5))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	before, ran := h.logged(), h.executes()
	for _, name := range []string{"alice", "admin"} {
		who := h.inChat(name)
		for what, do := range map[string]func() error{
			"approve": func() error { _, err := h.Approve(ctx, who, p.ID, "payments/api"); return err },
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

// fromChat switches approving from chat on, with the seeded admin able to sign in.
func (h *harness) fromChat() {
	h.t.Helper()
	h.deps.ChatApprovals = func(context.Context) (bool, error) { return true, nil }
	h.exec(`UPDATE users SET must_change_password = false`)
}

// refusedInChat checks that name cannot approve p from chat, that nothing ran and that the change is as it was, and returns what they were told.
func (h *harness) refusedInChat(name string, p *Proposal, want error) string {
	h.t.Helper()
	ran, was := h.executes(), h.reload(p.ID)
	_, err := h.Approve(h.t.Context(), h.inChat(name), p.ID, confirmName(p))
	require.ErrorIs(h.t, err, want)
	now := h.reload(p.ID)
	assert.Equal(h.t, ran, h.executes(), "it ran")
	assert.Equal(h.t, was.Status, now.Status)
	assert.Equal(h.t, len(was.Approvals), len(now.Approvals))
	return err.Error()
}

func TestTheOneApprovalAChangeNeedsIsGivenFromChat(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	ctx := t.Context()
	for _, name := range []string{"alice", "admin"} {
		p := h.propose(h.request("bob", "scale"))
		who := h.inChat(name)
		can, err := h.CanAs(ctx, who, p.ID)
		require.NoError(t, err)
		assert.True(t, can[p.ID].Approve.Allowed)
		assert.True(t, can[p.ID].Reject.Allowed)
		assert.Equal(t, "decide_in_marmot", can[p.ID].Replan.Code)
		got, err := h.Service.Approve(ctx, who, p.ID, p.Version, "")
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, got.Status)
		d := h.detail(p.ID, EventApproved)
		assert.Equal(t, "chat:slack", d["via"])
		assert.NotContains(t, d, "authenticated_at", "they did not sign in")
		require.Len(t, got.Approvals, 1)
		assert.Equal(t, int64(0), got.Approvals[0].AuthenticatedAt.Unix())
	}
	p := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	d := h.detail(p.ID, EventApproved)
	assert.Equal(t, "marmot", d["via"])
	assert.NotEmpty(t, d["authenticated_at"])
	h.logVerifies()
}

func TestApprovingFromChatIsOffUnlessTheInstanceSaysSo(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	p := h.propose(h.request("bob", "scale"))
	for name, on := range map[string]func(context.Context) (bool, error){
		"unset":           nil,
		"off":             func(context.Context) (bool, error) { return false, nil },
		"unreadable":      func(context.Context) (bool, error) { return true, errors.New("database down") },
		"unreadable, off": func(context.Context) (bool, error) { return false, errors.New("database down") },
	} {
		h.deps.ChatApprovals = on
		assert.Contains(t, h.refusedInChat("alice", p, ErrDecideInMarmot), "in Marmot", name)
		assert.NotContains(t, h.refusedInChat("alice", p, ErrDecideInMarmot), "database", name)
		can, err := h.CanAs(t.Context(), h.inChat("alice"), p.ID)
		require.NoError(t, err)
		assert.False(t, can[p.ID].Approve.Allowed, name)
		assert.True(t, can[p.ID].Reject.Allowed, name)
	}
	// Switched off between the press and the change being locked
	asked := 0
	h.deps.ChatApprovals = func(context.Context) (bool, error) { asked++; return asked < 3, nil }
	h.refusedInChat("alice", p, ErrDecideInMarmot)
	assert.Equal(t, 3, asked)
}

func TestNothingIsApprovedInAChannel(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	p := h.propose(h.request("bob", "scale"))
	who, err := h.ChatPerson(t.Context(), h.users["alice"].ID, "slack")
	require.NoError(t, err)
	_, err = h.Service.Approve(t.Context(), who, p.ID, p.Version, "")
	require.ErrorIs(t, err, ErrDecideInMarmot, "nobody said it was a direct message")
	assert.Contains(t, err.Error(), "direct message")
	assert.Zero(t, h.executes())
	got, err := h.Reject(t.Context(), who, p.ID, "")
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, got.Status)
	assert.False(t, h.person("alice").Directly().direct, "it says nothing of a sign-in")
}

func TestWhatChatIsNotEnoughToApprove(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	check := func(t *testing.T, req Request, name, why string) {
		t.Helper()
		p := h.propose(req)
		before := h.logged()
		told := h.refusedInChat(name, p, ErrDecideInMarmot)
		assert.Contains(t, told, "approve this change in Marmot")
		assert.Contains(t, told, why)
		assert.Equal(t, before, h.logged(), "they are only sent to Marmot")
		can, err := h.CanAs(t.Context(), h.inChat(name), p.ID)
		require.NoError(t, err)
		assert.False(t, can[p.ID].Approve.Allowed)
		assert.Equal(t, "decide_in_marmot", can[p.ID].Approve.Code)
	}
	t.Run("a second approval", func(t *testing.T) {
		req := h.request("bob", "scale")
		req.Rule.Approvals = 2
		check(t, req, "alice", "it needs 2 approvals")

		// Nor is the last of two: it is the change that needs two, however many it has.
		p := h.propose(req)
		_, err := h.approve("admin", p.ID)
		require.NoError(t, err)
		h.refusedInChat("alice", p, ErrDecideInMarmot)
	})
	t.Run("a runner that asks for two", func(t *testing.T) {
		h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvals = 2 })
		defer h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvals = 1 })
		check(t, h.request("bob", "scale"), "alice", "it needs 2 approvals")
	})
	t.Run("a recent sign-in", func(t *testing.T) {
		check(t, h.request("bob", "rollout_restart"), "alice", "it needs a recent sign-in")
	})
	t.Run("a destructive change", func(t *testing.T) {
		check(t, h.request("bob", "delete_deployment"), "alice", "it needs 2 approvals")
	})
	t.Run("a typed name", func(t *testing.T) {
		h.exec(`UPDATE ingestion_schedules SET owner_user_id = NULL`)
		defer h.exec(`UPDATE ingestion_schedules SET owner_user_id = $1`, h.users["alice"].ID)
		h.hub.policy("delete_deployment", func(s *pluginserve.ToolSummary) { s.Approvals = 1 })
		req := h.request("bob", "delete_deployment")
		req.Params["name"] = "web"
		check(t, req, "admin", "has to be typed")
	})
}

func TestChatApprovesNothingThePersonMayNot(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	h.refusedInChat("bob", p, ErrNotAllowed)
	assert.Equal(t, "chat:slack", h.detail(p.ID, EventApprovalRefused)["via"])
	h.refusedInChat("carol", p, ErrNotFound)

	named := h.request("bob", "scale")
	named.Rule.Approvers = []ApproverRef{{Type: ApproverUser, ID: h.users["carol"].ID}}
	waits := h.propose(named)
	h.refusedInChat("admin", waits, ErrNotAllowed)
	h.refusedInChat("alice", waits, ErrNotFound)

	h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvers = []string{"admin"} })
	h.refusedInChat("alice", p, ErrNotAllowed)
	h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvers = nil })

	alice := h.inChat("alice")
	_, err := h.Approve(asAssistant(ctx), alice, p.ID, "")
	require.ErrorIs(t, err, ErrNotSignedIn, "the assistant pressed it")

	// Each is undone before the next, and alice was read before any of them, as when a message is old.
	deny := func(why, sql, back string, want error) {
		t.Helper()
		h.exec(sql)
		_, err := h.Approve(ctx, alice, p.ID, "")
		require.ErrorIs(t, err, want, why)
		h.exec(back)
	}
	deny("she no longer owns the pipeline", `UPDATE ingestion_schedules SET owner_user_id = NULL`, `UPDATE ingestion_schedules SET owner_user_id = (SELECT id FROM users WHERE username = 'alice')`, ErrNotFound)
	for _, action := range []string{"approve", "use"} {
		want := ErrNotAllowed
		if action == "approve" {
			want = ErrNotFound
		}
		role := `(SELECT id FROM roles WHERE name = 'user')`
		perm := `(SELECT id FROM permissions WHERE resource_type = 'tool' AND action = '` + action + `')`
		deny("she no longer holds tool:"+action, `DELETE FROM role_permissions WHERE role_id = `+role+` AND permission_id = `+perm, `INSERT INTO role_permissions (role_id, permission_id) VALUES (`+role+`, `+perm+`)`, want)
	}
	h.deactivate("alice")
	_, err = h.Approve(ctx, alice, p.ID, "")
	require.Error(t, err, "she was deactivated")
	_, err = h.ChatPerson(ctx, h.users["alice"].ID, "slack")
	require.ErrorIs(t, err, ErrNotSignedIn)
	assert.Equal(t, StatusPending, h.reload(p.ID).Status)
	assert.Zero(t, h.executes())
	h.logVerifies()
}

func TestChatApprovesOnlyThePlanItShowed(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	ctx := t.Context()
	p := h.propose(h.request("bob", "scale"))
	shown := p.Version
	_, err := h.Replan(ctx, h.person("alice"), p.ID)
	require.NoError(t, err)
	require.NotEqual(t, shown, h.version(p.ID))
	for _, version := range []string{shown, "", "nonsense"} {
		_, err = h.Service.Approve(ctx, h.inChat("alice"), p.ID, version, "")
		require.ErrorIs(t, err, ErrPlanChanged)
	}
	assert.Zero(t, h.executes())
	assert.Equal(t, StatusPending, h.reload(p.ID).Status)
}

func TestAChangeAlreadyDecidedIsNotDecidedAgainFromChat(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	ctx := t.Context()
	turnedDown := h.propose(h.request("bob", "scale"))
	_, err := h.Reject(ctx, h.person("alice"), turnedDown.ID, "")
	require.NoError(t, err)
	h.refusedInChat("alice", turnedDown, ErrClosed)
	ran := h.propose(h.request("bob", "scale"))
	_, err = h.approve("alice", ran.ID)
	require.NoError(t, err)
	h.refusedInChat("admin", ran, ErrClosed)
	late := h.propose(h.request("bob", "scale"))
	h.clock = h.clock.Add(25 * time.Hour)
	_, err = h.Approve(ctx, h.inChat("alice"), late.ID, "")
	require.ErrorIs(t, err, ErrClosed)
}

func TestTwoPressesAtOnceApproveOnce(t *testing.T) {
	h := newHarness(t)
	h.fromChat()
	p := h.propose(h.request("bob", "scale"))
	presses := []Person{h.inChat("alice"), h.inChat("alice"), h.inChat("admin"), h.inChat("admin")}
	errs := make([]error, len(presses))
	var wg sync.WaitGroup
	for i, who := range presses {
		wg.Go(func() { _, errs[i] = h.Service.Approve(t.Context(), who, p.ID, p.Version, "") })
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		require.ErrorIs(t, err, ErrClosed)
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, h.executes())
	approvals := 0
	for _, k := range kinds(h.events(p.ID)) {
		if k == EventApproved {
			approvals++
		}
	}
	assert.Equal(t, 1, approvals)
	h.logVerifies()
}

// Where others read the answer, someone sees the changes of that conversation, and those of agents when the others may read what agents do.
func TestAChannelSeesTheChangesOfItsOwnConversation(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	turn, conversation := uuid.NewString(), uuid.NewString()
	h.exec(`INSERT INTO assistant_turns (id, conversation_id, user_id, model) VALUES ($1, $2, $3, 'm')`, turn, conversation, h.users["alice"].ID)
	here, elsewhere, agents := h.request("alice", "scale"), h.request("alice", "scale"), h.request("alice", "scale")
	here.Origin = Origin(OriginChatTurn, turn)
	elsewhere.Params["name"] = "other"
	agents.Params["name"], agents.Origin = "third", Origin(OriginTaskRun, uuid.NewString())
	hereID, elsewhereID, agentsID := h.propose(here).ID, h.propose(elsewhere).ID, h.propose(agents).ID

	team := func(more ...user.Permission) auth.Principal {
		return auth.NewUserPrincipal(&user.User{ID: "team", Roles: []user.Role{{Name: "user", Permissions: append(more, user.Permission{ResourceType: "tool", Action: "use"}, user.Permission{ResourceType: "assets", Action: "view"})}}})
	}
	asker := h.principal("alice").AsUser()
	asker.Roles[0].Permissions = append(asker.Roles[0].Permissions, user.Permission{ResourceType: "tasks", Action: "read"})
	seen := func(ctx context.Context, by auth.Principal) []string {
		list, total, err := h.List(ctx, by, Filter{})
		require.NoError(t, err)
		ids := []string{}
		for _, p := range list {
			ids = append(ids, p.ID)
		}
		assert.Len(t, ids, total)
		for _, id := range []string{hereID, elsewhereID, agentsID} {
			_, err := h.Get(ctx, by, id)
			if slices.Contains(ids, id) {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrNotFound)
			}
		}
		return ids
	}
	alice, in := auth.NewUserPrincipal(asker), InConversation(ctx, conversation)
	assert.ElementsMatch(t, []string{hereID, elsewhereID, agentsID}, seen(ctx, alice), "alone she sees all of hers")
	assert.ElementsMatch(t, []string{hereID}, seen(in, auth.Narrow(alice, team())))
	assert.Empty(t, seen(ctx, auth.Narrow(alice, team())))
	again := h.request("alice", "scale")
	again.By, again.Params["name"] = auth.Narrow(alice, team()), "fourth"
	assert.NotEmpty(t, h.propose(again).ID, "what is asked for is returned to whoever asked")
	assert.ElementsMatch(t, []string{hereID, agentsID}, seen(in, auth.Narrow(alice, team(user.Permission{ResourceType: "tasks", Action: "read"}))))
}
