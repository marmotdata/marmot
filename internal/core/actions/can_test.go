package actions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
)

// can is what name is told they may do with a change, signed in ago before now.
func (h *harness) can(name, id string, ago time.Duration) Options {
	h.t.Helper()
	out, err := h.Can(h.t.Context(), h.signIn(name, ago), id)
	require.NoError(h.t, err)
	require.Contains(h.t, out, id)
	return out[id]
}

func (h *harness) see(name, id string) *Proposal {
	h.t.Helper()
	p, err := h.Get(h.t.Context(), h.principal(name), id)
	require.NoError(h.t, err)
	return p
}

// TestWhatSomeoneIsToldTheyMayDoIsWhatHappens asks first and then does it: the two must be refused with the same code.
func TestWhatSomeoneIsToldTheyMayDoIsWhatHappens(t *testing.T) {
	made := 0
	waiting := func(h *harness) *Proposal { made++; return h.propose(h.scaleTo("bob", 1+made%9)) }
	ran := func(h *harness) *Proposal {
		p := waiting(h)
		done, err := h.approve("alice", p.ID)
		require.NoError(h.t, err)
		require.Equal(h.t, StatusSucceeded, done.Status)
		return done
	}
	for name, tc := range map[string]struct {
		who  string
		make func(*harness) *Proposal
		then func(*harness, *Proposal)
		// The code each is refused with, empty when it is allowed.
		approve, reject, replan, undo string
	}{
		"waiting, to its approver": {who: "alice", make: waiting, undo: "not_undoable"},
		"waiting, to who asked":    {who: "bob", make: waiting, approve: "not_allowed", undo: "not_undoable"},
		"waiting, to someone else": {who: "carol", make: waiting, approve: "not_found", reject: "not_found", replan: "not_found", undo: "not_found"},
		"no permission to approve": {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) {
			h.users["alice"].Roles[0].Permissions = []user.Permission{{ResourceType: "tool", Action: "use"}, {ResourceType: "assets", Action: "view"}}
		}, approve: "not_allowed", reject: "not_allowed", replan: "not_allowed", undo: "not_allowed"},
		"no permission to view": {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) {
			h.users["alice"].Roles[0].Permissions = []user.Permission{{ResourceType: "tool", Action: "approve"}}
		}, replan: "not_allowed", undo: "not_allowed"},
		"asked, but may do nothing any more": {who: "bob", make: waiting, then: func(h *harness, _ *Proposal) { h.users["bob"].Roles[0].Permissions = nil }, approve: "not_allowed", replan: "not_allowed", undo: "not_allowed"},
		"asked, tools are paused": {who: "bob", make: waiting, then: func(h *harness, _ *Proposal) {
			_, err := h.Pause(h.t.Context(), h.principal("admin"), "incident")
			require.NoError(h.t, err)
		}, approve: "paused", replan: "paused", undo: "not_undoable"},
		"asked, its settings changed": {who: "bob", make: waiting, then: func(h *harness, _ *Proposal) {
			h.users["bob"].Roles[0].Permissions = nil
			h.exec(editPipeline)
		}, approve: "not_allowed", replan: "not_allowed", undo: "not_allowed"},
		"asked, but it ran": {who: "bob", make: ran, then: func(h *harness, _ *Proposal) { h.users["bob"].Roles[0].Permissions = nil }, approve: "not_allowed", reject: "closed", replan: "not_allowed", undo: "not_allowed"},
		"settings changed":  {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) { h.exec(editPipeline) }, approve: "plan_again", undo: "not_undoable"},
		"tool changed": {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) {
			h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Description = "Other" })
		}, approve: "plan_again", undo: "not_undoable"},
		"pipeline deleted": {who: "admin", make: waiting, then: func(h *harness, _ *Proposal) { h.exec(`DELETE FROM ingestion_schedules`) }, approve: "pipeline_deleted", replan: "pipeline_deleted", undo: "not_undoable"},
		"runner away":      {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) { h.hub.offline = true }, approve: "runner_offline", replan: "runner_offline", undo: "not_undoable"},
		"runner starting": {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) {
			h.hub.unserved = true
			h.deps.Starting = func(context.Context, string) (bool, bool, error) { return true, true, nil }
		}, approve: "starting", replan: "starting", undo: "not_undoable"},
		"runner not running": {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) {
			h.hub.unserved = true
			h.deps.Starting = func(context.Context, string) (bool, bool, error) { return true, false, nil }
		}, approve: "refused", replan: "refused", undo: "not_undoable"},
		"tool off":                  {who: "alice", make: waiting, then: func(h *harness, _ *Proposal) { h.switches.set("scale", false) }, approve: "tool_off", replan: "tool_off", undo: "not_undoable"},
		"expired and not swept":     {who: "alice", make: waiting, then: func(h *harness, p *Proposal) { h.clock = p.ExpiresAt.Add(time.Second) }, approve: "closed", undo: "not_undoable"},
		"ran, to its approver":      {who: "alice", make: ran, approve: "closed", reject: "closed", replan: "not_plannable"},
		"ran, its settings changed": {who: "alice", make: ran, then: func(h *harness, _ *Proposal) { h.exec(editPipeline) }, approve: "closed", reject: "closed", replan: "not_plannable", undo: "not_undoable"},
		"ran, an undo of it waits": {who: "alice", make: ran, then: func(h *harness, p *Proposal) {
			_, err := h.Undo(h.t.Context(), h.person("alice"), p.ID)
			require.NoError(h.t, err)
		}, approve: "closed", reject: "closed", replan: "not_plannable", undo: "not_undoable"},
		"ran, but the tool is off": {who: "alice", make: ran, then: func(h *harness, _ *Proposal) { h.switches.set("scale", false) }, approve: "closed", reject: "closed", replan: "not_plannable", undo: "tool_off"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			// Each action may change what the next one finds, so each has a change of its own.
			ps := []*Proposal{tc.make(h), tc.make(h), tc.make(h), tc.make(h)}
			if tc.then != nil {
				for _, p := range ps {
					tc.then(h, p)
				}
			}
			for i, a := range []struct {
				action string
				want   string
				told   func(Options) Option
				do     func(*harness, Person, string) error
			}{
				{"approve", tc.approve, func(o Options) Option { return o.Approve }, func(h *harness, who Person, id string) error {
					_, err := h.Approve(t.Context(), who, id, "")
					return err
				}},
				{"reject", tc.reject, func(o Options) Option { return o.Reject }, func(h *harness, who Person, id string) error {
					_, err := h.Reject(t.Context(), who, id, "no")
					return err
				}},
				{"replan", tc.replan, func(o Options) Option { return o.Replan }, func(h *harness, who Person, id string) error { _, err := h.Replan(t.Context(), who, id); return err }},
				{"undo", tc.undo, func(o Options) Option { return o.Undo }, func(h *harness, who Person, id string) error { _, err := h.Undo(t.Context(), who, id); return err }},
			} {
				p := ps[i]
				told := a.told(h.can(tc.who, p.ID, time.Minute))
				err := a.do(h, h.person(tc.who), p.ID)
				if a.want == "" {
					assert.True(t, told.Allowed, "%s: %s", a.action, told.Reason)
					assert.Empty(t, told.Needs, a.action)
					require.NoError(t, err, a.action)
					continue
				}
				require.Error(t, err, a.action)
				code, words, known := CodeOf(err)
				assert.True(t, known, a.action)
				assert.Equal(t, a.want, code, a.action)
				assert.False(t, told.Allowed, a.action)
				if a.want == "not_found" {
					// Whoever asks what they may do was shown it already, so it is no secret from them.
					assert.Equal(t, "not_allowed", told.Code, a.action)
					continue
				}
				assert.Equal(t, code, told.Code, a.action)
				assert.Equal(t, words, told.Reason, a.action)
			}
		})
	}
}

