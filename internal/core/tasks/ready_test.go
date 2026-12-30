package tasks

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// lateHub is a runner that is not there until it is.
type lateHub struct {
	*fakeHub
	there atomic.Bool
	// left has it known what the runner served, as after it ran once and went
	left bool
	// meanwhile happens the next time it is asked, which is while a run that was claimed looks for its tools
	meanwhile func()
}

func (h *lateHub) ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	if do := h.meanwhile; do != nil {
		h.meanwhile = nil
		do()
	}
	if !h.there.Load() && h.left {
		served, _, err := h.fakeHub.ServedTools(ctx, source)
		return served, false, err
	}
	if !h.there.Load() {
		return nil, false, pluginserve.ErrNotConnected
	}
	return h.fakeHub.ServedTools(ctx, source)
}

// lateRun is an agent with a tool, asked to run while its runner is away.
func lateRun(t *testing.T) (*actionHarness, *lateHub, tTwo, *Task) {
	t.Helper()
	a := newActionHarness(t)
	h := &lateHub{fakeHub: a.hub}
	h.there.Store(true)
	a.rebuild(h, fakeBox{})
	m := a.outsideDefault()
	in := writeTask(scaleBinding())
	in.ModelConnectionID = tInsideID
	m.inside.Answer = llmtest.Script(tHands("It has two replicas."))
	task := a.mustCreate(t, in)
	if _, err := a.svc.RunNow(t.Context(), a.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	h.there.Store(false)
	return a, h, m, task
}

func offers(m tTwo) bool {
	r := m.inside.Requests()
	raw, _ := json.Marshal(r)
	return strings.Contains(string(raw), "propose_action")
}

// later moves every run that waits this much on in time.
func later(t *testing.T, a *actionHarness, by time.Duration) {
	t.Helper()
	a.exec(t, `UPDATE task_runs SET heartbeat_at = heartbeat_at - make_interval(secs => $1::float8), started_at = started_at - make_interval(secs => $1::float8) WHERE status = 'pending' AND started_at IS NOT NULL`, by.Seconds())
}

func due(t *testing.T, a *actionHarness) *Run {
	t.Helper()
	r, err := a.svc.store.claimRun(t.Context(), a.svc.replica, 5)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Most runners are there within a minute, so a run looks again soon at first and then as other temporary failures do.
func TestARunLooksAgainSoonAtFirst(t *testing.T) {
	a, _, _, _ := lateRun(t)
	a.runOne(t)
	later(t, a, 4*time.Second)
	if due(t, a) != nil {
		t.Fatal("after 4 s")
	}
	later(t, a, 2*time.Second)
	r := due(t, a)
	if r == nil {
		t.Fatal("not after 6 s")
	}
	a.svc.execute(t.Context(), r)
	later(t, a, time.Minute)
	if r = due(t, a); r == nil {
		t.Fatal("not after a minute")
	}
	a.svc.execute(t.Context(), r)
	later(t, a, 28*time.Second)
	if due(t, a) != nil {
		t.Error("after a minute it is tried every 30 s, and this was after 28")
	}
	later(t, a, 3*time.Second)
	if due(t, a) == nil {
		t.Error("not after 31 s")
	}
}

func TestARunWhoseToolsStayAwayIsTriedAgain(t *testing.T) {
	a, h, m, _ := lateRun(t)
	r := a.runOne(t)
	if r.Status != StatusPending || r.StartedAt != nil || !strings.Contains(r.Error, `whose runner is not running yet. Marmot tries again shortly.`) {
		t.Fatalf("it waits, saying why: %s %v %q", r.Status, r.StartedAt, r.Error)
	}
	if len(m.inside.Requests()) != 0 {
		t.Fatal("it asked its model without its tools")
	}
	if got := due(t, a); got != nil {
		t.Fatalf("it was just tried: %v", got)
	}
	h.there.Store(true)
	a.exec(t, `UPDATE task_runs SET heartbeat_at = heartbeat_at - interval '31 seconds'`)
	again := a.runOne(t)
	if again.ID != r.ID || again.Status != StatusSucceeded || again.Error != "" || !offers(m) {
		t.Errorf("the same run, with its tool: %v %s %q", again.ID == r.ID, again.Status, again.Error)
	}
	if n, err := a.svc.store.runsStartedSince(t.Context(), time.Now().Add(-time.Hour), true); err != nil || n != 1 {
		t.Errorf("it counts once: %d %v", n, err)
	}
}

// Marmot goes on knowing what a runner served after it stopped, which is not the runner being there.
func TestARunWaitsForARunnerThatRanBefore(t *testing.T) {
	a, h, m, _ := lateRun(t)
	h.left = true
	r := a.runOne(t)
	if r.Status != StatusPending || !strings.Contains(r.Error, "whose runner is not running yet") || len(m.inside.Requests()) != 0 {
		t.Fatalf("%s %q, asked its model %d times", r.Status, r.Error, len(m.inside.Requests()))
	}
	h.there.Store(true)
	later(t, a, 6*time.Second)
	if r = a.runOne(t); r.Status != StatusSucceeded || !offers(m) {
		t.Errorf("%s %q", r.Status, r.Error)
	}
}

func TestARunWhoseToolsNeverComeSaysSo(t *testing.T) {
	a, _, m, _ := lateRun(t)
	a.runOne(t)
	a.exec(t, `UPDATE task_runs SET heartbeat_at = heartbeat_at - interval '16 minutes', started_at = started_at - interval '16 minutes'`)
	r := a.runOne(t)
	if r.Status != StatusFailed || r.ErrorCode != CodeToolsUnavailable || !strings.HasSuffix(r.Error, "whose runner is not running yet. It was still away 15 minutes after the first try. Nothing was done.") {
		t.Errorf("%s %s %q", r.Status, r.ErrorCode, r.Error)
	}
	if len(m.inside.Requests()) != 0 {
		t.Error("it asked its model without its tools")
	}
}

// Waiting cannot help these, so they are said at once.
func TestARunWhoseToolIsGoneForGoodSaysThatInstead(t *testing.T) {
	const nothing = `There is no pipeline "k8s" that you can use. Check its name, or ask an administrator. Nothing was done.`
	for name, c := range map[string]struct {
		do, want string
		// unseen is set for an agent that acts as someone who may not see pipelines.
		unseen bool
	}{
		"the pipeline":         {`DELETE FROM ingestion_schedules`, "which no longer exists. Take it out of the agent, or add the pipeline again. Nothing was done.", false},
		"the switch":           {`UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL`, "which is switched off. Switch it on, and it can run again. Nothing was done.", false},
		"the pipeline, unseen": {`DELETE FROM ingestion_schedules`, nothing, true},
		"the switch, unseen":   {`UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL`, nothing, true},
		"what it may do":       {`UPDATE task_action_bindings SET risk = risk + 1, approvals = 2`, "has changed since this agent was saved. Look at it and save the agent again. Nothing was done.", false},
		"the tool of that":     {`UPDATE task_action_bindings SET action = 'gone'`, `has no action "gone". Nothing was done.`, false},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, m, _ := lateRun(t)
			if !c.unseen {
				a.access.perms = append(a.access.perms, "ingestion:view")
			}
			if strings.Contains(c.do, "bindings") {
				h.there.Store(true)
			}
			a.exec(t, c.do)
			r := a.runOne(t)
			if r.Status != StatusFailed || r.ErrorCode != CodeToolsUnavailable || !strings.HasSuffix(r.Error, c.want) || strings.Contains(r.Error, "first try") {
				t.Errorf("%s %s %q", r.Status, r.ErrorCode, r.Error)
			}
			if len(m.inside.Requests()) != 0 {
				t.Error("it asked its model without its tools")
			}
		})
	}
}

