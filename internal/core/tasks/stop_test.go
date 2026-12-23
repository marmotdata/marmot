package tasks

import (
	"errors"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

func (a *actionHarness) stopAll(t *testing.T) {
	t.Helper()
	if _, err := a.actions.Pause(t.Context(), auth.NewUserPrincipal(a.adminU), "incident"); err != nil {
		t.Error(err)
	}
}

func (a *actionHarness) letGoOn(t *testing.T) {
	t.Helper()
	a.addUser(t, a.adminU)
	if _, err := a.actions.Resume(t.Context(), a.person(t, a.adminU), "over"); err != nil {
		t.Error(err)
	}
}

func TestStoppingEverythingEndsARunUnderWay(t *testing.T) {
	for name, letGoOn := range map[string]bool{"stopped": false, "stopped and let go on at once": true} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			task := unattended(t, a)
			if _, err := a.svc.RunNow(t.Context(), a.alice, task.ID); err != nil {
				t.Fatal(err)
			}
			r := scaleReplies()
			a.model.replies = []func(llm.Turn) *llm.Reply{r[0], func(turn llm.Turn) *llm.Reply {
				a.stopAll(t)
				if letGoOn {
					a.letGoOn(t)
				}
				return r[1](turn)
			}, r[2]}
			run := a.runOne(t)
			if run.Status != StatusCancelled || run.ErrorCode != agent.CodeCancelled || run.Error != reasonStoppedAll {
				t.Errorf("the run: %s %s %q", run.Status, run.ErrorCode, run.Error)
			}
			if len(a.hub.executes) != 0 {
				t.Errorf("it changed something after the stop: %+v", a.hub.executes)
			}
			if now, err := a.svc.Get(t.Context(), task.ID); err != nil || !now.Enabled {
				t.Errorf("the agent itself is not paused: %+v %v", now, err)
			}
		})
	}
}

func TestNothingStartsWhileEverythingIsStopped(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, ordersTask())
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	a.stopAll(t)
	if r, err := a.svc.store.claimRun(ctx, a.svc.replica, 5); r != nil || err != nil {
		t.Fatalf("a run started: %+v %v", r, err)
	}
	if _, err := a.svc.RunNow(ctx, a.alice, task.ID); !errors.Is(err, ErrAllStopped) {
		t.Errorf("run now: %v", err)
	}
	// Three slots pass meanwhile
	late := task.NextRunAt.Add(72 * time.Hour)
	if n, err := a.svc.store.enqueueDue(ctx, late); n != 0 || err != nil {
		t.Errorf("queued while stopped: %d %v", n, err)
	}
	a.letGoOn(t)
	r, err := a.svc.store.claimRun(ctx, a.svc.replica, 5)
	if r == nil || err != nil {
		t.Fatalf("the run that waited does not start: %+v %v", r, err)
	}
	if _, err := a.svc.store.db.Exec(ctx, `UPDATE task_runs SET status = 'cancelled', finished_at = NOW()`); err != nil {
		t.Fatal(err)
	}
	if n, err := a.svc.store.enqueueDue(ctx, late); n != 1 || err != nil {
		t.Errorf("one run catches up, not one per slot: %d %v", n, err)
	}
	if n, err := a.svc.store.enqueueDue(ctx, late); n != 0 || err != nil {
		t.Errorf("and only one: %d %v", n, err)
	}
}

func TestAChangeThatWaitedOutlivesAStop(t *testing.T) {
	a := newActionHarness(t)
	b := scaleBinding()
	b.Approvers = only(a.bob.ID)
	p := a.propose(t, a.mustCreate(t, writeTask(b)), scaleCall("api", 4))
	a.stopAll(t)
	if _, err := a.approve(t, a.bob, p.ID); !errors.Is(err, actions.ErrPaused) {
		t.Errorf("approved while stopped: %v", err)
	}
	a.letGoOn(t)
	if got, err := a.approve(t, a.bob, p.ID); err != nil || got.Status != actions.StatusSucceeded {
		t.Errorf("and once it is let go on: %+v %v", got, err)
	}
}
