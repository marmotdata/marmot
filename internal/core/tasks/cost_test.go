package tasks

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// priced has the default model cost in and out US dollars per million tokens.
func (h *harness) priced(in, out float64) {
	h.models.byID = map[string]*modelconn.Resolved{"conn-default": {Model: h.model, Connection: modelconn.Connection{
		ID: "conn-default", Name: "Default model", Model: "scripted", ContextTokens: 200000, InputPricePerMTok: &in, OutputPricePerMTok: &out,
	}}}
}

func costs(t *testing.T, r *Run, want float64) {
	t.Helper()
	if got := r.Usage.EstimatedCostUSD; got == nil || math.Abs(*got-want) > 1e-12 {
		t.Errorf("estimated cost = %v, want %v", got, want)
	}
}

func TestARunKeepsWhatItCostWhenItEnded(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.ModelConnectionID = "conn-default"
	h.priced(3, 15)
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	// Two calls, 200 tokens in and 20 out. 60 of those in were read from the cache at the plain price, and 30 written to it at 1.25 times that
	h.model.replies = []func(llm.Turn) *llm.Reply{func(turn llm.Turn) *llm.Reply {
		r := looks(turn)
		r.Usage.CacheRead, r.Usage.CacheWrite = 60, 30
		return r
	}, finishes}
	run := h.queued(t, task)
	costs(t, run, 170*3e-6+30*3.75e-6+20*15e-6)
	if raw, _ := json.Marshal(run); !strings.Contains(string(raw), `"estimated_cost_usd":0.00092`) {
		t.Errorf("the API's run: %s", raw)
	}

	h.priced(300, 1500)
	runs, _, _, err := h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 5}, reader)
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	costs(t, runs[0], 0.0009225)
}

func TestTheCostOfARunThatDidNotEndWell(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.ModelConnectionID = "conn-default"
	in.Limits.MaxSteps = 1
	h.priced(1, 1)
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}

	// A call costs what it did when it was made, so a price changed during the run changes nothing of it
	h.model.replies = []func(llm.Turn) *llm.Reply{looks, looks, looks}
	h.model.before = func(int) { h.priced(2, 2) }
	run := h.queued(t, task)
	if run.ErrorCode != agent.CodeStepLimit {
		t.Fatalf("%s %s", run.ErrorCode, run.Error)
	}
	costs(t, run, 110*1e-6)

	// Nor does a model removed during it
	h.model.before = func(int) { h.models.byID = nil }
	costs(t, h.queued(t, task), 110*2e-6)

	// A run whose server went away cost what its calls did, whatever the prices are now
	h.priced(4, 4)
	if _, err := h.svc.store.db.Exec(ctx, `
		UPDATE task_runs SET status = 'running', finished_at = NULL, estimated_cost_usd = NULL, heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.failStale(ctx, time.Now().Add(-staleAfter)); err != nil {
		t.Fatal(err)
	}
	stale, err := h.svc.GetRun(ctx, run.ID, reader)
	if err != nil || stale.ErrorCode != CodeInterrupted {
		t.Fatal(stale, err)
	}
	costs(t, stale, 110*1e-6)

	// A run that never reached the model cost nothing that could be told
	h.model.err, h.model.before = llm.ErrRateLimited, nil
	if run = h.queued(t, task); run.Usage.EstimatedCostUSD != nil {
		t.Errorf("a run without tokens: %v", *run.Usage.EstimatedCostUSD)
	}
}

func TestARunWithoutPricesHasNoCost(t *testing.T) {
	h := newHarness(t)
	h.model.replies = []func(llm.Turn) *llm.Reply{finishes}
	run := h.queued(t, h.agentNamed(t, "orders"))
	if raw, _ := json.Marshal(run); run.Usage.InputTokens == 0 || strings.Contains(string(raw), "estimated_cost") {
		t.Errorf("%s", raw)
	}
}
