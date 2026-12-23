package tasks

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// Saving a running agent as paused holds its run and then waits for the log, and a stop holds the log and then waits for the run.
func TestTesterAStopAndSavingAnAgentAsPausedDoNotDeadlock(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	in := writeTask(scaleBinding())
	task := a.mustCreate(t, in)
	a.propose(t, task, scaleCall("api", 4))
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if claimable(t, a.harness) == nil {
		t.Fatal("nothing runs")
	}
	db := a.svc.store.db
	// Any other entry being written makes both wait for the log, the stop first
	busy, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Rollback(ctx) //nolint:errcheck // ended below
	if err := actions.Append(ctx, busy, time.Now(), actions.Entry{Kind: actions.EventRead, Actor: "marmot"}); err != nil {
		t.Fatal(err)
	}
	waiting := func(n int) {
		t.Helper()
		for range 200 {
			var got int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got >= n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("fewer than %d wait for the log", n)
	}
	stopped, saved := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := a.actions.Pause(ctx, auth.NewUserPrincipal(a.adminU), "incident")
		stopped <- err
	}()
	waiting(1)
	off := false
	in.Enabled = &off
	go func() {
		_, err := a.svc.Update(ctx, a.alice, task.ID, in)
		saved <- err
	}()
	waiting(2)
	if err := busy.Commit(ctx); err != nil {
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

// The same, with the stop first to find out: then it is the stop that fails, and nothing is stopped.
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
