package actions

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// withTasks adds the tables tasks are kept in, linked as they are where they exist, and one task.
func (h *harness) withTasks() string {
	h.t.Helper()
	id := uuid.NewString()
	h.exec(`CREATE TABLE tasks (id UUID PRIMARY KEY)`)
	h.exec(`ALTER TABLE task_action_proposals ADD CONSTRAINT task_action_proposals_task_id_fkey FOREIGN KEY (task_id) REFERENCES tasks(id) ON DELETE SET NULL`)
	h.exec(`INSERT INTO tasks (id) VALUES ($1)`, id)
	return id
}

// taskRequest is a change a run of a task asks for as bob.
func (h *harness) taskRequest(task, tool string) Request {
	req := h.request("bob", tool)
	req.Origin, req.TaskID, req.TaskName = Origin(OriginTaskRun, uuid.NewString()), task, "On-call"
	return req
}

func (h *harness) tx(fn func(tx pgx.Tx) error) {
	h.t.Helper()
	require.NoError(h.t, h.inTx(h.t.Context(), fn))
}

func TestAnOriginWithNoGuardIsRefused(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	s := NewService(Config{}, h.deps)
	for _, kind := range []OriginKind{OriginChatTurn, OriginMCPCall, OriginTaskRun} {
		for _, tool := range []string{"scale", "workload_status"} {
			req := h.request("bob", tool)
			req.Origin = Origin(kind, "1")
			_, err := s.Propose(ctx, req)
			require.ErrorIs(t, err, ErrNotAllowed, "%s %s", kind, tool)
		}
	}
	p := h.propose(h.request("bob", "scale"))
	_, err := s.Approve(ctx, h.person("alice"), p.ID, p.Version, "")
	require.ErrorIs(t, err, ErrNotAllowed, "what another server took is not sent by one that has no guard for it")
	assert.Zero(t, h.executes())

	require.NoError(t, s.SetGuard(OriginChatTurn, Unguarded{}))
	require.Error(t, s.SetGuard(OriginChatTurn, &fakeGuard{}), "a guard is never replaced")
	require.Error(t, s.SetGuard(OriginMCPCall, nil))
	require.Error(t, s.SetGuard("webhook", Unguarded{}))
	got, err := s.Approve(ctx, h.person("alice"), p.ID, p.Version, "")
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	req := h.request("bob", "scale")
	req.Origin = Origin(OriginMCPCall, "1")
	_, err = s.Propose(ctx, req)
	require.ErrorIs(t, err, ErrNotAllowed, "one kind's guard says nothing about another")
}

// listedPeople is an access system of its own: whoever it lists may approve, whatever roles say.
type listedPeople struct {
	h       *harness
	mu      sync.Mutex
	names   []string
	admin   string
	calls   []string
	lockErr error
}

func (l *listedPeople) note(what string, tx bool) {
	if tx {
		what += " in tx"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, what)
}

func (l *listedPeople) Lock(context.Context, pgx.Tx) error { l.note("lock", true); return l.lockErr }

func (l *listedPeople) Members(_ context.Context, q Queryer, _ string, _ []ApproverRef) ([]Member, error) {
	_, tx := q.(pgx.Tx)
	l.note("members", tx)
	out := []Member{}
	for _, n := range l.names {
		out = append(out, Member{ID: l.h.users[n].ID, Username: n, Admin: n == l.admin, Active: true})
	}
	return out, nil
}

func (l *listedPeople) Holds(_ context.Context, _ Queryer, _, id, _, _ string) (bool, error) {
	return slices.ContainsFunc(l.names, func(n string) bool { return l.h.users[n].ID == id }) || id == l.h.users["bob"].ID, nil
}

func (l *listedPeople) SeesAll(by auth.Principal) bool { return by.ID() == l.h.users[l.admin].ID }

func (l *listedPeople) Approvable(_ context.Context, userID string, arg func(any) string) (string, error) {
	var ids []string
	for _, n := range l.names {
		ids = append(ids, l.h.users[n].ID)
	}
	return arg(userID) + ` = ANY(` + arg(ids) + `)`, nil
}