// What cancels a run that waits cancels it too when it happens in the moment that the run looks for its tools.
func TestARunThatWaitsForItsToolsCanBeStopped(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(t *testing.T, a *actionHarness, task *Task, run string)
		want string
	}{
		"cancelled": {func(t *testing.T, a *actionHarness, _ *Task, run string) {
			if _, err := a.svc.CancelRun(t.Context(), a.alice, run); err != nil {
				t.Error(err)
			}
		}, reasonCancelledFirst},
		"paused": {func(t *testing.T, a *actionHarness, task *Task, _ string) {
			if _, err := a.svc.Pause(t.Context(), a.alice, task.ID); err != nil {
				t.Error(err)
			}
		}, reasonPausedFirst},
		"paused and resumed": {func(t *testing.T, a *actionHarness, task *Task, _ string) {
			if _, err := a.svc.Pause(t.Context(), a.alice, task.ID); err != nil {
				t.Error(err)
			}
			if _, err := a.svc.Resume(t.Context(), a.alice, task.ID); err != nil {
				t.Error(err)
			}
		}, reasonPausedFirst},
		"taken over": {func(t *testing.T, a *actionHarness, task *Task, _ string) {
			a.addUser(t, a.adminU)
			a.users.byID[a.adminU.ID] = a.adminU
			in := writeTask()
			in.ModelConnectionID = tInsideID
			got, err := a.svc.Update(t.Context(), a.admin, task.ID, in)
			if err != nil || got.RunAs.ID == task.RunAs.ID {
				t.Errorf("it was not taken over, so this shows nothing: %v", err)
			}
		}, reasonTakenOver},
		"no longer on events": {func(t *testing.T, a *actionHarness, task *Task, _ string) {
			a.exec(t, `UPDATE task_runs SET triggered_by = 'event'`)
			if err := a.svc.store.cancelPendingEventRuns(t.Context(), task.ID); err != nil {
				t.Error(err)
			}
		}, reasonNoEvents},
	} {
		for _, when := range []string{"while it waits", "while it looks"} {
			t.Run(name+" "+when, func(t *testing.T) {
				a, h, m, task := lateRun(t)
				var id string
				if err := a.svc.store.db.QueryRow(t.Context(), `SELECT id::text FROM task_runs`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				if when == "while it looks" {
					h.meanwhile = func() { c.do(t, a, task, id) }
					a.runOne(t)
				} else {
					a.runOne(t)
					c.do(t, a, task, id)
				}
				h.there.Store(true)
				later(t, a, time.Minute)
				r, err := a.svc.GetRun(t.Context(), id, reader)
				if err != nil || r.Status != StatusCancelled || r.Error != c.want {
					t.Errorf("%v: %s %q", err, r.Status, r.Error)
				}
				if due(t, a) != nil || len(m.inside.Requests()) > 0 {
					t.Error("it runs later")
				}
			})
		}
	}
}

