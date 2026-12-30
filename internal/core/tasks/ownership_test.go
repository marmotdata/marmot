package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
)

// changes is every method that changes a task because someone asked. Each may fail for the state the task is in: only ErrNotOwner says that it was not theirs to change.
var changes = map[string]func(ctx context.Context, s *Service, a Actor, taskID, runID string) error{
	"Update": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.Update(ctx, a, id, ordersTask())
		return err
	},
	"Rename": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.Rename(ctx, a, id, "renamed")
		return err
	},
	"Pause": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.Pause(ctx, a, id)
		return err
	},
	"Resume": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.Resume(ctx, a, id)
		return err
	},
	"RunNow": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.RunNow(ctx, a, id)
		return err
	},
	"CancelRun": func(ctx context.Context, s *Service, a Actor, _, runID string) error {
		_, err := s.CancelRun(ctx, a, runID)
		return err
	},
	"RunHeldEvents": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.RunHeldEvents(ctx, a, id)
		return err
	},
	"DiscardHeldEvents": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.DiscardHeldEvents(ctx, a, id)
		return err
	},
	"PauseTaskActions": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.PauseTaskActions(ctx, a, id, "why")
		return err
	},
	"ResumeTaskActions": func(ctx context.Context, s *Service, a Actor, id, _ string) error {
		_, err := s.ResumeTaskActions(ctx, a, id)
		return err
	},
	"Delete": func(ctx context.Context, s *Service, a Actor, id, _ string) error { return s.Delete(ctx, a, id) },
}

