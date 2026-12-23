package tasks

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What a run and a draft do with the models they may use. That sensitive data reaches none that may not have it is proved on the whole server, in internal/api/v1.

func (f *fakeModels) connect(id string, m llm.ChatModel, where modelconn.Location, price *float64) {
	if f.byID == nil {
		f.byID = map[string]*modelconn.Resolved{}
	}
	f.byID[id] = &modelconn.Resolved{Model: m, Connection: modelconn.Connection{ID: id, Name: "Model " + id, Model: id, ContextTokens: 200000, Location: where, InputPricePerMTok: price, OutputPricePerMTok: price}}
}

func ranOut(string) error { return errors.New("connection reset by peer") }

func TestAFallbackIsNamedAboveTheResultAndInTheRun(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.model.err = ranOut("")
	spare := &scripted{replies: []func(llm.Turn) *llm.Reply{done("Nothing is wrong.")}}
	h.models.connect("spare", spare, modelconn.LocationLocal, nil)
	in := ordersTask()
	in.FallbackModelConnectionID = "spare"
	task, err := h.svc.Create(ctx, h.alice, in)
	require.NoError(t, err)

	run := h.queued(t, task)
	require.Equal(t, StatusSucceeded, run.Status, run.Error)
	assert.True(t, strings.HasPrefix(run.Result.Summary, "Ran on Model spare after Default model failed"), run.Result.Summary)
	assert.Contains(t, run.Result.Summary, "Nothing is wrong.")
	assert.Equal(t, "spare", run.ModelConnectionID)
	assert.Equal(t, "Model spare", run.ModelConnectionName)

	// The next run starts on the run model again
	h.model.err, h.model.turns, h.model.replies = nil, nil, []func(llm.Turn) *llm.Reply{done("All is well.")}
	run = h.queued(t, task)
	assert.Equal(t, defaultConnection, run.ModelConnectionID)
	assert.Equal(t, "All is well.", run.Result.Summary)
}

func TestEveryModelATaskNamesHasToBeThere(t *testing.T) {
	for slot, tc := range map[string]struct {
		set func(*Input, string)
		why string
	}{
		"planning_model_connection_id": {func(in *Input, id string) { in.PlanningModelConnectionID = id }, "The model that decides on its changes was removed. Choose another, then resume."},
		"fallback_model_connection_id": {func(in *Input, id string) { in.FallbackModelConnectionID = id }, "Its fallback model was removed. Choose another, then resume."},
	} {
		t.Run(slot, func(t *testing.T) {
			h := newHarness(t)
			ctx := t.Context()
			in := ordersTask()
			tc.set(&in, "gone")
			_, err := h.svc.Create(ctx, h.alice, in)
			wantInvalid(t, err, slot)

			h.models.connect("other", &scripted{}, modelconn.LocationLocal, nil)
			tc.set(&in, " other ")
			task, err := h.svc.Create(ctx, h.alice, in)
			require.NoError(t, err)
			got, err := h.svc.Get(ctx, task.ID)
			require.NoError(t, err)
			assert.Equal(t, []string{in.PlanningModelConnectionID, in.FallbackModelConnectionID}, []string{pad(got.PlanningModelConnectionID), pad(got.FallbackModelConnectionID)})

			h.models.byID = nil
			_, err = h.svc.RunNow(ctx, h.alice, task.ID)
			require.ErrorIs(t, err, ErrModelRemoved)
			run := h.queued(t, task)
			assert.Equal(t, CodeModelUnavailable, run.ErrorCode)
			assert.Equal(t, tc.why, run.Error)
			assert.Empty(t, h.model.turns, "no model is asked once one it names is gone")
			got, err = h.svc.Get(ctx, task.ID)
			require.NoError(t, err)
			assert.False(t, got.Enabled)
			assert.Equal(t, tc.why, got.DisabledReason)
		})
	}
}

func pad(id string) string {
	if id == "" {
		return ""
	}
	return " " + id + " "
}

func TestAnAgentStopsAtItsBudget(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.MonthlyBudgetUSD = new(2.0)
	_, err := h.svc.Create(ctx, h.alice, in)
	wantInvalid(t, err, "monthly_budget_usd")
	assert.ErrorContains(t, err, "Default model")

	// 110 tokens a call at a dollar for each thousand: 0.11
	h.models.connect(defaultConnection, h.model, modelconn.LocationExternal, new(1000.0))
	for _, bad := range []float64{0, -1, 0.004, maxBudgetUSD + 1} {
		in.MonthlyBudgetUSD = &bad
		_, err = h.svc.Create(ctx, h.alice, in)
		wantInvalid(t, err, "monthly_budget_usd")
	}
	h.models.connect("free", &scripted{}, modelconn.LocationLocal, nil)
	in.MonthlyBudgetUSD, in.FallbackModelConnectionID = new(100.0), "free"
	_, err = h.svc.Create(ctx, h.alice, in)
	wantInvalid(t, err, "monthly_budget_usd")
	in.FallbackModelConnectionID = ""
	task, err := h.svc.Create(ctx, h.alice, in)
	require.NoError(t, err)

	h.model.replies = []func(llm.Turn) *llm.Reply{done("Done.")}
	run := h.queued(t, task)
	require.Equal(t, StatusSucceeded, run.Status, run.Error)
	costs(t, run, 0.11)
	month, err := h.svc.ThisMonth(ctx, task)
	require.NoError(t, err)
	assert.Nil(t, month.OverUntil)
	assert.InDelta(t, 0.11, *month.CostUSD, 1e-9)

	// What is left does not cover the most a call may cost, so none is made
	set := func(usd float64) {
		t.Helper()
		in.MonthlyBudgetUSD = &usd
		task, err = h.svc.Update(ctx, h.alice, task.ID, in)
		require.NoError(t, err)
	}
	set(0.2)
	h.model.turns, h.model.replies = nil, []func(llm.Turn) *llm.Reply{done("Done.")}
	run = h.queued(t, task)
	assert.Equal(t, agent.CodeBudgetReached, run.ErrorCode, run.Error)
	assert.Empty(t, h.model.turns)

	// With nothing left it does not start at all, by hand or otherwise
	set(0.11)
	var full *limitspkg.ErrLimitExceeded
	_, err = h.svc.RunNow(ctx, h.alice, task.ID)
	require.ErrorAs(t, err, &full)
	assert.Contains(t, full.Message, "$0.11")
	run = h.queued(t, task)
	assert.Equal(t, agent.CodeBudgetReached, run.ErrorCode, "its own limit, not one on all agents")
	started, err := h.svc.store.runsStartedSince(ctx, time.Now().Add(-time.Hour), false)
	require.NoError(t, err)
	h.queued(t, task)
	again, err := h.svc.store.runsStartedSince(ctx, time.Now().Add(-time.Hour), false)
	require.NoError(t, err)
	assert.Equal(t, started, again, "a run that never reached the model counts towards no limit")
	assert.Equal(t, full.Message, run.Error)
	assert.Zero(t, run.Usage.Steps)

	// A higher budget lets it go on, and so does the next month
	set(1000)
	run = h.queued(t, task)
	assert.Equal(t, StatusSucceeded, run.Status, run.Error)
	set(0.11)
	month, err = h.svc.ThisMonth(ctx, task)
	require.NoError(t, err)
	require.NotNil(t, month.OverUntil)
	h.svc.now = func() time.Time { return month.OverUntil.Add(time.Hour) }
	require.NoError(t, h.svc.checkBudget(ctx, task))
}

