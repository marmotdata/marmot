package tasks_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	core "github.com/marmotdata/marmot/internal/core/tasks"
)

func TestTheModelsAndTheBudgetOfAnAgent(t *testing.T) {
	r := newRig(t)
	_, alice := r.person("alice", "user")
	it := r.agent(alice, func(in *core.Input) {
		in.PlanningModelConnectionID, in.FallbackModelConnectionID, in.MonthlyBudgetUSD = "m", "m", new(5.0)
	})
	path := "/api/v1/tasks/" + it.ID
	for range 2 {
		assert.Equal(t, []string{"m", "Scripted", "m", "Scripted"}, []string{it.PlanningModelConnectionID, it.PlanningModel, it.FallbackModelConnectionID, it.FallbackModel})
		require.NotNil(t, it.MonthlyBudgetUSD)
		assert.InDelta(t, 5, *it.MonthlyBudgetUSD, 0)
		r.ok(alice, http.StatusOK, "GET", path, nil, it)
	}

	in := core.Input{Name: it.Name, Prompt: it.Prompt, Trigger: it.Trigger}
	for field, change := range map[string]func(*core.Input){
		"planning_model_connection_id": func(in *core.Input) { in.PlanningModelConnectionID = "gone" },
		"fallback_model_connection_id": func(in *core.Input) { in.FallbackModelConnectionID = "gone" },
		"monthly_budget_usd":           func(in *core.Input) { in.MonthlyBudgetUSD = new(-1.0) },
	} {
		bad := in
		change(&bad)
		e := r.refused(alice, http.StatusBadRequest, "invalid", "PUT", path, bad)
		if assert.Len(t, e.Fields, 1, field) {
			assert.Equal(t, field, e.Fields[0].Field)
		}
	}

	// Saving replaces everything, so what is left out goes
	r.ok(alice, http.StatusOK, "PUT", path, in, it)
	assert.Empty(t, it.PlanningModelConnectionID+it.PlanningModel+it.FallbackModelConnectionID+it.FallbackModel)
	assert.Nil(t, it.MonthlyBudgetUSD)
}

func TestAgentsAreFoundByTheModelTheyName(t *testing.T) {
	r := newRig(t)
	_, alice := r.person("alice", "user")
	var want []string
	for _, change := range []func(*core.Input){
		func(in *core.Input) { in.ModelConnectionID = "m" },
		func(in *core.Input) { in.PlanningModelConnectionID = "m" },
		func(in *core.Input) { in.FallbackModelConnectionID = "m" },
	} {
		want = append(want, r.agent(alice, change).ID)
	}
	other := r.agent(alice, nil).ID

	ids := func(query string) []string {
		t.Helper()
		var got tasksAPI.TaskList
		r.ok(alice, http.StatusOK, "GET", "/api/v1/tasks"+query, nil, &got)
		assert.Equal(t, len(got.Tasks), got.Total)
		var out []string
		for _, it := range got.Tasks {
			out = append(out, it.ID)
		}
		return out
	}
	assert.ElementsMatch(t, want, ids("?model=m"))
	assert.Empty(t, ids("?model=another"))
	assert.ElementsMatch(t, append(want, other), ids(""))
}