func TestWhatAnAllowedOneStillNeeds(t *testing.T) {
	h := newHarness(t)
	onlyAdmin(h)
	h.hub.served.Policy.SoleAdmin = true
	p := h.propose(h.request("bob", "delete_deployment"))
	assert.Equal(t, []string{NeedsConfirmName}, h.can("admin", p.ID, time.Minute).Approve.Needs)
	o := h.can("admin", p.ID, 3*time.Hour)
	assert.True(t, o.Approve.Allowed)
	assert.Equal(t, []string{NeedsRecentSignInAgain, NeedsConfirmName}, o.Approve.Needs)
	_, err := h.Approve(t.Context(), h.personAgo("admin", 3*time.Hour), p.ID, "")
	require.ErrorIs(t, err, ErrReauthRequired)
	_, err = h.Approve(t.Context(), h.person("admin"), p.ID, "")
	require.ErrorIs(t, err, ErrConfirmTarget)
}

func TestAMissingChangeAndAnAPIKeyAreToldNothingMore(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	in := h.signIn("alice", time.Minute)
	in.Token = ""
	out, err := h.Can(t.Context(), in, p.ID, "3f0e0f2c-3b0e-4d57-9f0b-000000000000")
	require.NoError(t, err)
	require.Len(t, out, 1)
	for _, o := range []Option{out[p.ID].Approve, out[p.ID].Reject, out[p.ID].Replan, out[p.ID].Undo} {
		assert.Equal(t, "not_signed_in", o.Code)
	}
}

