package tasks

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// capped is a harness whose agents may use limit tokens a month.
func capped(t *testing.T, limit int64) *harness {
	h := newHarness(t)
	h.svc.cfg.Plan.TokensPerMonth = limit
	return h
}

func (h *harness) agentNamed(t *testing.T, name string) *Task {
	t.Helper()
	in := ordersTask()
	in.Name, in.Trigger = name, Trigger{Type: TriggerManual}
	task, err := h.svc.Create(t.Context(), h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// queued runs a task the way its schedule would, which no refusal to Run now stands before.
func (h *harness) queued(t *testing.T, task *Task) *Run {
	t.Helper()
	if _, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "user:alice", nil); err != nil {
		t.Fatal(err)
	}
	return h.runOne(t)
}

func (h *harness) used(t *testing.T) int64 {
	t.Helper()
	n, err := h.svc.store.tokensSince(t.Context(), monthStart(h.svc.now()))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

var (
	looks    = reply(toolCall("c", "list_sources", map[string]any{}))
	finishes = reply(toolCall("c", "submit_result", map[string]any{"outcome": "completed", "summary": "Done."}))
)

func TestAUsedUpMonthStopsRunsWithoutBlamingTheAgent(t *testing.T) {
	h := capped(t, 200)
	ctx := t.Context()
	task := h.agentNamed(t, "orders")
	h.model.replies = []func(llm.Turn) *llm.Reply{looks, looks, finishes}

	// The run may use what the month has left, 200, and is stopped by the first check after it passed it
	run := h.queued(t, task)
	next := monthStart(time.Now()).AddDate(0, 1, 0)
	why := "Agents here have used all the tokens they may use this month. They can run again from " + next.Format("2 January 2006") + " (UTC). Whoever runs Marmot can change the limit with the agents.tokens_per_month setting."
	if run.Status != StatusFailed || run.ErrorCode != CodeLimitExceeded || run.Error != "This run stopped before it finished. "+why || h.used(t) != 220 {
		t.Fatalf("%s %s %q, used %d", run.Status, run.ErrorCode, run.Error, h.used(t))
	}
	for range 3 {
		if run = h.queued(t, task); run.ErrorCode != CodeLimitExceeded || run.Error != "This run did not start. "+why || run.Usage.Steps != 0 {
			t.Fatalf("%s %q %+v", run.ErrorCode, run.Error, run.Usage)
		}
	}
	var le *limitspkg.ErrLimitExceeded
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); !errors.As(err, &le) || le.Current != 220 || le.Limit != 200 || le.Error() != "This run did not start. "+why {
		t.Errorf("Run now: %v", err)
	}

	got, err := h.svc.Get(ctx, task.ID)
	if err != nil || !got.Enabled || got.DisabledReason != "" || got.ActionsPaused {
		t.Errorf("the agent stays on: %+v %v", got, err)
	}
	if _, _, attention, err := h.svc.List(ctx, ListFilter{Limit: 10}); err != nil || attention != 0 {
		t.Errorf("nothing about the agent needs attention: %d %v", attention, err)
	}
	if _, n, err := h.svc.store.listResults(ctx, ResultFilter{Attention: true, Limit: 10}, false); err != nil || n != 0 {
		t.Errorf("no run needs attention: %d %v", n, err)
	}
	if len(h.report.runs) != 1 {
		t.Errorf("its owner is told once, not of each run: %d", len(h.report.runs))
	}

	// A new month starts from nothing, and reaching it again is news
	h.svc.now = func() time.Time { return next }
	if _, err := h.svc.checkPlanForRun(ctx, &agent.Limits{MaxTokens: 100}); err != nil {
		t.Errorf("the next month: %v", err)
	}
}

// The limit a run was saved with is its own, whatever the month has left.
func TestARunThatUsesItsOwnTokensFailsForThat(t *testing.T) {
	h := capped(t, 1000)
	in := ordersTask()
	in.Limits.MaxTokens = 200
	task, err := h.svc.Create(t.Context(), h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{looks, looks, finishes}
	if run := h.queued(t, task); run.ErrorCode != agent.CodeTokenLimit || strings.Contains(run.Error, "month") {
		t.Errorf("%s %q", run.ErrorCode, run.Error)
	}
	if _, _, attention, err := h.svc.List(t.Context(), ListFilter{Limit: 10}); err != nil || attention != 1 {
		t.Errorf("that one needs attention: %d %v", attention, err)
	}
}

// Each of the runs under way may use what was left when it started, and the last call of each may pass that.
func TestRunsAtOncePassTheMonthByAtMostWhatWasLeft(t *testing.T) {
	const limit, left, call = 500, 200, 110
	h := capped(t, limit)
	ctx := t.Context()
	h.svc.cfg.MaxConcurrentRuns = 2
	spent := h.agentNamed(t, "spent")
	h.model.replies = []func(llm.Turn) *llm.Reply{finishes}
	h.queued(t, spent)
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE task_runs SET input_tokens = $1, output_tokens = 0`, limit-left); err != nil {
		t.Fatal(err)
	}

	h.model.turns, h.model.replies = nil, slices.Repeat([]func(llm.Turn) *llm.Reply{looks}, 20)
	// The first call of each waits for the other's, so that both started on the same count
	var both sync.WaitGroup
	both.Add(2)
	h.model.before = func(n int) {
		if n <= 2 {
			both.Done()
			both.Wait()
		}
	}
	var wg sync.WaitGroup
	for _, name := range []string{"one", "two"} {
		if _, err := insertManualRun(ctx, h.svc.store.db, h.agentNamed(t, name).ID, "user:alice", nil); err != nil {
			t.Fatal(err)
		}
		r, err := h.svc.store.claimRun(ctx, h.svc.replica, 2)
		if err != nil || r == nil {
			t.Fatal(r, err)
		}
		wg.Go(func() { h.svc.execute(ctx, r) })
	}
	wg.Wait()
	if used := h.used(t); used != limit-left+2*2*call || used > limit+left+2*call {
		t.Errorf("used %d of %d", used, limit)
	}

	// A run that starts while another is under way is given only what that one has not reported using
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE task_runs SET status = 'running', input_tokens = 50, output_tokens = 0`); err != nil {
		t.Fatal(err)
	}
	limits := agent.Limits{MaxTokens: 100000}
	if tight, err := h.svc.checkPlanForRun(ctx, &limits); err != nil || !tight || limits.MaxTokens != limit-3*50 {
		t.Errorf("left %d, %v, %v", limits.MaxTokens, tight, err)
	}
}

func TestDeletingAgentsOrOldRunsGivesNoTokensBack(t *testing.T) {
	h := capped(t, 100)
	ctx := t.Context()
	first, second := h.agentNamed(t, "first"), h.agentNamed(t, "second")
	h.model.replies = []func(llm.Turn) *llm.Reply{finishes, finishes}
	h.queued(t, first)
	h.svc.cfg.Plan.TokensPerMonth = 1000
	h.queued(t, second)
	if used := h.used(t); used != 220 {
		t.Fatalf("used %d", used)
	}
	if err := h.svc.Delete(ctx, h.alice, first.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := h.svc.store.deleteRunsBefore(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("removed %d, %v", n, err)
	}
	if used := h.used(t); used != 220 {
		t.Errorf("used %d after they were deleted", used)
	}
	if n, err := h.svc.store.tokensSince(ctx, monthStart(time.Now()).AddDate(0, 1, 0)); err != nil || n != 0 {
		t.Errorf("next month starts with %d, %v", n, err)
	}
}
