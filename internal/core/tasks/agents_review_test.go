package tasks

import (
	"strings"
	"testing"
	"time"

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
			if _, err := h.svc.store.insertManualRun(ctx, task.ID, "user:boss"); err != nil {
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
	if _, err := h.svc.store.insertManualRun(ctx, task.ID, "user:boss"); err != nil {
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
