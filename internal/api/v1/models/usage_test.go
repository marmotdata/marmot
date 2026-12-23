package models

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/tasks"
)

const models = "/api/v1/models"

func (f fixture) want(t *testing.T, status int, as, method, path, query, body string, out any) string {
	t.Helper()
	rec := f.call(t, as, method, models+path, models+path+query, body)
	require.Equal(t, status, rec.Code, "%s %s: %s", method, path, rec.Body)
	if out != nil {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), out))
	}
	return rec.Body.String()
}

func (f fixture) connect(t *testing.T, extra map[string]any) modelconn.Connection {
	t.Helper()
	var c modelconn.Connection
	f.want(t, http.StatusCreated, f.admin, "POST", "", "", inputJSON(t, "http://localhost:11434/v1", extra), &c)
	return c
}

func (f fixture) id(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var id string
	require.NoError(t, f.db.QueryRow(t.Context(), sql, args...).Scan(&id))
	return id
}

// withAgents makes an agent of each user that names a model, and returns their ids.
func (f fixture) withAgents(t *testing.T, model string) (admins, users string) {
	t.Helper()
	f.h.WithAgents(tasks.NewService(tasks.Config{}, tasks.Deps{DB: f.db, Access: tasks.NewFlatAccess(f.users, nil, nil)}))
	make := func(owner string) string {
		return f.id(t, `INSERT INTO tasks (name, description, prompt, trigger_type, run_as_type, run_as_id, run_as_name, owner_user_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, model_connection_id)
			SELECT 'Agent of ' || name, '', 'x', 'manual', 'user', id::text, name, id, 1, 1, 1, 1, 1, $2 FROM users WHERE name = $1 RETURNING id::text`, owner, model)
	}
	return make("alex"), make("sam")
}

func TestWhereSensitiveDataMayGo(t *testing.T) {
	f := newFixture(t)
	assert.JSONEq(t, `{"allowed":"local_private","untraced":"sensitive","continue_on":"","chosen":false}`, f.want(t, http.StatusOK, f.user, "GET", "/sensitive-data", "", "", nil))
	c := f.connect(t, nil)

	put := func(status int, body string) string {
		t.Helper()
		return f.want(t, status, f.admin, "PUT", "/sensitive-data", "", body, nil)
	}
	assert.Contains(t, put(http.StatusBadRequest, `{"allowed":"nowhere"}`), `"allowed"`)
	assert.Contains(t, put(http.StatusBadRequest, `{"continue_on":"`+c.ID+`"}`), `"continue_on"`, "nobody said that it runs on their own hardware")
	put(http.StatusBadRequest, `[`)
	assert.JSONEq(t, `{"allowed":"any","untraced":"allowed","continue_on":"`+c.ID+`","chosen":true}`, put(http.StatusOK, `{"allowed":"any","untraced":"allowed","continue_on":"`+c.ID+`"}`))
	f.want(t, http.StatusForbidden, f.user, "PUT", "/sensitive-data", "", `{"allowed":"any"}`, nil)
	assert.JSONEq(t, `{"allowed":"local_private","untraced":"sensitive","continue_on":"","chosen":true}`, put(http.StatusOK, `{}`), "what is left out goes back to its default")
}

func TestALocationIsSuggestedFromTheTextAlone(t *testing.T) {
	f := newFixture(t)
	assert.JSONEq(t, `{"location_suggested":"local","location_reason":"the address is this machine","location_reason_code":"this_machine"}`,
		f.want(t, http.StatusOK, f.admin, "POST", "/suggest-location", "", `{"base_url":"http://127.0.0.1:1/v1","model":"qwen3"}`, nil))
	assert.Contains(t, f.want(t, http.StatusOK, f.admin, "POST", "/suggest-location", "", `{}`, nil), `"no_base_url"`)
	f.want(t, http.StatusBadRequest, f.admin, "POST", "/suggest-location", "", `[`, nil)
	f.want(t, http.StatusForbidden, f.user, "POST", "/suggest-location", "", `{}`, nil)
}

