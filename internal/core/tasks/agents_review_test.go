package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
)

const reviewBoss = "6f1c1c1e-0000-4000-8000-00000000000c"

// An admin's agent on someone else's account goes on, and still answers them, after they stop being an admin.
func TestReviewADemotedAdminLosesTheAccountsAccess(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.svc.access = NewFlatAccess(h.users, h.robots, isSystem)
	boss := admin(reviewBoss)
	h.addUser(t, boss)
	h.addAccount(t, account(robotID, "", [2]string{"assets", "view"}, [2]string{"assets", "query"}))
	in := ordersTask()
	in.RunAsServiceAccountID = robotID
	task, err := h.svc.Create(ctx, Actor{Principal: asUser(boss)}, in)
	if err != nil {
		t.Fatal(err)
	}
	member := person(reviewBoss, [2]string{"tasks", "view"})
	h.users.byID[reviewBoss] = member
	if _, err := h.svc.RunNow(ctx, Actor{Principal: asUser(member)}, task.ID); err == nil {
		t.Fatal("they may no longer run it, which holds")
	}
	if n, err := h.svc.store.enqueueDue(ctx, task.NextRunAt.Add(time.Second)); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE task_runs SET scheduled_for = NOW() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("q", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT 1"})), done("What the account may read."),
	}
	run := h.runOne(t)
	got, err := h.svc.GetRun(ctx, run.ID, asUser(member))
	if err != nil {
		t.Fatal(err)
	}
	if run.Status == StatusSucceeded && got.Result != nil {
		t.Errorf("a member with only tasks:view gets a new result read as %s (queries %d)", run.RunAs.ID, run.Usage.Queries)
	}
}