func TestAnotherAccessSystemSaysWhoMayApprove(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	who := &listedPeople{h: h, names: []string{"bob", "carol"}, admin: "carol"}
	h.deps.People = who

	p := h.propose(h.request("bob", "scale"))
	for _, name := range []string{"admin", "alice"} {
		_, err := h.approve(name, p.ID)
		require.ErrorIs(t, err, ErrNotFound, "%s is an admin or owner by role only", name)
		_, n, err := h.List(ctx, h.principal(name), Filter{})
		require.NoError(t, err)
		assert.Zero(t, n, name)
	}
	_, n, err := h.List(ctx, h.principal("carol"), Filter{Waiting: true})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	got, err := h.approve("carol", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)

	h.hub.served.Policy.SoleAdmin = true
	who.names = []string{"carol"}
	p = h.propose(h.request("bob", "delete_deployment"))
	assert.Equal(t, RuleSoleAdmin, p.ApprovalRule)

	who.lockErr = ErrBusy
	_, err = h.Approve(ctx, h.person("carol"), p.ID, "api")
	require.ErrorIs(t, err, ErrBusy, "no lock, no count")
	who.lockErr, who.calls = nil, nil
	got, err = h.Approve(ctx, h.person("carol"), p.ID, "api")
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	require.GreaterOrEqual(t, len(who.calls), 3)
	assert.Equal(t, []string{"members", "lock in tx", "members in tx"}, who.calls[:3], "the first only says whether carol may know of it, and the count is taken in the approving transaction, after the lock")
}

func TestReachable(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	as := func(name, tool string, rule Rule) error {
		return h.Reachable(ctx, h.principal(name), pipeline, tool, rule)
	}
	only := func(name string) Rule {
		return Rule{Approvers: []ApproverRef{{Type: ApproverUser, ID: h.users[name].ID}}}
	}
	require.NoError(t, as("bob", "scale", Rule{}))
	require.NoError(t, as("bob", "scale", only("carol")))
	require.NoError(t, as("bob", "workload_status", only("carol")), "a read waits for nobody")
	require.NoError(t, as("bob", "delete_deployment", Rule{}), "alice and the admin")
	require.ErrorIs(t, as("alice", "delete_deployment", Rule{}), ErrNotAllowed, "the agent acts as one of the only two")
	require.ErrorIs(t, as("bob", "scale", Rule{Approvals: 3}), ErrNotAllowed)
	require.ErrorIs(t, as("bob", "delete_deployment", only("carol")), ErrNotAllowed)
	h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvers = []string{"alice"} })
	require.ErrorIs(t, as("bob", "scale", only("carol")), ErrNotAllowed, "the runner's policy names someone else")
	h.hub.policy("scale", func(s *pluginserve.ToolSummary) { s.Approvers = nil })

	h.deactivate("carol")
	require.ErrorIs(t, as("bob", "scale", only("carol")), ErrNotAllowed)
	h.switches.set("scale", false)
	require.NoError(t, as("bob", "scale", Rule{}), "saving comes before switching on")

	onlyAdmin(h)
	require.ErrorIs(t, as("bob", "delete_deployment", Rule{}), ErrNotAllowed)
	h.hub.served.Policy.SoleAdmin = true
	require.NoError(t, as("bob", "delete_deployment", Rule{}))

	for name, err := range map[string]error{
		"no such tool":   as("bob", "nothing", Rule{}),
		"a bad rule":     as("bob", "scale", Rule{Approvers: []ApproverRef{{Type: "role", ID: uuid.NewString()}}}),
		"nobody":         h.Reachable(ctx, nil, pipeline, "scale", Rule{}),
		"over the limit": as("bob", "scale", Rule{Approvals: maxApprovals + 1}),
	} {
		require.Error(t, err, name)
		assert.False(t, errors.Is(err, ErrNotAllowed), name)
	}
	_, n, err := h.List(ctx, h.principal("admin"), Filter{})
	require.NoError(t, err)
	assert.Zero(t, n, "asking leaves nothing behind")
}

func TestMarkRefired(t *testing.T) {
	h := newHarness(t)
	task := h.withTasks()
	run := func(id string) string {
		req := h.taskRequest(id, "scale")
		p, err := h.approve("alice", h.propose(req).ID)
		require.NoError(t, err)
		require.Equal(t, StatusSucceeded, p.Status, p.Error)
		return p.ID
	}
	first := run(task)
	h.clock = h.clock.Add(time.Minute)
	second := run(task)
	h.propose(h.taskRequest(task, "scale"))
	kind := h.reload(first).TargetKind
	mark := func(id, kind, name string, window time.Duration) (ok bool) {
		h.tx(func(tx pgx.Tx) (err error) {
			ok, err = MarkRefired(t.Context(), tx, id, kind, name, window, h.clock.Add(time.Minute))
			return err
		})
		return ok
	}
	marked := func() (ids []string) {
		rows, err := h.pool.Query(t.Context(), `SELECT id::text FROM task_action_proposals WHERE refired_at IS NOT NULL ORDER BY executed_at`)
		require.NoError(t, err)
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return ids
	}
	assert.False(t, mark(uuid.NewString(), kind, "api", time.Hour), "another task's")
	assert.False(t, mark(task, "kafka/topic", "api", time.Hour), "another kind")
	assert.False(t, mark(task, kind, "other", time.Hour), "another target")
	assert.False(t, mark(task, kind, "api", 30*time.Second), "too long ago")
	assert.Empty(t, marked())
	assert.True(t, mark(task, kind, "api", time.Hour))
	assert.Equal(t, []string{second}, marked(), "the newest")
	assert.False(t, mark(task, kind, "api", 90*time.Second), "each is marked once, and the older one is outside the window")
	assert.True(t, mark(task, kind, "api", time.Hour))
	assert.Equal(t, []string{first, second}, marked())
	assert.False(t, mark(task, kind, "api", time.Hour), "one that only waits never counts")
}