func TestAConnectionSaysHowManyAgentsNameIt(t *testing.T) {
	f := newFixture(t)
	c := f.connect(t, nil)
	assert.Zero(t, c.AgentCount)
	f.connect(t, map[string]any{"name": "Spare"})
	f.withAgents(t, c.ID)
	var list ListModelsResponse
	f.want(t, http.StatusOK, f.user, "GET", "", "", "", &list)
	got := map[string]int{}
	for _, m := range list.Models {
		got[m.Name] = m.AgentCount
	}
	assert.Equal(t, map[string]int{"Local": 2, "Spare": 0}, got)
	for method, body := range map[string]string{"GET": "", "PUT": inputJSON(t, "http://localhost:11434/v1", nil)} {
		rec := f.call(t, f.admin, method, models+"/{id}", models+"/"+c.ID, body)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"agent_count":2`, method)
	}
}

// A client that knows nothing of the planning model must not take it away.
func TestThePlanningDefaultStaysWhenLeftOut(t *testing.T) {
	f := newFixture(t)
	c := f.connect(t, nil)
	put := func(body string) (d modelconn.DefaultsState) {
		t.Helper()
		f.want(t, http.StatusOK, f.admin, "PUT", "/defaults", "", body, &d)
		return d
	}
	assert.Equal(t, c.ID, put(`{"chat_model_id":"","tasks_model_id":"","planning_model_id":"`+c.ID+`"}`).PlanningModelID)
	d := put(`{"chat_model_id":"` + c.ID + `","tasks_model_id":""}`)
	assert.Equal(t, []string{c.ID, c.ID}, []string{d.ChatModelID, d.PlanningModelID})
	assert.Empty(t, put(`{"chat_model_id":"","tasks_model_id":"","planning_model_id":""}`).PlanningModelID)
}

func TestAMonthsUsage(t *testing.T) {
	f := newFixture(t)
	c := f.connect(t, map[string]any{"location": "local"})
	admins, users := f.withAgents(t, c.ID)
	gone := "00000000-0000-4000-8000-000000000001"
	used := func(month, use, slot, connection, name, task string, in, out int, cost any, unpriced int, status string) {
		t.Helper()
		var agent any
		if task != "" {
			agent = task
		}
		_, err := f.db.Exec(t.Context(), `INSERT INTO model_usage (month, use, slot, connection_id, connection_name, location, model, task_id, session_id, calls, input_tokens, output_tokens, cache_read_tokens, cost_usd, unpriced_tokens, cost_status)
			VALUES ($1::date, $2, $3, $4, $5, 'external', 'm', $6, uuid_generate_v4(), 1, $7, $8, 1, $9, $10, $11)`, month, use, slot, connection, name, agent, in, out, cost, unpriced, status)
		require.NoError(t, err)
	}
	used("2026-11-01", "agent", "run", c.ID, "Old name", admins, 100, 10, 1.0, 0, "actual")
	used("2026-11-01", "agent", "planning", c.ID, "Old name", users, 200, 20, 0.5, 0, "estimated")
	used("2026-11-01", "agent", "run", "removed", "Removed", gone, 1000, 100, nil, 1100, "unknown")
	used("2026-11-01", "chat", "run", c.ID, "Old name", "", 40, 4, 0.25, 0, "actual")
	used("2026-11-01", "test", "run", "", "Typed", "", 5, 1, 0.0, 0, "actual")
	used("2026-10-01", "chat", "run", c.ID, "Old name", "", 7, 7, 7.0, 0, "actual")

	var got UsageResponse
	f.want(t, http.StatusOK, f.admin, "GET", "/usage", "?month=2026-11", "", &got)
	usd := func(v float64) *float64 { return &v }
	assert.Equal(t, "2026-11", got.Month)
	assert.Equal(t, modelusage.Total{Calls: 5, InputTokens: 1345, OutputTokens: 135, CacheReadTokens: 5, CostUSD: usd(1.75), UnpricedTokens: 1100, CostStatus: "unknown"}, got.Total)
	assert.Equal(t, []ConnectionUsage{
		{c.ID, "Local", "local", true, modelusage.Total{Calls: 3, InputTokens: 340, OutputTokens: 34, CacheReadTokens: 3, CostUSD: usd(1.75), CostStatus: "estimated"}},
		{"removed", "Removed", "external", false, modelusage.Total{Calls: 1, InputTokens: 1000, OutputTokens: 100, CacheReadTokens: 1, UnpricedTokens: 1100, CostStatus: "unknown"}},
		{"", "", "", false, modelusage.Total{Calls: 1, InputTokens: 5, OutputTokens: 1, CacheReadTokens: 1, CostUSD: usd(0), CostStatus: "actual"}},
	}, got.Connections)
	require.Len(t, got.Uses, 3)
	assert.Equal(t, UseUsage{"agent", modelusage.Total{Calls: 3, InputTokens: 1300, OutputTokens: 130, CacheReadTokens: 3, CostUSD: usd(1.5), UnpricedTokens: 1100, CostStatus: "unknown"}}, got.Uses[0])
	require.Len(t, got.Agents, 2)
	assert.Equal(t, []string{admins, "Agent of alex", users, "Agent of sam"}, []string{got.Agents[0].TaskID, got.Agents[0].Name, got.Agents[1].TaskID, got.Agents[1].Name})
	require.NotNil(t, got.OtherAgents)
	assert.EqualValues(t, 1000, got.OtherAgents.InputTokens)
	assert.Nil(t, got.OtherAgents.CostUSD, "a cost nobody knows is not zero")

	// Sam reads what his own agent used, and the others only added up
	got = UsageResponse{}
	body := f.want(t, http.StatusOK, f.user, "GET", "/usage", "?month=2026-11", "", &got)
	require.Len(t, got.Agents, 1)
	assert.Equal(t, users, got.Agents[0].TaskID)
	assert.EqualValues(t, 1100, got.OtherAgents.InputTokens)
	assert.InDelta(t, 1.0, *got.OtherAgents.CostUSD, 1e-9)
	assert.Equal(t, "unknown", got.OtherAgents.CostStatus)
	assert.NotContains(t, body, "alex")
	assert.NotContains(t, body, admins)

	assert.JSONEq(t, `{"month":"2020-01","total":{"calls":0,"input_tokens":0,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"unpriced_tokens":0},"connections":[],"uses":[],"agents":[]}`,
		f.want(t, http.StatusOK, f.user, "GET", "/usage", "?month=2020-01", "", nil))
	f.want(t, http.StatusOK, f.user, "GET", "/usage", "", "", nil)
	for _, m := range []string{"2026", "2026-13", "11-2026", "2026-11-01"} {
		f.want(t, http.StatusBadRequest, f.user, "GET", "/usage", "?month="+m, "", nil)
	}
	f.h.agents = nil
	got = UsageResponse{}
	f.want(t, http.StatusOK, f.admin, "GET", "/usage", "?month=2026-11", "", &got)
	assert.Empty(t, got.Agents, "agents are switched off")
	assert.EqualValues(t, 3, got.OtherAgents.Calls)
}