// A price that goes away does not turn a budget off.
func TestABudgetWithoutAPriceStopsTheRun(t *testing.T) {
	h := newHarness(t)
	h.models.connect(defaultConnection, h.model, modelconn.LocationExternal, new(1.0))
	in := ordersTask()
	in.MonthlyBudgetUSD = new(100.0)
	task, err := h.svc.Create(t.Context(), h.alice, in)
	require.NoError(t, err)
	h.models.byID = nil
	run := h.queued(t, task)
	assert.Equal(t, agent.CodeBudgetReached, run.ErrorCode, run.Error)
	assert.Empty(t, h.model.turns)
}

func TestARunKeepsWhatItHeld(t *testing.T) {
	h := newHarness(t)
	h.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(1) FROM nowhere"})), done("Done.")}
	task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
	require.NoError(t, err)
	run, err := h.svc.GetRun(t.Context(), h.queued(t, task).ID, reader)
	require.NoError(t, err)
	assert.Greater(t, run.Held.Class, sensitivity.Class(""))
	assert.NotEqual(t, sensitivity.Clean, run.Held.Class, "nobody can tell where these rows come from")
	assert.NotEmpty(t, run.Held.Why)

	// One that never began holds nobody knows what
	h.models.err = modelconn.ErrNoModel
	run, err = h.svc.GetRun(t.Context(), h.queued(t, task).ID, reader)
	require.NoError(t, err)
	assert.Equal(t, sensitivity.Held{}, run.Held)
}

// A model that takes over is told of one data tag, and everything it is shown from outside is under it, with what it has not seen as well as with what the other model had.
func TestAModelThatTakesOverFindsAllDataUnderTheTagItWasTold(t *testing.T) {
	named := regexp.MustCompile(`wrapped in <(data-[^>]+)> tags`)
	query := func() *llm.Reply {
		return reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT id FROM nowhere"}))(llm.Turn{})
	}
	for name, tc := range map[string]struct {
		rule   modelconn.SensitiveData
		first  func(llmtest.Request) (*llm.Reply, error)
		change func(*Input)
	}{
		"switched": {modelconn.SensitiveData{ContinueOn: "other"}, func(llmtest.Request) (*llm.Reply, error) { return query(), nil }, func(*Input) {}},
		"fell back": {modelconn.SensitiveData{Allowed: modelconn.AllowedAny}, func(r llmtest.Request) (*llm.Reply, error) {
			if len(r.Turn.Results) > 0 {
				return nil, ranOut("")
			}
			return query(), nil
		}, func(in *Input) { in.FallbackModelConnectionID = "other" }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			first, second := &llmtest.Recorder{ModelName: "first", Protocol: "a", Answer: tc.first}, &llmtest.Recorder{ModelName: "second", Protocol: "b", Answer: func(llmtest.Request) (*llm.Reply, error) {
				return done("Done.")(llm.Turn{}), nil
			}}
			h.models.rule, h.models.classifier = tc.rule, h.svc.sensitive
			h.models.connect(defaultConnection, first, modelconn.LocationExternal, nil)
			h.models.connect("other", second, modelconn.LocationLocal, nil)
			in := ordersTask()
			tc.change(&in)
			task, err := h.svc.Create(context.Background(), h.alice, in)
			require.NoError(t, err)
			run := h.queued(t, task)
			require.Equal(t, StatusSucceeded, run.Status, run.Error)

			require.Len(t, second.Requests(), 1)
			got := second.Requests()[0]
			require.NotEmpty(t, got.Past)
			tag := named.FindStringSubmatch(got.Past[0].Turn.Text)
			require.NotNil(t, tag, got.Past[0].Turn.Text)
			results := got.Turn.Results
			for _, x := range got.Past {
				results = append(results, x.Turn.Results...)
			}
			require.NotEmpty(t, results)
			for _, r := range results {
				assert.Contains(t, r.Content, "<"+tag[1]+">")
				assert.Equal(t, 1, strings.Count(r.Content, "</"+tag[1]+">"))
			}
		})
	}
}
