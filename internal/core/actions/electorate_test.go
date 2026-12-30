package actions

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (h *harness) named(names ...string) []ApproverRef {
	out := []ApproverRef{}
	for _, n := range names {
		out = append(out, ApproverRef{Type: ApproverUser, ID: h.users[n].ID})
	}
	return out
}

// taskNaming is a change that a task run asks for as bob and that waits on n of names.
func (h *harness) taskNaming(tool string, n int, names ...string) *Proposal {
	h.t.Helper()
	req := h.request("bob", tool)
	req.Origin, req.Rule = Origin(OriginTaskRun, uuid.NewString()), Rule{Approvers: h.named(names...), Approvals: n}
	return h.propose(req)
}

// vouch has the guard count those outside the default pool only while the pipeline's owner is by, as Tasks does for whoever saved the task.
func (h *harness) vouch(by string) {
	h.guard.approvers = func(q Queryer, p *Proposal) ([]ApproverRef, error) {
		pool, err := RolePeople{}.Members(h.t.Context(), q, p.PipelineID, nil)
		if err != nil {
			return nil, err
		}
		if _, ok := find(pool, h.users[by].ID); ok {
			return p.Approvers, nil
		}
		return slices.DeleteFunc(slices.Clone(p.Approvers), func(a ApproverRef) bool { _, ok := find(pool, a.ID); return !ok }), nil
	}
}

func (h *harness) ownedBy(name string) {
	h.t.Helper()
	h.exec(`UPDATE ingestion_schedules SET owner_user_id = $2 WHERE name = $1`, pipeline, h.users[name].ID)
}

func (h *harness) waitsFor(name string) []string {
	h.t.Helper()
	list, n, err := h.List(h.t.Context(), h.principal(name), Filter{Waiting: true})
	require.NoError(h.t, err)
	require.Len(h.t, list, n)
	ids := []string{}
	for _, p := range list {
		ids = append(ids, p.ID)
		assert.True(h.t, p.CanApprove, "%s is told it waits for them", name)
	}
	return ids
}

func ids(refs []ApproverRef) []string {
	out := []string{}
	for _, r := range refs {
		out = append(out, r.ID)
	}
	return out
}

