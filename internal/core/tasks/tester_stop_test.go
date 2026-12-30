package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What takes an agent's runs also writes to the log, and so does a stop. Whichever of two comes first, with a claim between them and another entry keeping both from the log, each gets done.
func TestTesterAStopDeadlocksWithNothingThatTakesRuns(t *testing.T) {
	type act func(ctx context.Context, a *actionHarness, task *Task) error
	others := map[string]act{
		"saving it as paused": func(ctx context.Context, a *actionHarness, task *Task) error {
			in, off := writeTask(scaleBinding()), false
			in.Enabled = &off
			_, err := a.svc.Update(ctx, a.alice, task.ID, in)
			return err
		},
		"pausing it": func(ctx context.Context, a *actionHarness, task *Task) error {
			_, err := a.svc.Pause(ctx, a.alice, task.ID)
			return err
		},
		"deleting it": func(ctx context.Context, a *actionHarness, task *Task) error {
			return a.svc.Delete(ctx, a.alice, task.ID)
		},
		"putting its run back": func(ctx context.Context, a *actionHarness, task *Task) error {
			var id string
			if err := a.svc.store.db.QueryRow(ctx, `SELECT id::text FROM task_runs WHERE status = 'running'`).Scan(&id); err != nil {
				return err
			}
			_, _, err := a.svc.store.putBack(ctx, id, a.svc.replica, task, "its runner is away")
			return err
		},
	}
	for name, other := range others {
		for _, stopFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the stop first %v", name, stopFirst), func(t *testing.T) {
				a := newActionHarness(t)
				ctx := t.Context()
				task := a.mustCreate(t, writeTask(scaleBinding()))
				a.propose(t, task, scaleCall("api", 4))
				if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
					t.Fatal(err)
				}
				if claimable(t, a.harness) == nil {
					t.Fatal("nothing runs")
				}
				db := a.svc.store.db
				busy, err := db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer busy.Rollback(ctx) //nolint:errcheck // ended below
				if err := actions.Append(ctx, busy, time.Now(), actions.Entry{Kind: actions.EventRead, Actor: "marmot"}); err != nil {
					t.Fatal(err)
				}
				stop := func(ctx context.Context, a *actionHarness, _ *Task) error {
					_, err := a.actions.Pause(ctx, auth.NewUserPrincipal(a.adminU), "incident")
					return err
				}
				claim := func(ctx context.Context, a *actionHarness, _ *Task) error {
					_, err := a.svc.store.claimRun(ctx, a.svc.replica, 5)
					return err
				}
				order, names := []act{stop, claim, other}, []string{"the stop", "the claim", name}
				if !stopFirst {
					order, names = []act{other, claim, stop}, []string{name, "the claim", "the stop"}
				}
				errs := make([]chan error, len(order))
				for i, do := range order {
					errs[i] = make(chan error, 1)
					go func() { errs[i] <- do(ctx, a, task) }()
					// Long enough to wait for a lock, and short enough that all wait before Postgres looks for a deadlock
					time.Sleep(150 * time.Millisecond)
				}
				if err := busy.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				for i := range order {
					if err := <-errs[i]; err != nil {
						t.Errorf("%s: %v", names[i], err)
					}
				}
				if set, err := a.actions.Settings(ctx); err != nil || !set.Paused {
					t.Errorf("nothing is stopped: %+v %v", set, err)
				}
				if v, err := a.actions.VerifyLog(ctx, actions.LogHead{}); err != nil || !v.Valid {
					t.Errorf("the log: %+v %v", v, err)
				}
			})
		}
	}
}

