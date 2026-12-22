package tasks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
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
	h.robots.byID[robotID] = account(robotID, bobID, manage)
	member := Actor{Principal: asUser(person(bobID, manage, [2]string{"tasks", "read"}))}
	robot := Actor{Principal: serviceAccountPrincipal(h.robots.byID[robotID])}
	asBoss := Actor{Principal: asUser(boss)}

	for name, change := range changes {
		// Who else the task names never makes it theirs to change
		for _, c := range []struct {
			task     string
			set      string
			mayAlice bool
		}{
			{"alice's", ``, true},
			{"alice's, running as bob", `, run_as_type = 'user', run_as_id = '` + bobID + `'`, true},
			{"alice's, running as bob's account", `, run_as_type = 'service_account', run_as_id = '` + robotID + `'`, true},
			{"alice's, reporting to bob", `, reports_to_user_id = '` + bobID + `'`, true},
			{"nobody's", `, owner_user_id = NULL`, false},
			{"nobody's, running as bob's account", `, owner_user_id = NULL, run_as_type = 'service_account', run_as_id = '` + robotID + `'`, false},
		} {
			for _, who := range []struct {
				name  string
				actor Actor
				may   bool
			}{
				{"alice", h.alice, c.mayAlice},
				{"another member", member, false},
				{"a service account", robot, false},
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
	if err != nil || task.OwnerUserID != h.alice.Principal.ID() {
		t.Fatalf("alice's: %+v %v", task, err)
	}
	if _, err := h.svc.Update(ctx, Actor{Principal: asUser(bob)}, task.ID, ordersTask()); !errors.Is(err, ErrNotOwner) {
		t.Errorf("bob takes it over by saving it: %v", err)
	}
	// An administrator who saves it owns it, so its old owner no longer changes what now runs with their access
	boss := admin("6f1c1c1e-0000-4000-8000-00000000000c")
	h.addUser(t, boss)
	taken, err := h.svc.Update(ctx, Actor{Principal: asUser(boss)}, task.ID, ordersTask())
	if err != nil || taken.OwnerUserID != boss.ID || taken.RunAs.ID != boss.ID {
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
	mine := &Task{OwnerUserID: owner}
	for name, c := range map[string]struct {
		p    auth.Principal
		t    *Task
		want bool
	}{
		"the owner":                     {asUser(person(owner)), mine, true},
		"an administrator":              {asUser(admin(bobID)), mine, true},
		"a member":                      {asUser(person(bobID, [2]string{"tasks", "manage"})), mine, false},
		"nobody":                        {nil, mine, false},
		"no task":                       {asUser(admin(bobID)), nil, false},
		"no owner and no id":            {asUser(person("")), &Task{}, false},
		"an account with the same id":   {serviceAccountPrincipal(account(owner, "")), mine, false},
		"who it runs as, not its owner": {asUser(person(bobID)), &Task{OwnerUserID: owner, RunAs: RunAs{Type: RunAsUser, ID: bobID}}, false},
	} {
		if got := a.MayChange(t.Context(), c.p, c.t); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