func TestSomeoneNamedLosesTheirSayWhileItWaits(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.vouch("alice")
	p := h.taskNaming("scale", 1, "carol")
	assert.Equal(t, []string{p.ID}, h.waitsFor("carol"))
	assert.Empty(t, h.waitsFor("alice"), "it names someone else")
	require.Len(t, h.announcer.take(), 1)

	h.addUser("dave", "user")
	h.ownedBy("dave")
	assert.Empty(t, h.waitsFor("carol"))
	for _, name := range []string{"carol", "alice"} {
		_, err := h.approve(name, p.ID)
		require.ErrorIs(t, err, ErrNotFound, name)
		_, err = h.Get(ctx, h.principal(name), p.ID)
		require.ErrorIs(t, err, ErrNotFound, name)
		_, err = h.Reject(ctx, h.person(name), p.ID, "")
		require.ErrorIs(t, err, ErrNotFound, name)
		_, err = h.Replan(ctx, h.person(name), p.ID)
		require.ErrorIs(t, err, ErrNotFound, name)
	}
	assert.Zero(t, h.executes())
	assert.Equal(t, []string{p.ID}, h.waitsFor("dave"), "nobody named is left, so those who may anyway decide")
	assert.Equal(t, []string{p.ID}, h.waitsFor("admin"))
	assert.Empty(t, h.reload(p.ID).Approvers)

	h.announcer.take()
	_, err := h.Replan(ctx, h.person("dave"), p.ID)
	require.NoError(t, err)
	told := h.announcer.take()
	require.Len(t, told, 1)
	assert.ElementsMatch(t, []string{h.users["dave"].ID, h.users["admin"].ID}, told[0].to)

	h.ownedBy("alice")
	assert.Equal(t, []string{p.ID}, h.waitsFor("carol"), "the word of whoever named her counts again")
	h.ownedBy("dave")
	got, err := h.approve("dave", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	h.logVerifies()
}

func TestTheGuardIsAskedInTheTransactionThatDecides(t *testing.T) {
	h := newHarness(t)
	p := h.taskNaming("scale", 1, "carol")
	var inTx []bool
	h.guard.approvers = func(q Queryer, p *Proposal) ([]ApproverRef, error) {
		_, tx := q.(pgx.Tx)
		if inTx = append(inTx, tx); tx {
			return nil, nil
		}
		return p.Approvers, nil
	}
	_, err := h.approve("carol", p.ID)
	require.ErrorIs(t, err, ErrNotAllowed, "she lost it between being let in and the approval")
	assert.Contains(t, inTx, true)
	assert.Zero(t, h.executes())

	h.guard.approvers = func(Queryer, *Proposal) ([]ApproverRef, error) { return nil, errors.New("the database is away") }
	_, err = h.approve("carol", p.ID)
	require.ErrorContains(t, err, "the database is away", "an answer that cannot be had is no answer")
	assert.Zero(t, h.executes())

	h.guard.approvers = func(Queryer, *Proposal) ([]ApproverRef, error) { return h.named("alice", "bob"), nil }
	_, err = h.approve("bob", p.ID)
	require.Error(t, err, "a guard adds nobody")
	got, err := h.approve("alice", p.ID)
	require.NoError(t, err, "nor does adding someone keep out those who may anyway")
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
}

func TestSomeoneNamedLosesTheirSayBetweenTwoApprovals(t *testing.T) {
	h := newHarness(t)
	h.addUser("dave", "user")
	h.vouch("alice")
	p := h.taskNaming("delete_deployment", 2, "carol", "alice")
	got, err := h.approve("carol", p.ID)
	require.NoError(t, err)
	require.Equal(t, StatusApproving, got.Status)
	require.Len(t, got.Approvals, 1)

	h.ownedBy("dave")
	seen := h.reload(p.ID)
	assert.Empty(t, seen.Approvers, "neither of the two named may now")
	assert.Equal(t, 2, seen.ApprovalsRequired)
	rec := seen.ApproverRecord
	assert.ElementsMatch(t, []string{"admin", "alice", "carol"}, accountNames(rec.WhenPlanned))
	assert.ElementsMatch(t, []string{"admin", "dave"}, accountNames(rec.Now))
	assert.ElementsMatch(t, []string{"alice", "carol"}, accountNames(rec.Left))
	assert.Equal(t, []string{"dave"}, accountNames(rec.Joined))

	got, err = h.approve("dave", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusApproving, got.Status, "carol's no longer counts, so this is the first")
	require.Len(t, got.Approvals, 1)
	assert.Zero(t, h.executes())
	assert.Contains(t, kinds(h.events(p.ID)), EventApprovalDropped)
	_, err = h.approve("dave", p.ID)
	require.ErrorIs(t, err, ErrAlreadyApproved)
	got, err = h.approve("admin", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	assert.ElementsMatch(t, []string{"dave", "admin"}, []string{got.Approvals[0].Username, got.Approvals[1].Username})
	assert.ElementsMatch(t, []string{"admin", "dave"}, accountNames(got.ApproverRecord.Now))
	h.logVerifies()
}

func accountNames(as []Account) []string {
	out := []string{}
	for _, a := range as {
		out = append(out, a.Username)
	}
	return out
}

// One of two left is not enough to wait on, and one of two left with one needed is.
func TestTooFewLeftOfThoseNamedAsksEveryoneWhoMay(t *testing.T) {
	h := newHarness(t)
	h.vouch("alice")
	two := h.taskNaming("scale", 2, "carol", "admin")
	one := h.taskNaming("scale", 1, "carol", "admin")
	h.addUser("dave", "user")
	h.ownedBy("dave")
	assert.Empty(t, h.reload(two.ID).Approvers)
	assert.Equal(t, ids(h.named("admin")), ids(h.reload(one.ID).Approvers))
	assert.Equal(t, []string{two.ID}, h.waitsFor("dave"))
	assert.ElementsMatch(t, []string{one.ID, two.ID}, h.waitsFor("admin"))
}

// Being named for a change is no say in undoing it, whoever named them and whether or not a guard is there to ask.
func TestAnUndoWaitsOnThoseWhoMayApproveWithoutBeingNamed(t *testing.T) {
	for name, setup := range map[string]func(h *harness){
		"the guard still counts them": func(*harness) {},
		"the guard no longer does":    func(h *harness) { h.vouch("nobody") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.addUser("nobody", "user")
			ctx := t.Context()
			p := h.taskNaming("scale", 1, "carol")
			done, err := h.approve("carol", p.ID)
			require.NoError(t, err)
			require.Equal(t, StatusSucceeded, done.Status, done.Error)
			setup(h)

			_, err = h.Undo(ctx, h.person("carol"), p.ID)
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrNotAllowed) || errors.Is(err, ErrNotFound), err)
			undo, err := h.Undo(ctx, h.person("bob"), p.ID)
			require.NoError(t, err, "whoever asked for it may ask for it back")
			assert.Empty(t, undo.Approvers)
			_, err = h.approve("carol", undo.ID)
			require.ErrorIs(t, err, ErrNotFound)
			_, err = h.approve("bob", undo.ID)
			require.ErrorIs(t, err, ErrNotAllowed)
			assert.Empty(t, h.waitsFor("carol"))
			assert.Equal(t, []string{undo.ID}, h.waitsFor("alice"))
			got, err := h.approve("admin", undo.ID)
			require.NoError(t, err)
			assert.Equal(t, StatusSucceeded, got.Status, got.Error)
			h.logVerifies()
		})
	}
}

