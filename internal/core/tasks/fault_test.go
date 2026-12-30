package tasks

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
)

// A run that panics ends as failed, tells what it used and leaves its place to the next one.
func TestARunThatPanicsEndsAsFailed(t *testing.T) {
	h := newHarness(t)
	task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(*) AS orders FROM orders"})),
		func(llm.Turn) *llm.Reply { panic("how many orders are there") },
		reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "There are none."})),
	}
	insert := func(task *Task) string {
		t.Helper()
		id, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "user:alice", nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ended := func(id string) *Run {
		t.Helper()
		for range 200 {
			r, err := h.svc.GetRun(t.Context(), id, reader)
			if err != nil {
				t.Fatal(err)
			}
			if r.FinishedAt != nil {
				return r
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("the run never ended")
		return nil
	}
	broke, next := insert(task), insert(h.agentNamed(t, "another"))
	h.svc.Start(context.Background())
	defer h.svc.Stop()

	r := ended(broke)
	if r.Status != StatusFailed || r.ErrorCode != CodeInternal || !strings.Contains(r.Error, "inside Marmot") {
		t.Errorf("it ended as %s %s %q", r.Status, r.ErrorCode, r.Error)
	}
	if strings.Contains(r.Error, "orders") {
		t.Errorf("it says what the panic said: %q", r.Error)
	}
	if r.Usage.InputTokens != 100 {
		t.Errorf("what it used is lost: %d tokens", r.Usage.InputTokens)
	}
	if r := ended(next); r.Status != StatusSucceeded {
		t.Errorf("the run after it, with room for one at a time, ended as %s %s", r.Status, r.Error)
	}
}

// What breaks around the agent's own part ends the run as well.
func TestARunThatPanicsOutsideTheAgentEndsAsFailed(t *testing.T) {
	h := newHarness(t)
	task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.svc.models = struct{ Models }{}
	if r := h.queued(t, task); r.Status != StatusFailed || r.ErrorCode != CodeInternal {
		t.Errorf("it ended as %s %s", r.Status, r.ErrorCode)
	}
}

// breaksOnce panics the first time it is asked for the settings.
type breaksOnce struct {
	Actions
	broke bool
}

func (b *breaksOnce) Settings(ctx context.Context) (*actions.Settings, error) {
	if !b.broke {
		b.broke = true
		panic("settings")
	}
	return b.Actions.Settings(ctx)
}

func TestAnEventThatPanicsForOneAgentWaitsAndHoldsUpNoOther(t *testing.T) {
	a := newActionHarness(t)
	one, two := everyTime("one"), everyTime("two")
	one.Actions, two.Actions = nil, nil
	ids := []string{a.mustCreate(t, one).ID, a.mustCreate(t, two).ID}
	a.svc.actions = &breaksOnce{Actions: a.svc.actions}
	if err := a.svc.HandleTriggerEvent(t.Context(), runnerEvent("api", "crash_looping", a.clock)); err != nil {
		t.Fatal(err)
	}
	started := func() int { return a.eventRuns(t, ids[0], "") + a.eventRuns(t, ids[1], "") }
	if n := started(); n != 1 {
		t.Fatalf("%d agents started, want the other one", n)
	}
	a.retry(t, eventRetryEvery)
	if n := started(); n != 2 {
		t.Errorf("%d agents started after the retry, want both", n)
	}
}