func TestListForTask(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task := h.withTasks()
	other := uuid.NewString()
	h.exec(`INSERT INTO tasks (id) VALUES ($1)`, other)
	waiting, done := h.propose(h.taskRequest(task, "scale")), h.propose(h.taskRequest(task, "rollout_restart"))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	h.propose(h.taskRequest(other, "scale"))
	h.propose(h.request("bob", "scale"))

	list, n, err := h.ListForTask(ctx, task, Filter{})
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	require.Len(t, list, 2)
	for _, p := range list {
		assert.Equal(t, task, p.TaskID)
		assert.False(t, p.CanApprove)
	}
	list, n, err = h.ListForTask(ctx, task, Filter{Status: []string{StatusPending}, TaskID: task})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, waiting.ID, list[0].ID)
	_, n, err = h.ListForTask(ctx, task, Filter{TaskID: other})
	require.NoError(t, err)
	assert.Zero(t, n, "a filter never widens it")
	_, _, err = h.ListForTask(ctx, "", Filter{})
	require.Error(t, err)
	_, _, err = h.ListForTask(ctx, task, Filter{Waiting: true})
	require.Error(t, err)
}

func TestWhoeverMayReadATaskSeesItsChangesAndGetsNoSay(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task := h.withTasks()
	p := h.propose(h.taskRequest(task, "scale"))
	chat := h.propose(h.request("bob", "scale"))
	carol := h.principal("carol")
	_, err := h.Get(ctx, carol, p.ID)
	require.ErrorIs(t, err, ErrNotFound)

	h.guard.readers = []string{h.users["carol"].ID}
	got, err := h.Get(ctx, carol, p.ID)
	require.NoError(t, err)
	assert.Equal(t, p.ID, got.ID)
	assert.False(t, got.CanApprove)
	es, err := h.Events(ctx, carol, p.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{EventProposed}, kinds(es))
	_, err = h.Get(ctx, carol, chat.ID)
	require.ErrorIs(t, err, ErrNotFound, "no task asked for it")
	_, err = h.Get(ctx, carol, "not-an-id")
	require.ErrorIs(t, err, ErrNotFound)

	o := h.can("carol", p.ID, time.Minute)
	for _, no := range []Option{o.Approve, o.Reject, o.Replan, o.Undo} {
		assert.Equal(t, "not_allowed", no.Code)
	}
	_, err = h.approve("carol", p.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = h.Reject(ctx, h.person("carol"), p.ID, "no")
	require.ErrorIs(t, err, ErrNotFound)
	_, n, err := h.List(ctx, carol, Filter{Waiting: true})
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.True(t, h.see("alice", p.ID).CanApprove, "whoever may approve it still may")
}

func TestTheSentenceNamesTheAgentAndWhomItRunsAs(t *testing.T) {
	p := &Proposal{TaskName: "On-call", RunAs: RunAs{Name: "bob"}, Action: "scale_up", Target: "deployment/api", Source: "k8s", ApprovalReason: "Read customers.email"}
	assert.Equal(t, `Agent "On-call" wants to run scale up (deployment/api) on k8s as bob. It needs approval because: Read customers.email. Approve or decline it in Marmot.`, ApprovalSentence(p))
	p.RunAs.Name, p.ApprovalReason = "", ""
	assert.Equal(t, `Agent "On-call" wants to run scale up (deployment/api) on k8s. Approve or decline it in Marmot.`, ApprovalSentence(p))
}

func TestCountsForTask(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, other := h.withTasks(), uuid.NewString()
	h.exec(`INSERT INTO tasks (id) VALUES ($1)`, other)
	h.propose(h.taskRequest(task, "scale"))
	done := h.propose(h.taskRequest(task, "rollout_restart"))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	h.propose(h.taskRequest(other, "scale"))

	counts, err := h.CountsForTask(ctx, task, Filter{Status: []string{StatusPending}})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{StatusPending: 1, StatusSucceeded: 1}, counts)
	_, err = h.CountsForTask(ctx, "", Filter{})
	require.Error(t, err)
	_, err = h.CountsForTask(ctx, task, Filter{Waiting: true})
	require.Error(t, err)
}

