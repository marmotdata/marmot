package tasks

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// resting is a harness whose agent ran once for 0.11 of its limit, which leaves nothing or too little for another call.
func resting(t *testing.T, limit float64) (*harness, Input, *Task) {
	t.Helper()
	h := newHarness(t)
	h.models.connect(defaultConnection, h.model, modelconn.LocationExternal, new(1000.0))
	in := ordersTask()
	in.MonthlyBudgetUSD = new(100.0)
	task, err := h.svc.Create(t.Context(), h.alice, in)
	require.NoError(t, err)
	h.model.replies = []func(llm.Turn) *llm.Reply{done("Done.")}
	require.Equal(t, StatusSucceeded, h.queued(t, task).Status)
	in.MonthlyBudgetUSD = &limit
	task, err = h.svc.Update(t.Context(), h.alice, task.ID, in)
	require.NoError(t, err)
	h.report.runs, h.report.titles, h.report.messages = nil, nil, nil
	return h, in, task
}

func (h *harness) due(t *testing.T, id string) (runs int, next time.Time) {
	t.Helper()
	task, err := h.svc.store.getTask(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, task.NextRunAt)
	_, err = h.svc.store.db.Exec(t.Context(), `UPDATE tasks SET next_run_at = $2 WHERE id = $1`, id, h.svc.now().Add(-time.Second))
	require.NoError(t, err)
	n, err := h.svc.store.enqueueDue(t.Context(), h.svc.now())
	require.NoError(t, err)
	task, err = h.svc.store.getTask(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, task.NextRunAt)
	return n, *task.NextRunAt
}