// Asked for again in the moment that it looks, the agent has one run that waits, not a failed one beside it.
func TestARunThatLooksForItsToolsGivesWayToTheNextAskedFor(t *testing.T) {
	a, h, _, task := lateRun(t)
	var second *Run
	h.meanwhile = func() {
		var err error
		if second, err = a.svc.RunNow(t.Context(), a.alice, task.ID); err != nil {
			t.Error(err)
		}
	}
	first := a.runOne(t)
	if second == nil || second.ID == first.ID {
		t.Fatal("no second run, so this shows nothing")
	}
	if first.Status != StatusCancelled || first.Error != reasonAskedAgain {
		t.Errorf("%s %q", first.Status, first.Error)
	}
	h.there.Store(true)
	if r := a.runOne(t); r.ID != second.ID || r.Status != StatusSucceeded {
		t.Errorf("%s %s %q", r.ID, r.Status, r.Error)
	}
}

// Six agents whose runner is away hold neither a place nor the day's last run from one that can run.
func TestARunThatWaitsForItsToolsHoldsNobodyUp(t *testing.T) {
	a, h, m, _ := lateRun(t)
	h.there.Store(true)
	in := writeTask(scaleBinding())
	in.ModelConnectionID = tInsideID
	for _, name := range []string{"b", "c", "d", "e", "f"} {
		in.Name = name
		task := a.mustCreate(t, in)
		if _, err := a.svc.RunNow(t.Context(), a.alice, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	other := ordersTask()
	other.ModelConnectionID = tInsideID
	healthy := a.mustCreate(t, other)
	if _, err := a.svc.RunNow(t.Context(), a.alice, healthy.ID); err != nil {
		t.Fatal(err)
	}
	h.there.Store(false)
	a.svc.cfg.Plan = PlanLimits{RunsPerDay: 1}
	for range 6 {
		if r := a.runOne(t); r.Status != StatusPending || r.ErrorCode != "" {
			t.Fatalf("%s %s %q", r.Status, r.ErrorCode, r.Error)
		}
	}
	r := a.runOne(t)
	if r.TaskID != healthy.ID || r.ErrorCode == CodeLimitExceeded || len(m.inside.Requests()) == 0 {
		t.Errorf("%v %s %q", r.TaskID == healthy.ID, r.ErrorCode, r.Error)
	}
}

// An event that comes while an event run waits for its tools joins it, as it does any run that waits.
func TestAnEventJoinsTheRunThatWaitsForItsTools(t *testing.T) {
	a, h, _, first := lateRun(t)
	a.exec(t, `DELETE FROM task_runs WHERE task_id = $1`, first.ID)
	h.there.Store(true)
	in := alertTask("events")
	in.ModelConnectionID = tInsideID
	in.Trigger.Repeat, in.Trigger.Concurrency = RepeatEveryTime, ConcurrencyCoalesce
	task := a.mustCreate(t, in)
	send := func(app string) {
		if err := a.svc.HandleTriggerEvent(t.Context(), runnerEvent(app, "crash_looping", a.clock)); err != nil {
			t.Fatal(err)
		}
	}
	send("app-0")
	a.exec(t, `UPDATE task_runs SET scheduled_for = NOW() - interval '1 minute'`)
	h.there.Store(false)
	if r := a.runOne(t); r.Status != StatusPending {
		t.Fatalf("%s %q", r.Status, r.Error)
	}
	send("app-1")
	if n := a.eventRuns(t, task.ID, StatusPending); n != 1 {
		t.Errorf("%d runs wait", n)
	}
	later(t, a, time.Minute)
	a.exec(t, `UPDATE task_runs SET scheduled_for = NOW() - interval '1 minute'`)
	if r := due(t, a); r == nil || len(alertsOf(r.TriggerDetail)) != 2 {
		t.Errorf("%+v", r)
	}
}

// The manual run that somebody asks for is not committed yet when this one is put back.
func TestARunIsPutBackWhileAnotherIsAskedFor(t *testing.T) {
	a, _, _, task := lateRun(t)
	r := due(t, a)
	tx, err := a.svc.store.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // rollback after commit is a no-op
	if err := stillRuns(t.Context(), tx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := queueManualRun(t.Context(), tx, task.ID, "alice", nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); a.svc.execute(context.Background(), r) }()
	time.Sleep(500 * time.Millisecond)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done
	got, err := a.svc.GetRun(t.Context(), r.ID, reader)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusCancelled || got.Error != reasonAskedAgain {
		t.Errorf("%s %s %q", got.Status, got.ErrorCode, got.Error)
	}
}

// A run that waits ends when its agent gets another owner, also when it goes on running as the same account.
func TestAnotherOwnerOfTheSameAccountEndsARunThatWaits(t *testing.T) {
	for _, when := range []string{"while it waits", "while it looks"} {
		t.Run(when, func(t *testing.T) {
			h := newHarness(t)
			task := accountAgent(t, h)
			ctx := t.Context()
			boss := admin("6f1c1c1e-0000-4000-8000-0000000000cc")
			h.addUser(t, boss)
			if _, err := h.svc.store.db.Exec(ctx, `INSERT INTO task_runs (task_id, status, triggered_by) VALUES ($1, 'pending', 'manual')`, task.ID); err != nil {
				t.Fatal(err)
			}
			r, err := h.svc.store.claimRun(ctx, h.svc.replica, 5)
			if err != nil || r == nil {
				t.Fatalf("%v %v", r, err)
			}
			hand := func() {
				in := ordersTask()
				in.RunAsServiceAccountID = robotID
				got, err := h.svc.Update(ctx, Actor{Principal: asUser(boss)}, task.ID, in)
				if err != nil {
					t.Fatal(err)
				}
				if got.sameHands(task) || got.RunAs.ID != task.RunAs.ID {
					t.Fatal("not another owner of the same account, so this shows nothing")
				}
			}
			var stopped string
			if when == "while it looks" {
				hand()
				_, stopped, err = h.svc.store.putBack(ctx, r.ID, h.svc.replica, task, "away")
			} else {
				_, _, err = h.svc.store.putBack(ctx, r.ID, h.svc.replica, task, "away")
				hand()
				got, gerr := h.svc.store.getRun(ctx, r.ID, false)
				if gerr != nil {
					t.Fatal(gerr)
				}
				stopped = got.Error
			}
			if err != nil || stopped != reasonTakenOver {
				t.Errorf("%v: %q", err, stopped)
			}
		})
	}
}

// What a runner served stays known after it left; what somebody did to the pipeline since is said, not that the runner is away.
func TestH3ARunnerThatLeft(t *testing.T) {
	for name, c := range map[string]struct {
		do, want, status string
	}{
		"gone":         {`DELETE FROM ingestion_schedules`, "which no longer exists", StatusFailed},
		"switched off": {`UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL`, "which is switched off", StatusFailed},
		"only away":    {`SELECT 1`, "whose runner is not running yet", StatusPending},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, m, _ := lateRun(t)
			a.access.perms = append(a.access.perms, "ingestion:view")
			h.left = true
			a.exec(t, c.do)
			if r := a.runOne(t); r.Status != c.status || !strings.Contains(r.Error, c.want) || len(m.inside.Requests()) != 0 {
				t.Errorf("%s %q", r.Status, r.Error)
			}
		})
	}
}

// A runner that is there is never waited for, whatever the local runner says of itself.
func TestH3ARunnerThatIsThere(t *testing.T) {
	a, h, m, _ := lateRun(t)
	h.there.Store(true)
	h.left = true
	a.svc.starting = func(context.Context, string) (bool, bool, error) { return true, true, nil }
	if r := a.runOne(t); r.Status != StatusSucceeded || !offers(m) {
		t.Errorf("%s %q", r.Status, r.Error)
	}
}