func TestEventsForTask(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, other := h.withTasks(), uuid.NewString()
	h.exec(`INSERT INTO tasks (id) VALUES ($1)`, other)
	waiting, done := h.propose(h.taskRequest(task, "scale")), h.propose(h.taskRequest(task, "rollout_restart"))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	_, err = h.Propose(ctx, h.taskRequest(task, "workload_status"))
	require.NoError(t, err)
	h.propose(h.taskRequest(other, "scale"))

	read := func(name string, limit, offset int) ([]Event, int) {
		t.Helper()
		es, n, err := h.EventsForTask(ctx, h.principal(name), task, limit, offset)
		require.NoError(t, err)
		for _, e := range es {
			assert.Equal(t, task, e.TaskID)
		}
		return es, n
	}
	all, total := read("admin", 100, 0)
	require.Len(t, all, total)
	assert.Contains(t, kinds(all), EventRead, "what it read is no change")
	assert.Greater(t, all[0].Seq, all[total-1].Seq, "newest first")
	var paged []Event
	for offset := 0; offset < total; offset += 2 {
		page, n := read("admin", 2, offset)
		assert.Equal(t, total, n)
		paged = append(paged, page...)
	}
	assert.Equal(t, all, paged)

	some, n := read("alice", 100, 0)
	assert.Len(t, some, n)
	assert.Less(t, n, total)
	for _, e := range some {
		assert.Contains(t, []string{waiting.ID, done.ID}, e.ProposalID, "only of changes she may see")
	}
	_, n = read("carol", 100, 0)
	assert.Zero(t, n)
	h.guard.readers = []string{h.users["carol"].ID}
	_, n = read("carol", 100, 0)
	assert.Equal(t, total, n, "whoever may read the task gets all of it")
	_, _, err = h.EventsForTask(ctx, h.principal("admin"), "", 10, 0)
	require.Error(t, err)
}

func TestDeletingATaskClosesWhatWaitsAndKeepsItsHistory(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task := h.withTasks()
	done, err := h.approve("alice", h.propose(h.taskRequest(task, "scale")).ID)
	require.NoError(t, err)
	waiting := h.propose(h.taskRequest(task, "scale"))
	kept := h.propose(h.request("bob", "scale"))

	h.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, task); err != nil {
			return err
		}
		if err := CloseOpen(ctx, tx, task, "The agent was deleted", "user:bob", h.clock); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, task)
		return err
	})

	got := h.reload(waiting.ID)
	assert.Equal(t, StatusRefused, got.Status)
	assert.Equal(t, "The agent was deleted", got.Error)
	assert.Equal(t, StatusPending, h.reload(kept.ID).Status)
	for _, id := range []string{waiting.ID, done.ID} {
		p := h.reload(id)
		assert.Empty(t, p.TaskID)
		assert.Equal(t, "On-call", p.TaskName)
		for _, e := range h.events(id) {
			assert.Equal(t, task, e.TaskID, "the log still says which task it was")
		}
	}
	assert.Equal(t, "On-call", h.detail(done.ID, EventProposed)["task_name"])

	undo, err := h.Undo(ctx, h.person("alice"), done.ID)
	require.NoError(t, err)
	assert.Equal(t, "On-call", undo.TaskName)
	undo, err = h.approve("alice", undo.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, undo.Status, undo.Error)

	h.guard.allowed = errors.New("the agent is gone")
	_, err = h.Undo(ctx, h.person("alice"), undo.ID)
	require.Error(t, err)
	h.logVerifies()
}

// Someone approving at the moment a task is deleted either comes first or finds the change closed. Neither waits on the other for ever.
func TestDeletingATaskWhileItsChangeIsApproved(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task := h.withTasks()
	for range 5 {
		p := h.propose(h.taskRequest(task, "scale"))
		before := h.executes()
		alice := h.person("alice")
		var wg sync.WaitGroup
		var approveErr, closeErr error
		wg.Go(func() { _, approveErr = h.Service.Approve(ctx, alice, p.ID, p.Version, "") })
		wg.Go(func() {
			closeErr = h.inTx(ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, task); err != nil {
					return err
				}
				if err := CloseOpen(ctx, tx, task, "The agent was deleted", "user:bob", h.clock); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, task)
				return err
			})
		})
		wg.Wait()
		require.NoError(t, closeErr)
		got := h.reload(p.ID)
		if approveErr != nil {
			require.ErrorIs(t, approveErr, ErrClosed)
			assert.Equal(t, StatusRefused, got.Status)
			assert.Equal(t, before, h.executes())
		} else {
			assert.Equal(t, StatusSucceeded, got.Status, got.Error)
			assert.Equal(t, before+1, h.executes())
		}
		h.exec(`INSERT INTO tasks (id) VALUES ($1)`, task)
	}
	h.logVerifies()
}