// Somebody deciding on a waiting change holds up the save, which holds the run that the stop then waits for.
func TestTesterAStopIsNotLostToSavingAnAgentAsPaused(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	in := writeTask(scaleBinding())
	task := a.mustCreate(t, in)
	p := a.propose(t, task, scaleCall("api", 4))
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if claimable(t, a.harness) == nil {
		t.Fatal("nothing runs")
	}
	db := a.svc.store.db
	// Somebody is just looking at the change to decide on it
	deciding, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer deciding.Rollback(ctx) //nolint:errcheck // ended below
	if _, err := deciding.Exec(ctx, `SELECT 1 FROM task_action_proposals WHERE id = $1 FOR UPDATE`, p.ID); err != nil {
		t.Fatal(err)
	}
	waiting := func(what string) {
		t.Helper()
		for range 200 {
			var got int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE $1`, what).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("nothing waits for %s", what)
	}
	stopped, saved := make(chan error, 1), make(chan error, 1)
	off := false
	in.Enabled = &off
	go func() {
		_, err := a.svc.Update(ctx, a.alice, task.ID, in)
		saved <- err
	}()
	waiting("%task_action_proposals WHERE task_id%")
	go func() {
		_, err := a.actions.Pause(ctx, auth.NewUserPrincipal(a.adminU), "incident")
		stopped <- err
	}()
	waiting("%task_runs SET cancel_requested%")
	if err := deciding.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("the stop: %v", err)
	}
	if err := <-saved; err != nil {
		t.Errorf("saving the agent: %v", err)
	}
	if set, err := a.actions.Settings(ctx); err != nil || !set.Paused {
		t.Errorf("nothing is stopped: %+v %v", set, err)
	}
}

// An event that comes while everything is stopped queues no run.
func TestTesterAnEventWhileStoppedQueuesNothing(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	labels := map[string]string{"alertname": "CrashLooping", "namespace": "payments", "deployment": "api"}
	src, err := a.svc.CreateAlertSource(ctx, a.admin, AlertSourceInput{Name: "am", Provider: ProviderAlertmanager})
	if err != nil {
		t.Fatal(err)
	}
	task := a.mustCreate(t, alertSourceTask("on alerts", ProviderAlertmanager, []string{src.Name}))
	a.stopAll(t)
	if _, err := a.svc.HandleWebhook(ctx, endpointOf(src.URL), bearer(src.Secret), amBody("firing", "f1", labels)); err != nil {
		t.Fatal(err)
	}
	if n := a.eventRuns(t, task.ID, StatusPending); n != 0 {
		t.Errorf("%d queued while stopped: %v", n, a.outcomes(t, task.ID))
	}
	a.letGoOn(t)
	r, err := a.svc.store.claimRun(ctx, a.svc.replica, 5)
	t.Logf("after the stop: %+v %v", r, err)
}

// Many at once, with stops and starts on two servers: nothing runs that was claimed before the last stop and not told of it.
func TestTesterStopsAndClaimsAtOnce(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	by := auth.NewUserPrincipal(a.adminU)
	a.addUser(t, a.adminU)
	who := a.person(t, a.adminU)
	names := []string{"one", "two", "three", "four", "five", "six"}
	for _, n := range names {
		in := ordersTask()
		in.Name = n
		if _, err := a.svc.RunNow(ctx, a.alice, a.mustCreate(t, in).ID); err != nil {
			t.Fatal(err)
		}
	}
	errs := make(chan error, 100)
	for range 4 {
		go func() {
			for range 5 {
				_, err := a.svc.store.claimRun(ctx, a.svc.replica, 20)
				errs <- err
			}
		}()
	}
	for range 2 {
		go func() {
			for range 5 {
				_, err := a.actions.Pause(ctx, by, "incident")
				errs <- err
				_, err = a.actions.Resume(ctx, who, "over")
				errs <- err
			}
		}()
	}
	for range 4*5 + 2*10 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if _, err := a.actions.Pause(ctx, by, "last"); err != nil {
		t.Fatal(err)
	}
	var missed int
	if err := a.svc.store.db.QueryRow(ctx, `SELECT COUNT(*) FROM task_runs WHERE status = 'running' AND NOT cancel_requested`).Scan(&missed); err != nil {
		t.Fatal(err)
	}
	if missed != 0 {
		t.Errorf("%d go on", missed)
	}
	if v, err := a.actions.VerifyLog(ctx, actions.LogHead{}); err != nil || !v.Valid {
		t.Errorf("the log: %+v %v", v, err)
	}
}

// A pause by a server of the release before, which knows no stop, still keeps this one from starting anything.
func TestTesterTheReleaseBeforePausesWithoutAStop(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, ordersTask())
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	// What its Pause writes
	if err := pgx.BeginFunc(ctx, a.svc.store.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE task_action_settings SET actions_paused = true, reason = 'x', updated_by = 'user:root', updated_at = NOW() WHERE id`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r, err := a.svc.store.claimRun(ctx, a.svc.replica, 5); r != nil || err != nil {
		t.Errorf("a run started: %+v %v", r, err)
	}
}

// A run that finds its tools away is put back to wait. A stop meanwhile ends it as it does any run under way, and one that comes later leaves it waiting.
func TestTesterAStopAndARunThatWaitsForItsTools(t *testing.T) {
	for name, letGoOn := range map[string]bool{"stopped while it looks": false, "stopped while it looks and let go on at once": true} {
		t.Run(name, func(t *testing.T) {
			a, h, m, _ := lateRun(t)
			h.meanwhile = func() {
				a.stopAll(t)
				if letGoOn {
					a.letGoOn(t)
				}
			}
			if r := a.runOne(t); r.Status != StatusCancelled || r.ErrorCode != agent.CodeCancelled || r.Error != reasonStoppedAll {
				t.Errorf("the run: %s %s %q", r.Status, r.ErrorCode, r.Error)
			}
			if !letGoOn {
				a.letGoOn(t)
			}
			h.there.Store(true)
			later(t, a, time.Minute)
			if due(t, a) != nil || len(m.inside.Requests()) > 0 {
				t.Error("it runs later")
			}
		})
	}
	t.Run("stopped while it waits", func(t *testing.T) {
		a, h, m, _ := lateRun(t)
		first := a.runOne(t)
		if first.Status != StatusPending {
			t.Fatalf("it does not wait: %s", first.Status)
		}
		a.stopAll(t)
		h.there.Store(true)
		later(t, a, time.Minute)
		if r := due(t, a); r != nil || len(m.inside.Requests()) > 0 {
			t.Fatalf("it starts while everything is stopped: %+v", r)
		}
		a.letGoOn(t)
		if r := a.runOne(t); r.ID != first.ID || r.Status != StatusSucceeded || r.Error != "" {
			t.Errorf("once let go on: %v %s %q", r.ID == first.ID, r.Status, r.Error)
		}
	})
}