func TestAnUndoKeepsToThoseNamedWhoMayAnyway(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.taskNaming("scale", 1, "carol", "alice")
	_, err := h.approve("carol", p.ID)
	require.NoError(t, err)
	undo, err := h.Undo(ctx, h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, ids(h.named("alice")), ids(undo.Approvers))
	_, err = h.approve("admin", undo.ID)
	require.ErrorIs(t, err, ErrNotAllowed, "it still narrows it to her")

	h.ownedBy("bob")
	assert.Empty(t, h.reload(undo.ID).Approvers, "until she may not either")
	_, err = h.approve("alice", undo.ID)
	require.ErrorIs(t, err, ErrNotAllowed, "she asked for it, so she may see it and no more")
	got, err := h.approve("bob", undo.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
}

func TestAnUndoThatNeedsTwoAsksEveryoneWhenOneIsLeft(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	p := h.taskNaming("scale", 2, "carol", "alice")
	for _, name := range []string{"carol", "alice"} {
		_, err := h.approve(name, p.ID)
		require.NoError(t, err)
	}
	undo, err := h.Undo(ctx, h.person("admin"), p.ID)
	require.NoError(t, err, "an admin can still undo it")
	assert.Equal(t, 2, undo.ApprovalsRequired)
	assert.Empty(t, undo.Approvers)
	got, err := h.approve("admin", undo.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusApproving, got.Status)
	got, err = h.approve("alice", undo.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
}

func TestATeamCountsForThoseOfItWhoMayUndo(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	team := uuid.NewString()
	h.exec(`INSERT INTO teams (id, name, created_by) VALUES ($1, 'Platform', $2)`, team, h.users["admin"].ID)
	for _, name := range []string{"alice", "carol"} {
		h.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, team, h.users[name].ID)
	}
	req := h.request("bob", "scale")
	req.Origin, req.Rule = Origin(OriginTaskRun, uuid.NewString()), Rule{Approvers: []ApproverRef{{Type: ApproverTeam, ID: team}}}
	p := h.propose(req)
	assert.Equal(t, []string{p.ID}, h.waitsFor("carol"))
	assert.Equal(t, []string{team}, ids(h.reload(p.ID).Approvers))
	_, err := h.approve("carol", p.ID)
	require.NoError(t, err)
	undo, err := h.Undo(ctx, h.person("alice"), p.ID)
	require.NoError(t, err)
	assert.Equal(t, ids(h.named("alice")), ids(undo.Approvers), "carol is in the team and may not approve without it")
	assert.Empty(t, h.waitsFor("carol"))
	assert.Equal(t, []string{undo.ID}, h.waitsFor("alice"))
}