// accountAgent is an administrator's agent that runs as an account someone else made.
func accountAgent(t *testing.T, h *harness) *Task {
	t.Helper()
	h.svc.access = NewFlatAccess(h.users, h.robots, isSystem)
	boss := admin(reviewBoss)
	h.addUser(t, boss)
	h.addAccount(t, account(robotID, "", [2]string{"assets", "view"}, [2]string{"assets", "query"}))
	in := ordersTask()
	in.RunAsServiceAccountID = robotID
	task, err := h.svc.Create(t.Context(), Actor{Principal: asUser(boss)}, in)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestAnAgentPausesWhenItsOwnerLosesItsAccount(t *testing.T) {
	for name, lose := range map[string]struct {
		how  func(t *testing.T, h *harness, task *Task)
		says string
	}{
		"no longer an administrator": {func(_ *testing.T, h *harness, _ *Task) { h.users.byID[reviewBoss] = person(reviewBoss) }, "owns this agent and may no longer run agents as the service account"},
		"switched off":               {func(_ *testing.T, h *harness, _ *Task) { h.users.byID[reviewBoss].Active = false }, "owns this agent and may no longer run agents as the service account"},
		"removed": {func(t *testing.T, h *harness, task *Task) {
			if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE tasks SET owner_user_id = NULL WHERE id = $1`, task.ID); err != nil {
				t.Fatal(err)
			}
		}, "has no owner any more"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			ctx := t.Context()
			task := accountAgent(t, h)
			if _, err := insertManualRun(ctx, h.svc.store.db, task.ID, "user:boss"); err != nil {
				t.Fatal(err)
			}
			lose.how(t, h, task)
			run := h.runOne(t)
			if run.Status != StatusFailed || run.ErrorCode != CodeRunAsUnavailable || !strings.Contains(run.Error, lose.says) || len(h.model.turns) != 0 {
				t.Errorf("the run: %s %s %q, %d model turns", run.Status, run.ErrorCode, run.Error, len(h.model.turns))
			}
			got, err := h.svc.Get(ctx, task.ID)
			if err != nil || got.Enabled || got.DisabledReason != run.Error {
				t.Errorf("the agent: enabled %v, because %q: %v", got.Enabled, got.DisabledReason, err)
			}
		})
	}
}

func TestARunEndsWhenItsOwnerLosesItsAccount(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task := accountAgent(t, h)
	if _, err := insertManualRun(ctx, h.svc.store.db, task.ID, "user:boss"); err != nil {
		t.Fatal(err)
	}
	query := reply(toolCall("q", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT 1"}))
	h.model.replies = []func(llm.Turn) *llm.Reply{
		func(turn llm.Turn) *llm.Reply {
			h.users.byID[reviewBoss] = person(reviewBoss)
			return query(turn)
		},
		done("What the account may read."),
	}
	run := h.runOne(t)
	if run.Status != StatusFailed || run.ErrorCode != CodeRunAsUnavailable || run.Usage.Queries != 0 {
		t.Errorf("the run: %s %s, %d queries", run.Status, run.ErrorCode, run.Usage.Queries)
	}
	if got, err := h.svc.Get(ctx, task.ID); err != nil || got.Enabled || !strings.Contains(got.DisabledReason, "may no longer run agents as the service account") {
		t.Errorf("the agent: %+v %v", got, err)
	}
}

// An agent someone else has saved since is not paused for what its earlier owner lost.
func TestALostAccountDoesNotPauseTheNextOwnersAgent(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task := accountAgent(t, h)
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE tasks SET run_as_type = 'user', run_as_id = $2::text, owner_user_id = $2::uuid WHERE id = $1`, task.ID, h.alice.Principal.ID()); err != nil {
		t.Fatal(err)
	}
	h.svc.pauseBroken(ctx, task, "its earlier owner may not")
	if got, err := h.svc.Get(ctx, task.ID); err != nil || !got.Enabled {
		t.Errorf("paused: %+v %v", got, err)
	}
}

func TestAnOwnerReadsAnAccountsResultsOnlyWhileTheyMayUseIt(t *testing.T) {
	robots := &fakeAccounts{byID: map[string]*serviceaccount.ServiceAccount{robotID: account(robotID, "maker")}}
	a := NewFlatAccess(nil, robots, isSystem)
	as := func(owner *TaskOwner, id string) *Task {
		return &Task{Owner: owner, RunAs: RunAs{Type: RunAsServiceAccount, ID: id}}
	}
	for name, c := range map[string]struct {
		viewer auth.Principal
		task   *Task
		want   bool
	}{
		"its maker":                    {asUser(person("maker")), as(userOwner("maker"), robotID), true},
		"one who was an administrator": {asUser(person("boss")), as(userOwner("boss"), robotID), false},
		"an administrator":             {asUser(admin("boss")), as(userOwner("boss"), robotID), true},
		"the account itself":           {serviceAccountPrincipal(account(robotID, "maker")), as(accountOwner(robotID), robotID), true},
		"an account that is gone":      {asUser(person("maker")), as(userOwner("maker"), otherID), false},
	} {
		if got := a.MayRead(t.Context(), c.viewer, c.task); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestAChangeIsRefusedOnceTheOwnerLosesTheAccount(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	sa := account(robotID, a.aliceU.ID)
	a.addAccount(t, sa)
	in := writeTask(scaleBinding())
	in.RunAsServiceAccountID = robotID
	task := a.mustCreate(t, in)
	p := &actions.Proposal{TaskID: task.ID, RunAs: actions.RunAs{Type: task.RunAs.Type, ID: task.RunAs.ID}, Source: servedSource, Action: "scale", Params: scaleCall("api", 4).Params}
	if err := a.svc.Guard().Allowed(ctx, p); err != nil {
		t.Fatal(err)
	}
	sa.CreatedBy = nil
	if err := a.svc.Guard().Allowed(ctx, p); err == nil || !strings.Contains(err.Error(), "may no longer run agents as the service account") {
		t.Errorf("the change is let through: %v", err)
	}
}

func TestAWatchedAlertPausesAnAgentWhoseOwnerLostItsAccount(t *testing.T) {
	a, g := newWatchHarness(t)
	ctx := t.Context()
	sa := account(robotID, a.aliceU.ID)
	a.addAccount(t, sa)
	in := alertSourceTask("on an account", ProviderGrafana, nil)
	in.RunAsServiceAccountID = robotID
	task := a.mustCreate(t, in)
	a.poll(t)
	sa.CreatedBy = nil
	g.set(false, firingAlert("x", "DiskFull"))
	a.poll(t)
	got, err := a.svc.Get(ctx, task.ID)
	if err != nil || got.Enabled || !strings.Contains(got.DisabledReason, "may no longer run agents as the service account") {
		t.Errorf("enabled %v, because %q: %v", got.Enabled, got.DisabledReason, err)
	}
}

func claimable(t *testing.T, h *harness) *Run {
	t.Helper()
	r, err := h.svc.store.claimRun(t.Context(), h.svc.replica, h.svc.cfg.MaxConcurrentRuns)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Saving an agent as paused leaves the run that waits, which then starts.
func TestReviewSavingAsPausedStopsWaitingRuns(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := h.svc.store.enqueueDue(ctx, task.NextRunAt.Add(time.Second)); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE task_runs SET scheduled_for = NOW() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	in, off := ordersTask(), false
	in.Enabled = &off
	saved, err := h.svc.Update(ctx, h.alice, task.ID, in)
	if err != nil || saved.Enabled {
		t.Fatal(saved, err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{done("I ran while paused.")}
	r := claimable(t, h)
	if r == nil {
		return
	}
	h.svc.execute(ctx, r)
	got, _ := h.svc.GetRun(ctx, r.ID, reader)
	t.Errorf("a scheduled run of a paused agent ran: %s, model turns %d", got.Status, len(h.model.turns))
}

// A run asked for before a takeover starts after it, with the new owner's access.
func TestReviewARunWaitingBeforeATakeoverDoesNotUseTheNewOwnersAccess(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	boss := admin(reviewBoss)
	h.addUser(t, boss)
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	in, off := ordersTask(), false
	in.Enabled = &off
	if _, err := h.svc.Update(ctx, Actor{Principal: asUser(boss)}, task.ID, in); err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{done("Ran.")}
	r := claimable(t, h)
	if r == nil {
		return
	}
	h.svc.execute(ctx, r)
	got, _ := h.svc.GetRun(ctx, r.ID, reader)
	t.Errorf("alice's request ran as %s on an agent its new owner saved as paused: requested by %s, %s", got.RunAs.ID, got.RequestedBy, got.Status)
}

// An event decided while Pause commits leaves a waiting run. The insert is what decide does after it read the agent as on.
func TestReviewARunQueuedAsTheAgentIsPausedDoesNotStart(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task, err := a.svc.Create(ctx, a.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := a.svc.store.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if err := lockTaskEvents(ctx, tx, task.ID); err != nil {
		t.Fatal(err)
	}
	cur, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1`, task.ID))
	if err != nil || !cur.Enabled {
		t.Fatal(cur, err)
	}
	if _, err := a.svc.Pause(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := insertEventRun(ctx, tx, task.ID, &triggerDetail{Alerts: []*AlertEvent{{Origin: AlertOriginWatch, Event: "alert.firing"}}}, a.clock.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := claimable(t, a.harness); r != nil {
		t.Errorf("the run of a paused agent is claimed: %s", r.Status)
	}
}

func TestAPausedAgentIsNotRunByHand(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	stale := *task
	paused, err := h.svc.Pause(ctx, h.alice, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); !errors.Is(err, ErrPaused) {
		t.Errorf("run now: %v", err)
	}
	if _, err := h.svc.store.inTx(ctx, func(tx pgx.Tx) (string, error) { return "", stillRuns(ctx, tx, &stale) }); !errors.Is(err, ErrPaused) {
		t.Errorf("paused after it was read as on: %v", err)
	}
	if r, err := h.svc.Rights(ctx, h.alice, paused); err != nil || !errors.Is(r[0].Run, ErrPaused) || r[0].Resume != nil {
		t.Errorf("what alice may do: %+v %v", r, err)
	}
	if _, err := h.svc.Resume(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Errorf("and once it is on again: %v", err)
	}
}

// Whatever happens between claiming a run and starting it, it never starts on an agent that was paused or taken over.
func TestAClaimedRunIsHeldToTheAgentItWasClaimedFor(t *testing.T) {
	boss := admin(reviewBoss)
	for name, c := range map[string]struct {
		meanwhile func(h *harness, id string) error
		says      string
	}{
		"paused": {func(h *harness, id string) error {
			_, err := h.svc.store.db.Exec(context.Background(), `UPDATE tasks SET enabled = false WHERE id = $1`, id)
			return err
		}, reasonPausedFirst},
		"taken over": {func(h *harness, id string) error {
			_, err := h.svc.Update(context.Background(), Actor{Principal: asUser(boss)}, id, ordersTask())
			return err
		}, reasonTakenOver},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			ctx := t.Context()
			h.addUser(t, boss)
			task, err := h.svc.Create(ctx, h.alice, ordersTask())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
				t.Fatal(err)
			}
			r := claimable(t, h)
			if r == nil || r.RunAs.ID != h.alice.Principal.ID() {
				t.Fatalf("claimed %+v", r)
			}
			if err := c.meanwhile(h, task.ID); err != nil {
				t.Fatal(err)
			}
			h.svc.execute(ctx, r)
			got, err := h.svc.GetRun(ctx, r.ID, reader)
			if err != nil || got.Status != StatusCancelled || got.Error != c.says || got.RunAs.ID != h.alice.Principal.ID() || len(h.model.turns) != 0 {
				t.Errorf("%s %q as %s, %d model turns: %v", got.Status, got.Error, got.RunAs.ID, len(h.model.turns), err)
			}
		})
	}
}

func TestATakeoverCancelsWaitingRunsOfAnAgentThatStaysOn(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	boss := admin(reviewBoss)
	h.addUser(t, boss)
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	asked, err := h.svc.RunNow(ctx, h.alice, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Her own edit leaves her run waiting
	if _, err := h.svc.Update(ctx, h.alice, task.ID, ordersTask()); err != nil {
		t.Fatal(err)
	}
	if got, err := h.svc.GetRun(ctx, asked.ID, reader); err != nil || got.Status != StatusPending {
		t.Fatalf("after her own edit: %+v %v", got, err)
	}
	if _, err := h.svc.Update(ctx, Actor{Principal: asUser(boss)}, task.ID, ordersTask()); err != nil {
		t.Fatal(err)
	}
	if got, err := h.svc.GetRun(ctx, asked.ID, reader); err != nil || got.Status != StatusCancelled || got.Error != reasonTakenOver {
		t.Errorf("after the takeover: %+v %v", got, err)
	}
	stale := *task
	if _, err := h.svc.store.inTx(ctx, func(tx pgx.Tx) (string, error) { return "", stillRuns(ctx, tx, &stale) }); !errors.Is(err, ErrNotRunAs) {
		t.Errorf("asked for as it was taken over: %v", err)
	}
	if err := h.svc.store.setEnabled(ctx, task.ID, true, "", nil, false, &stale); !errors.Is(err, errTaskTakenOver) {
		t.Errorf("resumed as it was taken over: %v", err)
	}
}