func TestOnlySomeMaySeeWhatAnAgentSpent(t *testing.T) {
	r := newRig(t)
	_, owner := r.person("alice", "user")
	_, other := r.person("bob", "user")
	it := r.agent(owner, nil)
	run := r.finished(it.Task)
	r.exec(`UPDATE task_runs SET held_class = 'sensitive', held_why = 'Read customers.email' WHERE id = $1`, run)
	const used = `INSERT INTO model_usage (month, use, slot, connection_id, connection_name, location, model, task_id, run_id, session_id, calls, input_tokens, output_tokens, cost_usd, unpriced_tokens, cost_status)
		VALUES (date_trunc('month', now() AT TIME ZONE 'UTC') - $1::interval, 'agent', $2, $3, $4, $5, 'x', $6, $7, $8, 1, 100, 10, $9, $10, $11)`
	session := uuid.NewString()
	r.exec(used, "0", "run", "a", "Qwen", "local", it.ID, run, session, 0.5, 0, "actual")
	r.exec(used, "0", "planning", "b", "Haiku", "external", it.ID, run, session, nil, 110, "unknown")
	r.exec(used, "1 month", "run", "a", "Qwen", "local", it.ID, uuid.NewString(), uuid.NewString(), 9, 0, "actual")

	var a tasksAPI.TaskAnswer
	r.ok(owner, http.StatusOK, "GET", "/api/v1/tasks/"+it.ID, nil, &a)
	require.NotNil(t, a.Month)
	assert.InDelta(t, 0.5, *a.Month.CostUSD, 1e-9)
	assert.Equal(t, []any{int64(2), int64(200), int64(110), "unknown"}, []any{a.Month.Calls, a.Month.InputTokens, a.Month.UnpricedTokens, a.Month.CostStatus})
	assert.Nil(t, a.Month.OverUntil)

	var got tasksAPI.RunAnswer
	r.ok(owner, http.StatusOK, "GET", "/api/v1/task-runs/"+run, nil, &got)
	assert.Equal(t, a.Month.Models, got.Models)
	require.Len(t, got.Models, 2)
	assert.Equal(t, []string{"run", "a", "Qwen", "local", "planning", "b", "Haiku", "external"}, []string{
		got.Models[0].Slot, got.Models[0].ConnectionID, got.Models[0].Name, got.Models[0].Location, got.Models[1].Slot, got.Models[1].ConnectionID, got.Models[1].Name, got.Models[1].Location})
	assert.Nil(t, got.Models[1].CostUSD, "no price is not a cost of zero")
	assert.Equal(t, "sensitive: Read customers.email", string(got.HeldClass)+": "+got.HeldWhy)

	for _, path := range []string{"/tasks/" + it.ID, "/task-runs/" + run} {
		w := r.call(other, "GET", "/api/v1"+path, "")
		require.Equal(t, http.StatusOK, w.Code)
		for _, hidden := range []string{"Haiku", "cost_usd", "month\"", "held_class", "held_why", "customers.email"} {
			assert.NotContains(t, w.Body.String(), hidden, path)
		}
	}
	// Nor does a list, which leaves it out for everybody
	w := r.call(owner, "GET", "/api/v1/tasks/"+it.ID+"/runs", "")
	assert.NotContains(t, w.Body.String(), "customers.email")

	// A run nobody recorded that of may have held anything
	r.exec(`UPDATE task_runs SET held_class = '', held_why = '' WHERE id = $1`, run)
	r.ok(owner, http.StatusOK, "GET", "/api/v1/task-runs/"+run, nil, &got)
	assert.Equal(t, "unknown", string(got.HeldClass))
}

// The form does not show an agent's other models and budget, so what became of them must not stop a person from saving the rest.
func TestAnAgentWhoseOtherModelIsGoneCanStillBeSaved(t *testing.T) {
	r := newRig(t)
	_, alice := r.person("alice", "user")
	it := r.agent(alice, func(in *core.Input) {
		in.PlanningModelConnectionID, in.FallbackModelConnectionID, in.MonthlyBudgetUSD = "m", "m", new(5.0)
	})
	r.exec(`UPDATE tasks SET planning_model_connection_id = 'gone', fallback_model_connection_id = 'gone' WHERE id = $1`, it.ID)
	path := "/api/v1/tasks/" + it.ID
	in := core.Input{Name: it.Name, Prompt: "Other words.", Trigger: it.Trigger, PlanningModelConnectionID: "gone", FallbackModelConnectionID: "gone", MonthlyBudgetUSD: new(5.0)}
	r.ok(alice, http.StatusOK, "PUT", path, in, it)
	assert.Equal(t, []string{"Other words.", "gone", "gone"}, []string{it.Prompt, it.PlanningModelConnectionID, it.FallbackModelConnectionID})

	in.FallbackModelConnectionID = "never there"
	assert.Equal(t, http.StatusBadRequest, r.call(alice, "PUT", path, encode(t, in)).Code, "one it did not name before")
	in.FallbackModelConnectionID, in.ModelConnectionID = "gone", "gone"
	assert.Equal(t, http.StatusBadRequest, r.call(alice, "PUT", path, encode(t, in)).Code, "the form shows the model it runs on")
	assert.Equal(t, http.StatusBadRequest, r.call(alice, "POST", "/api/v1/tasks", encode(t, core.Input{Name: "new", Prompt: "p", Trigger: it.Trigger, FallbackModelConnectionID: "gone"})).Code)
}

func TestAListIsNotAskedForWhatNoTextHolds(t *testing.T) {
	r := newRig(t)
	_, alice := r.person("alice", "user")
	for _, param := range []string{"model", "search"} {
		for _, odd := range []string{"\x00", "\xff\xfe"} {
			w := r.call(alice, "GET", "/api/v1/tasks?"+param+"="+url.QueryEscape(odd), "")
			assert.Equal(t, http.StatusBadRequest, w.Code, "%s=%q: %s", param, odd, w.Body)
		}
	}
}