func TestWhatCannotBeToldNowIsNotSpelledOut(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	h.switches.err = errors.New("dial tcp 10.0.0.1:5432: refused")
	o := h.can("alice", p.ID, time.Minute).Approve
	assert.False(t, o.Allowed)
	assert.Equal(t, CodeFailed, o.Code)
	assert.NotContains(t, o.Reason, "10.0.0.1")
	assert.False(t, h.see("alice", p.ID).CanApprove)
}

func TestAListSaysWhatChangedAndWhatIsBeingUndone(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	assert.True(t, h.see("alice", p.ID).CanApprove)
	done := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	assert.True(t, h.see("alice", done.ID).Undoable)

	undo, err := h.Undo(t.Context(), h.person("alice"), done.ID)
	require.NoError(t, err)
	got := h.see("alice", done.ID)
	assert.False(t, got.Undoable, "an undo of it waits")
	assert.Equal(t, undo.ID, got.UndoWaiting)
	_, err = h.Reject(t.Context(), h.person("alice"), undo.ID, "no")
	require.NoError(t, err)
	got = h.see("alice", done.ID)
	assert.True(t, got.Undoable)
	assert.Empty(t, got.UndoWaiting)

	h.exec(editPipeline)
	assert.False(t, h.see("alice", p.ID).CanApprove, "its pipeline's settings changed")
}

// Taking back what one asked for only ever stops something, so it takes no permission.
func TestWhoAskedCanAlwaysWithdrawIt(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	done := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	undo, err := h.Undo(ctx, h.person("alice"), done.ID)
	require.NoError(t, err)
	mine := h.propose(h.request("bob", "scale"))
	_, err = h.Reject(ctx, h.person("bob"), undo.ID, "no")
	require.ErrorIs(t, err, ErrNotFound, "bob may approve in general and not this one, so it is not his to stop")
	assert.False(t, h.can("bob", undo.ID, time.Minute).Reject.Allowed)
	assert.Equal(t, StatusPending, h.reload(undo.ID).Status)
	for _, name := range []string{"alice", "bob", "carol"} {
		h.users[name].Roles[0].Permissions = nil
	}

	refused := func(name, id string) string {
		t.Helper()
		_, err := h.Reject(ctx, h.person(name), id, "no")
		require.ErrorIs(t, err, ErrNotAllowed)
		return err.Error()
	}
	refused("bob", undo.ID)
	assert.False(t, h.can("bob", undo.ID, time.Minute).Reject.Allowed, "an undo is whoever's who asked for it, not whose change it undoes")
	assert.Equal(t, refused("carol", uuid.NewString()), refused("carol", mine.ID), "nobody learns that there is one")
	assert.False(t, h.can("carol", mine.ID, time.Minute).Reject.Allowed)

	_, err = h.Reject(asAssistant(ctx), h.person("bob"), mine.ID, "")
	require.ErrorIs(t, err, ErrNotSignedIn, "the assistant cannot do it for them")

	for name, id := range map[string]string{"alice": undo.ID, "bob": mine.ID} {
		assert.True(t, h.can(name, id, 48*time.Hour).Reject.Allowed, name)
		got, err := h.Reject(ctx, h.personAgo(name, 48*time.Hour), id, "never mind")
		require.NoError(t, err, name)
		assert.Equal(t, StatusRejected, got.Status)
		assert.Equal(t, "user:"+name, got.DecidedBy)
	}

	h.users["bob"].Roles[0].Permissions = []user.Permission{{ResourceType: "tool", Action: "use"}, {ResourceType: "assets", Action: "view"}}
	last := h.propose(h.request("bob", "scale"))
	who := h.person("bob")
	h.exec(`UPDATE users SET active = false WHERE username = 'bob'`)
	_, err = h.Reject(ctx, who, last.ID, "")
	require.ErrorIs(t, err, ErrNotFound, "someone deactivated decides nothing")
	assert.Equal(t, StatusPending, h.reload(last.ID).Status)
	h.logVerifies()
}

func TestAChangeNamesWhoItStillWaitsFor(t *testing.T) {
	h := newHarness(t)
	h.exec(`UPDATE users SET name = 'Alice Moss' WHERE username = 'alice'`)
	h.exec(`UPDATE users SET name = '' WHERE username = 'admin'`)
	p := h.propose(h.request("bob", "delete_deployment"))
	assert.ElementsMatch(t, []string{"Alice Moss", "admin"}, h.reload(p.ID).WaitsFor, "by name, and by username where none is set")
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	half := h.reload(p.ID)
	assert.Equal(t, []string{"admin"}, half.WaitsFor, "alice gave hers")
	assert.Equal(t, "Alice Moss", half.Approvals[0].Name)
	done, err := h.approve("admin", p.ID)
	require.NoError(t, err)
	assert.Empty(t, h.reload(done.ID).WaitsFor)
}