func TestAnAgentRestsOnceItsLimitIsSpent(t *testing.T) {
	h, in, task := resting(t, 0.2)
	ctx := t.Context()
	require.Nil(t, task.LimitReachedUntil, "0.09 is left, which nobody has asked for yet")

	// What is left does not cover a call: the run that finds out is the last, and its owner hears of the pause, not of the run
	run := h.queued(t, task)
	require.Equal(t, agent.CodeBudgetReached, run.ErrorCode, run.Error)
	assert.Empty(t, h.report.runs)
	require.Len(t, h.report.titles, 1)
	assert.Equal(t, "orders is paused: monthly limit reached", h.report.titles[0])
	assert.Contains(t, h.report.messages[0], "$0.20")
	assert.Contains(t, h.report.messages[0], "raise the limit")

	got, err := h.svc.Get(ctx, task.ID)
	require.NoError(t, err)
	require.NotNil(t, got.LimitReachedUntil)
	assert.Equal(t, monthStart(h.svc.now()).AddDate(0, 1, 0), *got.LimitReachedUntil)
	assert.True(t, got.Enabled, "it goes on by itself")
	for range 3 {
		n, next := h.due(t, task.ID)
		assert.Zero(t, n)
		assert.True(t, next.After(h.svc.now()), "a time it missed is not made up for")
	}
	assert.Len(t, h.report.titles, 1)
	_, err = h.svc.RunNow(ctx, h.alice, task.ID)
	require.Error(t, err)

	// One that was already asked for ends for the same reason, which is no news
	require.Equal(t, agent.CodeBudgetReached, h.queued(t, task).ErrorCode)
	assert.Len(t, h.report.titles, 1)
	assert.Empty(t, h.report.runs)

	// It is paused, and has not failed
	_, _, counts, err := h.svc.store.listTasks(ctx, ListFilter{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, ListCounts{Paused: 1}, counts)
	list, _, _, err := h.svc.store.listTasks(ctx, ListFilter{Limit: 10, State: StatePaused})
	require.NoError(t, err)
	assert.Len(t, list, 1)
	next, err := h.svc.store.upcoming(ctx, &Owner{Type: RunAsUser, ID: task.RunAs.ID}, h.svc.now().AddDate(0, 0, 14), 10)
	require.NoError(t, err)
	assert.Empty(t, next)

	// Another save leaves it resting, and a higher limit lets it go on, with a notice of its own when that is spent
	in.Description = "Counts orders"
	task, err = h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	assert.NotNil(t, task.LimitReachedUntil)
	in.MonthlyBudgetUSD = new(0.19)
	task, err = h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	assert.NotNil(t, task.LimitReachedUntil, "a lower limit covers no more")
	in.MonthlyBudgetUSD = new(0.21)
	task, err = h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	assert.Nil(t, task.LimitReachedUntil)
	n, _ := h.due(t, task.ID)
	assert.Equal(t, 1, n)
	require.Equal(t, agent.CodeBudgetReached, h.runOne(t).ErrorCode)
	assert.Len(t, h.report.titles, 2)

	// The month after, it goes on by itself
	now := h.svc.now
	h.svc.now = func() time.Time { return now().AddDate(0, 1, 0) }
	n, _ = h.due(t, task.ID)
	assert.Equal(t, 1, n)
}

func TestAnAgentThatSpendsItAllRestsAtOnce(t *testing.T) {
	h, in, task := resting(t, 100)
	ctx := t.Context()
	_, err := h.svc.store.db.Exec(ctx, `UPDATE model_usage SET cost_usd = 99.99 WHERE task_id = $1`, task.ID)
	require.NoError(t, err)
	in.MonthlyBudgetUSD = new(100.2)
	task, err = h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	assert.Nil(t, task.LimitReachedUntil)

	// A limit saved below what is spent rests without a notice: whoever saved it sees that
	in.MonthlyBudgetUSD = new(50.0)
	task, err = h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	assert.NotNil(t, task.LimitReachedUntil)
	assert.Empty(t, h.report.titles)
	n, _ := h.due(t, task.ID)
	assert.Zero(t, n)

	in.MonthlyBudgetUSD = nil
	task, err = h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	assert.Nil(t, task.LimitReachedUntil)
	n, _ = h.due(t, task.ID)
	assert.Equal(t, 1, n)
}

// The last call can cost all that is left, and then its result is told as ever and the pause after it.
func TestTheRunThatSpendsTheRestStillReports(t *testing.T) {
	h, _, task := resting(t, 1)
	ctx := t.Context()
	h.model.replies = append(h.model.replies, func(turn llm.Turn) *llm.Reply {
		_, err := h.svc.store.db.Exec(ctx, `UPDATE model_usage SET cost_usd = 50 WHERE task_id = $1`, task.ID)
		assert.NoError(t, err)
		return done("Done.")(turn)
	})
	in := ordersTask()
	in.MonthlyBudgetUSD = new(20.0)
	task, err := h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	run := h.queued(t, task)
	require.Equal(t, StatusSucceeded, run.Status, run.Error)
	assert.Len(t, h.report.runs, 1)
	assert.Len(t, h.report.titles, 1)
}

// A limit raised while the run that found it spent was ending is the one that counts.
func TestALimitRaisedDuringTheRunCounts(t *testing.T) {
	h, in, task := resting(t, 0.2)
	ctx := t.Context()
	_, err := insertManualRun(ctx, h.svc.store.db, task.ID, "user:alice", nil)
	require.NoError(t, err)
	claimed, err := h.svc.store.claimRun(ctx, h.svc.replica, 1)
	require.NoError(t, err)
	in.MonthlyBudgetUSD = new(1000.0)
	_, err = h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	h.svc.finish(ctx, claimed, finish{status: StatusFailed, code: agent.CodeBudgetReached, msg: "Too little left."})
	got, err := h.svc.Get(ctx, task.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LimitReachedUntil)
	assert.Empty(t, h.report.titles)
}

// A fallback the rest of the limit does not cover says nothing about the run model, which may go on once it answers again.
func TestAFallbackTheLimitDoesNotCoverRestsNobody(t *testing.T) {
	h, in, task := resting(t, 100)
	h.models.connect("dear", &scripted{}, modelconn.LocationExternal, new(1e9))
	in.FallbackModelConnectionID, in.MonthlyBudgetUSD = "dear", new(1000.0)
	task, err := h.svc.Update(t.Context(), h.alice, task.ID, in)
	require.NoError(t, err)
	h.model.err = ranOut("")
	run := h.queued(t, task)
	assert.Equal(t, agent.CodeModelError, run.ErrorCode, run.Error)
	assert.Contains(t, run.Error, "Model conn-default failed")
	assert.Contains(t, run.Error, "monthly limit does not cover")
	got, err := h.svc.Get(t.Context(), task.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LimitReachedUntil)
	assert.Len(t, h.report.runs, 1, "it failed, and its owner is told so")
}

// One that spent the rest of it part-way is stopped by the limit, whatever became of the run model before.
func TestAFallbackThatSpendsTheLimitRestsItsAgent(t *testing.T) {
	h, in, task := resting(t, 100)
	ctx := t.Context()
	spare := &scripted{replies: []func(llm.Turn) *llm.Reply{func(turn llm.Turn) *llm.Reply {
		_, err := h.svc.store.db.Exec(ctx, `UPDATE model_usage SET cost_usd = 5000 WHERE task_id = $1`, task.ID)
		assert.NoError(t, err)
		return reply(toolCall("c1", "search_catalog", map[string]any{"query": "orders"}))(turn)
	}}}
	h.models.connect("spare", spare, modelconn.LocationExternal, new(1000.0))
	in.FallbackModelConnectionID, in.MonthlyBudgetUSD = "spare", new(1000.0)
	task, err := h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	h.model.err = ranOut("")
	run := h.queued(t, task)
	require.Len(t, spare.turns, 1)
	assert.Equal(t, agent.CodeBudgetReached, run.ErrorCode, run.Error)
	assert.Empty(t, h.report.runs)
	assert.Len(t, h.report.titles, 1)
}

// What another call still holds of the limit, as one does that a crash cut short, is given back by itself.
func TestWhatIsOnlyReservedRestsNobody(t *testing.T) {
	h, in, task := resting(t, 100)
	ctx := t.Context()
	in.MonthlyBudgetUSD = new(1000.0)
	task, err := h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	_, err = h.svc.store.db.Exec(ctx, `UPDATE model_usage SET reserved_usd = 999, reserved_until = NOW() + interval '20 minutes' WHERE task_id = $1`, task.ID)
	require.NoError(t, err)
	run := h.queued(t, task)
	require.Equal(t, agent.CodeBudgetReached, run.ErrorCode)
	assert.Contains(t, run.Error, "once they end")
	assert.NotContains(t, run.Error, "January")
	got, err := h.svc.Get(ctx, task.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LimitReachedUntil)
	assert.Empty(t, h.report.titles)
}

// A model that lost its price is something to mend, not a limit that is spent: the agent says it failed and does not rest.
func TestAnAgentWithoutAPriceDoesNotRest(t *testing.T) {
	h, _, task := resting(t, 100)
	h.models.byID = nil
	run := h.queued(t, task)
	assert.Equal(t, agent.CodeNoPrice, run.ErrorCode, run.Error)
	got, err := h.svc.Get(t.Context(), task.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LimitReachedUntil)
	_, _, counts, err := h.svc.store.listTasks(t.Context(), ListFilter{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, 1, counts.Attention)
	assert.Len(t, h.report.runs, 1)
}

// An event starts nothing while the agent rests, and what waited to start is taken off.
func TestEventsStartNothingWhileAnAgentRests(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	task := a.mustCreate(t, everyTime("rests"))
	require.NoError(t, a.svc.HandleTriggerEvent(ctx, runnerEvent("api", "crash_looping", a.clock)))
	require.Equal(t, 1, a.eventRuns(t, task.ID, StatusPending))
	a.exec(t, `UPDATE tasks SET monthly_budget_usd = 1, limit_reached_until = NOW() + interval '1 day' WHERE id = $1`, task.ID)
	claimed, err := a.svc.store.claimRun(ctx, a.svc.replica, 1)
	require.NoError(t, err)
	assert.Nil(t, claimed)
	assert.Equal(t, 1, a.eventRuns(t, task.ID, StatusCancelled))

	require.NoError(t, a.svc.HandleTriggerEvent(ctx, runnerEvent("api", "oom_killed", a.clock)))
	assert.Zero(t, a.eventRuns(t, task.ID, StatusPending))
	wantOutcomes(t, a, task.ID, map[string]int{matchStarted: 1, matchDisabled: 1})

	a.exec(t, `UPDATE tasks SET limit_reached_until = NOW() - interval '1 second' WHERE id = $1`, task.ID)
	require.NoError(t, a.svc.HandleTriggerEvent(ctx, runnerEvent("web", "oom_killed", a.clock)))
	assert.Equal(t, 1, a.eventRuns(t, task.ID, StatusPending))
}

// A task with one time to run has no later one, so it keeps that until its rest ends, and then runs once.
func TestATaskThatRunsOnceWaitsForItsRestToEnd(t *testing.T) {
	for name, wake := range map[string]func(*harness, Input, *Task){
		"the month ends": func(h *harness, _ Input, _ *Task) {
			now := h.svc.now
			h.svc.now = func() time.Time { return now().AddDate(0, 1, 0) }
		},
		"the limit is raised": func(h *harness, in Input, task *Task) {
			in.MonthlyBudgetUSD = new(1000.0)
			_, err := h.svc.Update(t.Context(), h.alice, task.ID, in)
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, in, task := resting(t, 0.05)
			ctx := t.Context()
			at := h.svc.now().Add(-time.Minute).UTC().Truncate(time.Second)
			in.Trigger = Trigger{Type: TriggerOnce, RunAt: &at}
			task, err := h.svc.Update(ctx, h.alice, task.ID, in)
			require.NoError(t, err)
			require.NotNil(t, task.LimitReachedUntil)
			for range 2 {
				n, err := h.svc.store.enqueueDue(ctx, h.svc.now())
				require.NoError(t, err)
				assert.Zero(t, n)
			}
			got, err := h.svc.Get(ctx, task.ID)
			require.NoError(t, err)
			require.NotNil(t, got.NextRunAt)
			assert.True(t, got.NextRunAt.Equal(at))

			// One that was queued when the rest began gives its time back
			_, err = h.svc.store.db.Exec(ctx, `INSERT INTO task_runs (task_id, status, triggered_by, scheduled_for) VALUES ($1, 'pending', 'once', $2)`, task.ID, at)
			require.NoError(t, err)
			_, err = h.svc.store.db.Exec(ctx, `UPDATE tasks SET next_run_at = NULL WHERE id = $1`, task.ID)
			require.NoError(t, err)
			claimed, err := h.svc.store.claimRun(ctx, h.svc.replica, 1)
			require.NoError(t, err)
			require.Nil(t, claimed)
			assert.Zero(t, h.onceRuns(t, task.ID))

			wake(h, in, task)
			n, err := h.svc.store.enqueueDue(ctx, h.svc.now())
			require.NoError(t, err)
			assert.Equal(t, 1, n)
			n, err = h.svc.store.enqueueDue(ctx, h.svc.now())
			require.NoError(t, err)
			assert.Zero(t, n, "once is once")
		})
	}
}

func (h *harness) onceRuns(t *testing.T, taskID string) (n int) {
	t.Helper()
	require.NoError(t, h.svc.store.db.QueryRow(t.Context(), `SELECT count(*) FROM task_runs WHERE task_id = $1 AND triggered_by = 'once'`, taskID).Scan(&n))
	return n
}

// once has the one run of a task start and end, and returns the task after it.
func (h *harness) once(t *testing.T, taskID string) *Task {
	t.Helper()
	n, err := h.svc.store.enqueueDue(t.Context(), h.svc.now())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	claimed, err := h.svc.store.claimRun(t.Context(), h.svc.replica, 1)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	h.svc.execute(t.Context(), claimed)
	got, err := h.svc.Get(t.Context(), taskID)
	require.NoError(t, err)
	return got
}

// The run of its one time that finds the limit spent before it asked a model anything has done nothing yet, so the task gets that time back and keeps it until the rest ends.
func TestTheOneRunThatFindsTheLimitSpentGivesItsTimeBack(t *testing.T) {
	setUp := func(t *testing.T, limit float64) (*harness, Input, *Task, time.Time) {
		h, in, task := resting(t, 0.2)
		at := h.svc.now().Add(-time.Minute).UTC().Truncate(time.Second)
		in.Trigger, in.MonthlyBudgetUSD = Trigger{Type: TriggerOnce, RunAt: &at}, &limit
		task, err := h.svc.Update(t.Context(), h.alice, task.ID, in)
		require.NoError(t, err)
		require.Nil(t, task.LimitReachedUntil)
		return h, in, task, at
	}

	t.Run("and runs once when the limit is raised, paused and resumed or not", func(t *testing.T) {
		h, in, task, at := setUp(t, 0.2)
		got := h.once(t, task.ID)
		require.NotNil(t, got.LimitReachedUntil)
		require.NotNil(t, got.NextRunAt)
		assert.True(t, got.NextRunAt.Equal(at))
		assert.Len(t, h.report.titles, 1)
		assert.Zero(t, h.onceRuns(t, task.ID))
		for _, on := range []bool{false, true} {
			in.Enabled = &on
			_, err := h.svc.Update(t.Context(), h.alice, task.ID, in)
			require.NoError(t, err)
		}
		in.MonthlyBudgetUSD = new(1000.0)
		_, err := h.svc.Update(t.Context(), h.alice, task.ID, in)
		require.NoError(t, err)
		h.model.replies = append(h.model.replies, done("Done."))
		got = h.once(t, task.ID)
		assert.Nil(t, got.NextRunAt)
		require.NotNil(t, got.LastRun)
		assert.Equal(t, StatusSucceeded, got.LastRun.Status)
		assert.Equal(t, 1, h.onceRuns(t, task.ID))
	})

	t.Run("and runs only on the date it is moved to", func(t *testing.T) {
		h, in, task, _ := setUp(t, 0.2)
		h.once(t, task.ID)
		later := h.svc.now().AddDate(0, 2, 0).UTC().Truncate(time.Second)
		in.Trigger.RunAt, in.MonthlyBudgetUSD = &later, new(1000.0)
		got, err := h.svc.Update(t.Context(), h.alice, task.ID, in)
		require.NoError(t, err)
		require.NotNil(t, got.NextRunAt)
		assert.True(t, got.NextRunAt.Equal(later))
		n, err := h.svc.store.enqueueDue(t.Context(), h.svc.now())
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Zero(t, h.onceRuns(t, task.ID))
	})

	t.Run("and tries again once another call has given back what it held", func(t *testing.T) {
		h, in, task, at := setUp(t, 1000)
		_, err := h.svc.store.db.Exec(t.Context(), `UPDATE model_usage SET reserved_usd = 999.99, reserved_until = NOW() + interval '20 minutes' WHERE task_id = $1`, task.ID)
		require.NoError(t, err)
		got := h.once(t, task.ID)
		assert.Nil(t, got.LimitReachedUntil)
		require.NotNil(t, got.NextRunAt)
		assert.WithinDuration(t, time.Now().Add(20*time.Minute), *got.NextRunAt, time.Minute)

		// It ran for its own date, however late, so saving it afterwards does not have it run again
		_, err = h.svc.store.db.Exec(t.Context(), `UPDATE model_usage SET reserved_usd = 0, reserved_until = NULL WHERE task_id = $1`, task.ID)
		require.NoError(t, err)
		_, err = h.svc.store.db.Exec(t.Context(), `UPDATE tasks SET next_run_at = next_run_at - interval '20 minutes 5 seconds' WHERE id = $1`, task.ID)
		require.NoError(t, err)
		h.model.replies = append(h.model.replies, done("Done."))
		h.once(t, task.ID)
		var status string
		var slot time.Time
		require.NoError(t, h.svc.store.db.QueryRow(t.Context(), `SELECT status, scheduled_for FROM task_runs WHERE task_id = $1 AND triggered_by = 'once'`, task.ID).Scan(&status, &slot))
		require.Equal(t, StatusSucceeded, status)
		assert.True(t, slot.Equal(at))
		in.Description = "Saved again"
		got, err = h.svc.Update(t.Context(), h.alice, task.ID, in)
		require.NoError(t, err)
		assert.Nil(t, got.NextRunAt)
	})

	t.Run("but not one that was stopped part-way", func(t *testing.T) {
		h, _, task, _ := setUp(t, 1000)
		h.model.replies = append(h.model.replies, func(turn llm.Turn) *llm.Reply {
			_, err := h.svc.store.db.Exec(t.Context(), `UPDATE model_usage SET cost_usd = 5000 WHERE task_id = $1`, task.ID)
			assert.NoError(t, err)
			return reply(toolCall("c1", "search_catalog", map[string]any{"query": "orders"}))(turn)
		})
		got := h.once(t, task.ID)
		require.NotNil(t, got.LimitReachedUntil)
		assert.Nil(t, got.NextRunAt)
		assert.Equal(t, 1, h.onceRuns(t, task.ID))
		require.Len(t, h.report.messages, 1)
		assert.NotContains(t, h.report.messages[0], "runs again")
		assert.Contains(t, h.report.messages[0], "by hand")
	})
}

// A run by hand spends the limit while the one run waits behind it, so that run is still to come and its owner is not told otherwise.
func TestARunByHandThatSpendsTheLimitLeavesTheOneRunToCome(t *testing.T) {
	h, in, task := resting(t, 1000)
	ctx := t.Context()
	at := h.svc.now().Add(-time.Minute).UTC().Truncate(time.Second)
	in.Trigger = Trigger{Type: TriggerOnce, RunAt: &at}
	_, err := h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	h.model.replies = append(h.model.replies, func(turn llm.Turn) *llm.Reply {
		_, err := h.svc.store.enqueueDue(ctx, h.svc.now())
		assert.NoError(t, err)
		_, err = h.svc.store.db.Exec(ctx, `UPDATE model_usage SET cost_usd = 5000 WHERE task_id = $1`, task.ID)
		assert.NoError(t, err)
		return done("Done.")(turn)
	})
	run, err := h.svc.RunNow(ctx, h.alice, task.ID)
	require.NoError(t, err)
	claimed, err := h.svc.store.claimRun(ctx, h.svc.replica, 1)
	require.NoError(t, err)
	require.Equal(t, run.ID, claimed.ID)
	h.svc.execute(ctx, claimed)

	require.Len(t, h.report.messages, 1)
	assert.Contains(t, h.report.messages[0], "It waits until "+monthStart(h.svc.now()).AddDate(0, 1, 0).Format("2 January")+" (UTC), unless you raise the limit")
	got, err := h.svc.Get(ctx, task.ID)
	require.NoError(t, err)
	require.NotNil(t, got.NextRunAt)
	assert.True(t, got.NextRunAt.Equal(at))
	assert.Zero(t, h.onceRuns(t, task.ID), "it does not look queued, and pausing keeps its time")
}

// A date after the month's end is not held up by the limit.
func TestTheOneRunOfALaterMonthIsNotSaidToWait(t *testing.T) {
	h, in, task := resting(t, 1000)
	ctx := t.Context()
	at := monthStart(h.svc.now()).AddDate(0, 2, 2)
	in.Trigger = Trigger{Type: TriggerOnce, RunAt: &at}
	_, err := h.svc.Update(ctx, h.alice, task.ID, in)
	require.NoError(t, err)
	h.model.replies = append(h.model.replies, func(turn llm.Turn) *llm.Reply {
		_, err := h.svc.store.db.Exec(ctx, `UPDATE model_usage SET cost_usd = 5000 WHERE task_id = $1`, task.ID)
		assert.NoError(t, err)
		return done("Done.")(turn)
	})
	h.queued(t, task)
	require.Len(t, h.report.messages, 1)
	assert.Contains(t, h.report.messages[0], "It still runs on "+at.Format("2 January")+" (UTC)")
	assert.NotContains(t, h.report.messages[0], "raise the limit")
}