func TestOnlyTheOwnerOrAnAdminChangesATask(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.addUser(t, person(bobID))
	boss := admin("6f1c1c1e-0000-4000-8000-00000000000c")
	h.addUser(t, boss)
	manage := [2]string{"tasks", "manage"}
	h.addAccount(t, account(robotID, bobID, manage))
	h.addAccount(t, account(otherID, bobID, manage))
	member := Actor{Principal: asUser(person(bobID, manage, [2]string{"tasks", "read"}))}
	robot := Actor{Principal: serviceAccountPrincipal(h.robots.byID[robotID])}
	other := Actor{Principal: serviceAccountPrincipal(h.robots.byID[otherID])}
	unpermitted := Actor{Principal: serviceAccountPrincipal(account(robotID, bobID, [2]string{"tasks", "view"}))}
	asBoss := Actor{Principal: asUser(boss)}

	for name, change := range changes {
		// Who else the task names never makes it theirs to change
		for _, c := range []struct {
			task     string
			set      string
			mayAlice bool
			mayRobot bool
		}{
			{"alice's", ``, true, false},
			{"alice's, running as bob", `, run_as_type = 'user', run_as_id = '` + bobID + `'`, true, false},
			{"alice's, running as bob's account", `, run_as_type = 'service_account', run_as_id = '` + robotID + `'`, true, false},
			{"alice's, reporting to bob", `, reports_to_user_id = '` + bobID + `'`, true, false},
			{"nobody's", `, owner_user_id = NULL`, false, false},
			{"nobody's, running as bob's account", `, owner_user_id = NULL, run_as_type = 'service_account', run_as_id = '` + robotID + `'`, false, false},
			{"the account's", `, owner_user_id = NULL, owner_service_account_id = '` + robotID + `', run_as_type = 'service_account', run_as_id = '` + robotID + `'`, false, true},
			{"the account's, running as alice", `, owner_user_id = NULL, owner_service_account_id = '` + robotID + `'`, false, true},
		} {
			for _, who := range []struct {
				name  string
				actor Actor
				may   bool
			}{
				{"alice", h.alice, c.mayAlice},
				// Bob made both accounts, which gives him nothing over what they own
				{"another member", member, false},
				{"a service account", robot, c.mayRobot},
				{"the same account without tasks:manage", unpermitted, false},
				{"another service account", other, false},
				{"nobody", Actor{}, false},
				{"an administrator", asBoss, true},
			} {
				task, err := h.svc.Create(ctx, h.alice, ordersTask())
				if err != nil {
					t.Fatal(err)
				}
				run, err := h.svc.RunNow(ctx, h.alice, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.svc.store.db.Exec(ctx, `UPDATE tasks SET enabled = enabled`+c.set+` WHERE id = $1`, task.ID); err != nil {
					t.Fatal(err)
				}
				err = change(ctx, h.svc, who.actor, task.ID, run.ID)
				if refused := errors.Is(err, ErrNotOwner); refused == who.may {
					t.Errorf("%s by %s on a task that is %s: %v", name, who.name, c.task, err)
				}
				if !who.may {
					after, err := h.svc.store.getTask(ctx, task.ID)
					if err != nil || after.Name != task.Name || !after.Enabled || after.ActionsPaused || !after.UpdatedAt.Equal(task.UpdatedAt) {
						t.Errorf("%s by %s was refused and changed the task: %+v %v", name, who.name, after, err)
					}
					if waiting, err := h.svc.store.getRun(ctx, run.ID, false); err != nil || waiting.Status != StatusPending {
						t.Errorf("%s by %s was refused and changed the run: %+v %v", name, who.name, waiting, err)
					}
				}
				if _, err := h.svc.store.db.Exec(ctx, `DELETE FROM tasks`); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// Anyone who may manage tasks makes their own, whatever they name in it, and gets nothing over anyone else's by it.
func TestATaskIsItsSaversWhateverItNames(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	bob := person(bobID)
	h.addUser(t, bob)
	h.robots.byID[robotID] = account(robotID, h.alice.Principal.ID())
	in := ordersTask()
	in.RunAsServiceAccountID = robotID
	in.ReportsTo = &ReportsTo{Type: ApproverUser, ID: h.alice.Principal.ID()}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil || !task.Owner.is(RunAsUser, h.alice.Principal.ID()) {
		t.Fatalf("alice's: %+v %v", task, err)
	}
	if _, err := h.svc.Update(ctx, Actor{Principal: asUser(bob)}, task.ID, ordersTask()); !errors.Is(err, ErrNotOwner) {
		t.Errorf("bob takes it over by saving it: %v", err)
	}
	// An administrator who saves it owns it, so its old owner no longer changes what now runs with their access
	boss := admin("6f1c1c1e-0000-4000-8000-00000000000c")
	h.addUser(t, boss)
	taken, err := h.svc.Update(ctx, Actor{Principal: asUser(boss)}, task.ID, ordersTask())
	if err != nil || !taken.Owner.is(RunAsUser, boss.ID) || taken.RunAs.ID != boss.ID {
		t.Fatalf("taken over: %+v %v", taken, err)
	}
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, "mine"); !errors.Is(err, ErrNotOwner) {
		t.Errorf("alice still changes it: %v", err)
	}
	// Deleting the owner's account leaves it to administrators
	if _, err := h.svc.store.db.Exec(ctx, `DELETE FROM users WHERE id = $1`, boss.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pause(ctx, Actor{Principal: asUser(person(boss.ID))}, task.ID); !errors.Is(err, ErrNotOwner) {
		t.Errorf("an ownerless task was paused: %v", err)
	}
	if _, err := h.svc.Pause(ctx, Actor{Principal: asUser(admin(bobID))}, task.ID); err != nil {
		t.Errorf("an administrator pauses it: %v", err)
	}
}

// What the service starts by itself asks nobody: a task whose owner is gone keeps its schedule.
func TestScheduledRunsNeedNoOwner(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE tasks SET owner_user_id = NULL WHERE id = $1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := h.svc.store.enqueueDue(ctx, task.NextRunAt.Add(time.Second)); err != nil || n != 1 {
		t.Errorf("queued %d: %v", n, err)
	}
}

func TestFlatMayChange(t *testing.T) {
	const owner = "6f1c1c1e-0000-4000-8000-000000000001"
	a := NewFlatAccess(nil, nil, isSystem)
	mine, robots := &Task{Owner: userOwner(owner)}, &Task{Owner: accountOwner(robotID)}
	manage := [2]string{"tasks", "manage"}
	for name, c := range map[string]struct {
		p    auth.Principal
		t    *Task
		want bool
	}{
		"the owner":                      {asUser(person(owner)), mine, true},
		"an administrator":               {asUser(admin(bobID)), mine, true},
		"a member":                       {asUser(person(bobID, [2]string{"tasks", "manage"})), mine, false},
		"nobody":                         {nil, mine, false},
		"no task":                        {asUser(admin(bobID)), nil, false},
		"no owner and no id":             {asUser(person("")), &Task{}, false},
		"an account with the same id":    {serviceAccountPrincipal(account(owner, "", manage)), mine, false},
		"the account that owns it":       {serviceAccountPrincipal(account(robotID, "", manage)), robots, true},
		"it, without tasks:manage":       {serviceAccountPrincipal(account(robotID, "")), robots, false},
		"another account":                {serviceAccountPrincipal(account(otherID, "", manage)), robots, false},
		"a person with the account's id": {asUser(person(robotID, manage)), robots, false},
		"an administrator of accounts":   {asUser(admin(bobID)), robots, true},
		"an account with no id":          {serviceAccountPrincipal(account("", "", manage)), &Task{Owner: accountOwner("")}, false},
		"the operator":                   {auth.NewOperatorPrincipal(), &Task{Owner: &TaskOwner{ID: auth.OperatorPrincipalID}}, false},
		"who it runs as, not its owner":  {asUser(person(bobID)), &Task{Owner: userOwner(owner), RunAs: RunAs{Type: RunAsUser, ID: bobID}}, false},
	} {
		if got := a.MayChange(t.Context(), c.p, c.t); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Automation manages what it creates: a service account's tasks are its own, across every way of changing them, and come with nothing over anyone else's.
func TestAServiceAccountManagesTheTasksItCreates(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	manage := [2]string{"tasks", "manage"}
	h.addAccount(t, account(robotID, h.alice.Principal.ID(), manage))
	robot := Actor{Principal: serviceAccountPrincipal(h.robots.byID[robotID])}
	task, err := h.svc.Create(ctx, robot, ordersTask())
	want := TaskOwner{Type: RunAsServiceAccount, ID: robotID, Name: robotID}
	if err != nil || task.Owner == nil || *task.Owner != want || task.RunAs.ID != robotID {
		t.Fatalf("created: %+v %v", task, err)
	}
	if got, err := json.Marshal(task); err != nil || !strings.Contains(string(got), `"owner":{"type":"service_account","id":"`+robotID+`","name":"`+robotID+`"}`) {
		t.Errorf("one shape for every owner: %s %v", got, err)
	}
	in := ordersTask()
	in.Prompt = "How many orders are late?"
	if task, err = h.svc.Update(ctx, robot, task.ID, in); err != nil || task.Owner == nil || *task.Owner != want {
		t.Fatalf("saved again: %+v %v", task, err)
	}
	mine, _, _, err := h.svc.List(ctx, ListFilter{Owner: OwnerOf(robot)})
	if err != nil || len(mine) != 1 || !mine[0].Owner.is(RunAsServiceAccount, robotID) {
		t.Errorf("its own list: %+v %v", mine, err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{done("Twelve orders are late, says the test.")}
	run, err := h.svc.RunNow(ctx, robot, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.runOne(t)
	if got, err := h.svc.GetRun(ctx, run.ID, robot.Principal); err != nil || got.Result == nil {
		t.Errorf("it reads what its task found: %+v %v", got, err)
	}
	if got, err := h.svc.GetRun(ctx, run.ID, h.alice.Principal); err != nil || got.Result != nil {
		t.Errorf("the person who made the account reads it: %+v %v", got, err)
	}

	// Alice may run her task as the account she made. That does not give the account her task or what it finds.
	in.Name, in.RunAsServiceAccountID = "hers", robotID
	hers, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pause(ctx, robot, hers.ID); !errors.Is(err, ErrNotOwner) {
		t.Errorf("the account pauses alice's task: %v", err)
	}
	if h.access.MayRead(ctx, robot.Principal, hers) {
		t.Error("the account reads what alice's task finds")
	}

	// An administrator who saves it takes it over, as with a person's
	boss := admin("6f1c1c1e-0000-4000-8000-00000000000c")
	h.addUser(t, boss)
	taken, err := h.svc.Update(ctx, Actor{Principal: asUser(boss)}, task.ID, ordersTask())
	if err != nil || !taken.Owner.is(RunAsUser, boss.ID) || taken.RunAs.ID != boss.ID {
		t.Fatalf("taken over: %+v %v", taken, err)
	}
	if _, err := h.svc.Rename(ctx, robot, task.ID, "mine"); !errors.Is(err, ErrNotOwner) {
		t.Errorf("the account still changes it: %v", err)
	}
	if got, err := h.svc.GetRun(ctx, run.ID, asUser(boss)); err != nil || got.Result == nil {
		t.Errorf("an administrator reads every result: %+v %v", got, err)
	}
	if err := h.svc.Delete(ctx, robot, task.ID); !errors.Is(err, ErrNotOwner) {
		t.Errorf("the account deletes it: %v", err)
	}
}

// The accounts here are the real ones, because removing one only marks it and so never clears what refers to it.
func TestTasksOfADeactivatedOrRemovedAccountStopAndSayWhy(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	accounts := serviceaccount.NewPostgresRepository(h.svc.store.db)
	h.access.FlatAccess = NewFlatAccess(h.users, accounts, isSystem)
	h.svc.accounts = accounts
	h.addAccount(t, account(robotID, ""))
	robot := Actor{Principal: serviceAccountPrincipal(account(robotID, "", [2]string{"tasks", "manage"}))}
	task, err := h.svc.Create(ctx, robot, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	// stops runs the task on its schedule and wants it paused, with why, before a model is asked anything
	stops := func(why string) *Task {
		t.Helper()
		due, err := h.svc.Get(ctx, task.ID)
		if err != nil || due.NextRunAt == nil {
			t.Fatalf("no next run: %+v %v", due, err)
		}
		if n, err := h.svc.store.enqueueDue(ctx, due.NextRunAt.Add(time.Second)); err != nil || n != 1 {
			t.Fatalf("queued %d: %v", n, err)
		}
		if _, err := h.svc.store.db.Exec(ctx, `UPDATE task_runs SET scheduled_for = NOW() - interval '1 minute' WHERE status = 'pending'`); err != nil {
			t.Fatal(err)
		}
		run := h.runOne(t)
		if run.Status != StatusFailed || run.ErrorCode != CodeRunAsUnavailable || !strings.Contains(run.Error, why) {
			t.Errorf("the run: %s %s %q", run.Status, run.ErrorCode, run.Error)
		}
		got, err := h.svc.Get(ctx, task.ID)
		if err != nil || got.Enabled || got.DisabledReason != run.Error {
			t.Errorf("the task is paused and says why: %+v %v", got, err)
		}
		if len(h.model.turns) != 0 {
			t.Error("a model was asked")
		}
		return got
	}

	off, on := false, true
	if _, err := accounts.Update(ctx, robotID, serviceaccount.UpdateInput{Active: &off}); err != nil {
		t.Fatal(err)
	}
	if got := stops("Service account " + robotID + " is not active"); !got.Owner.is(RunAsServiceAccount, robotID) {
		t.Errorf("a deactivated account still owns it: %+v", got.Owner)
	}

	// Active again, the account resumes it itself
	if _, err := accounts.Update(ctx, robotID, serviceaccount.UpdateInput{Active: &on}); err != nil {
		t.Fatal(err)
	}
	if got, err := h.svc.Resume(ctx, robot, task.ID); err != nil || !got.Enabled {
		t.Fatalf("resumed: %+v %v", got, err)
	}

	if err := accounts.SoftDelete(ctx, robotID); err != nil {
		t.Fatal(err)
	}
	if got := stops("no longer exists"); got.Owner != nil {
		t.Errorf("a removed account owns it: %+v", got.Owner)
	}
	if _, err := h.svc.Resume(ctx, robot, task.ID); !errors.Is(err, ErrNotOwner) {
		t.Errorf("a removed account's key resumes it: %v", err)
	}
	// Another account that takes the free name is not its owner
	again := account(otherID, "", [2]string{"tasks", "manage"})
	again.Name = robotID
	h.addAccount(t, again)
	if _, err := h.svc.Resume(ctx, Actor{Principal: serviceAccountPrincipal(again)}, task.ID); !errors.Is(err, ErrNotOwner) {
		t.Errorf("an account of the same name resumes it: %v", err)
	}
	boss := admin("6f1c1c1e-0000-4000-8000-00000000000c")
	h.addUser(t, boss)
	if saved, err := h.svc.Update(ctx, Actor{Principal: asUser(boss)}, task.ID, ordersTask()); err != nil || !saved.Owner.is(RunAsUser, boss.ID) {
		t.Errorf("an administrator takes it over: %+v %v", saved, err)
	}

	// Removing the row itself clears the reference and keeps the task
	kept, err := h.svc.Create(ctx, Actor{Principal: serviceAccountPrincipal(again)}, Input{Name: "kept", Prompt: "Count.", Trigger: Trigger{Type: TriggerManual}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `DELETE FROM service_accounts WHERE id = $1`, otherID); err != nil {
		t.Fatal(err)
	}
	if got, err := h.svc.Get(ctx, kept.ID); err != nil || got.Owner != nil {
		t.Errorf("kept without an owner: %+v %v", got, err)
	}
}
