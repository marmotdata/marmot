package tasks_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/pkg/config"
)

var (
	errNoModel   = modelconn.ErrNoModel
	errNoDefault = modelconn.ErrNoDefault
)

func TestDraftingAnAgent(t *testing.T) {
	r := newRig(t)
	_, owner := r.person("alice", "user")
	_, other := r.person("bob", "user")
	says := core.DraftInput{Description: "Every weekday at nine, tell me how many orders came in."}
	proposal := toolCall("propose_task", map[string]any{
		"name": "Orders each morning", "summary": "Counts yesterday's orders every weekday morning.", "steps": []string{"Count yesterday's orders"},
		"instructions": "Count the orders that came in yesterday and say how many there were.",
		"when":         map[string]any{"type": "schedule", "cron": "0 9 * * 1-5", "summary": "Every weekday at 09:00"},
		"tools":        []map[string]any{{"source": cluster, "action": "workload_status", "reason": "To see whether the shop was up"}},
	})

	r.model.set(errNoModel, nil)
	r.refused(owner, http.StatusConflict, "no_model", "POST", "/api/v1/tasks/draft", says)
	r.model.set(errNoDefault, nil)
	r.refused(owner, http.StatusConflict, "no_default", "POST", "/api/v1/tasks/draft", says)
	var can tasksAPI.CapabilitiesAnswer
	r.ok(owner, http.StatusOK, "GET", "/api/v1/tasks/capabilities", nil, &can)
	assert.Equal(t, "no_default", can.Can.Draft.Code)
	assert.True(t, can.Can.Create.Allowed, "one can be written by hand")
	assert.Equal(t, "admin_only", can.Can.ManageAlertSources.Code)

	r.model.set(nil, nil, proposal)
	key := "sk-ant-api03-" + strings.Repeat("aB3dE6gH9", 10)
	e := r.refused(owner, http.StatusBadRequest, "secret_refused", "POST", "/api/v1/tasks/draft", core.DraftInput{Description: "Count orders with the key " + key})
	require.Len(t, e.Fields, 1)
	assert.Equal(t, "description", e.Fields[0].Field)
	assert.NotContains(t, e.Error, key)
	assert.Equal(t, "0", r.id(`SELECT count(*)::text FROM task_drafts`))

	// The assistant may draft. Only its person saves.
	var d, again core.Draft
	r.ok(owner.viaAssistant(), http.StatusOK, "POST", "/api/v1/tasks/draft", says, &d)
	assert.Equal(t, "Orders each morning", d.Name)
	require.Len(t, d.Reads, 1)
	r.ok(owner, http.StatusOK, "GET", "/api/v1/task-drafts/"+d.ID, nil, &again)
	assert.Equal(t, d.Prompt, again.Prompt)

	in := core.Input{Name: d.Name, Prompt: d.Prompt, Trigger: d.Trigger, DraftID: d.ID, Actions: []core.ActionBinding{d.Reads[0].Binding}}
	r.refused(owner.viaAssistant(), http.StatusForbidden, "assistant_not_allowed", "POST", "/api/v1/tasks", in)
	stolen := in
	stolen.Name = "Bob's own"
	r.ok(other, http.StatusCreated, "POST", "/api/v1/tasks", stolen, nil)
	r.ok(owner, http.StatusOK, "GET", "/api/v1/task-drafts/"+d.ID, nil, nil)
	var saved tasksAPI.TaskAnswer
	r.ok(owner, http.StatusCreated, "POST", "/api/v1/tasks", in, &saved)
	assert.True(t, saved.Enabled)
	assert.Equal(t, cluster, saved.Actions[0].Source)
	r.refused(owner, http.StatusNotFound, "not_found", "GET", "/api/v1/task-drafts/"+d.ID, nil)

	r.model.set(nil, nil, proposal)
	r.ok(owner, http.StatusOK, "POST", "/api/v1/tasks/draft", says, &d)
	r.ok(owner, http.StatusOK, "POST", "/api/v1/task-drafts/"+d.ID+"/take", nil, &again)
	assert.Equal(t, d.ID, again.ID)
	r.refused(owner, http.StatusNotFound, "not_found", "POST", "/api/v1/task-drafts/"+d.ID+"/take", nil)

	// What a provider says can hold its address and the request, so it stays in the log.
	busy := &llm.RateLimitError{RetryAfter: 7 * time.Second, Err: errors.New("https://models.internal/v1 said no")}
	r.model.set(nil, busy)
	w := r.call(owner, "POST", "/api/v1/tasks/draft", encode(t, says))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "7", w.Header().Get("Retry-After"))
	assert.NotContains(t, w.Body.String(), "models.internal")
	r.model.set(nil, errors.New("https://models.internal/v1 broke"))
	unreached := r.refused(owner, http.StatusBadGateway, "model_failed", "POST", "/api/v1/tasks/draft", says).Error
	assert.NotContains(t, unreached, "models.internal")
	assert.Contains(t, unreached, "Ask an administrator to check the model in Settings.")
	for range 10 {
		if w = r.call(owner, "POST", "/api/v1/tasks/draft", encode(t, says)); w.Code == http.StatusTooManyRequests {
			break
		}
	}
	assert.Contains(t, w.Body.String(), `"code":"rate_limited"`)
	assert.Equal(t, "60", w.Header().Get("Retry-After"))
}

func TestSavingAnAgentThatIsWrong(t *testing.T) {
	r := newRig(t)
	_, owner := r.person("alice", "user")
	ada, admin := r.person("ada", "admin")
	good := core.Input{Name: "Orders", Prompt: "Count them.", Trigger: core.Trigger{Type: core.TriggerManual}}
	r.ok(owner, http.StatusCreated, "POST", "/api/v1/tasks", good, nil)
	r.refused(owner, http.StatusConflict, "name_taken", "POST", "/api/v1/tasks", good)
	with := func(change func(*core.Input)) core.Input {
		in := good
		in.Name = uuid.NewString()
		change(&in)
		return in
	}

	for want, in := range map[string]core.Input{
		"trigger.cron": with(func(in *core.Input) { in.Trigger = core.Trigger{Type: core.TriggerSchedule, Cron: "often"} }),
		"actions[0]": with(func(in *core.Input) {
			in.Actions = []core.ActionBinding{{Source: cluster, Action: "drop_everything"}}
		}),
		"sources[0]":          with(func(in *core.Input) { in.Sources = []string{"warehouse"} }),
		"model_connection_id": with(func(in *core.Input) { in.ModelConnectionID = uuid.NewString() }),
	} {
		e := r.refused(owner, http.StatusBadRequest, "invalid", "POST", "/api/v1/tasks", in)
		if assert.Len(t, e.Fields, 1, want) {
			assert.True(t, strings.HasPrefix(e.Fields[0].Field, want), "%s: %s", want, e.Fields[0].Field)
		}
	}
	e := r.refused(owner, http.StatusBadRequest, "secret_refused", "POST", "/api/v1/tasks", with(func(in *core.Input) {
		in.Prompt = "Log in with password=hunter2-" + strings.Repeat("aB3dE6gH9", 5) + " ghp_" + strings.Repeat("a1B2", 9)
	}))
	assert.Equal(t, "prompt", e.Fields[0].Field)

	assert.Contains(t, r.refused(owner, http.StatusBadRequest, "invalid", "POST", "/api/v1/tasks", `{"promt":"x"}`).Error, "promt")
	r.refused(owner, http.StatusBadRequest, "invalid", "POST", "/api/v1/tasks", `{"prompt":"x"} {}`)
	r.refused(owner, http.StatusRequestEntityTooLarge, "too_large", "POST", "/api/v1/tasks", `{"prompt":"`+strings.Repeat("x", 300<<10)+`"}`)
	r.refused(owner, http.StatusBadRequest, "invalid", "GET", "/api/v1/tasks?mine=perhaps", nil)
	r.refused(owner, http.StatusBadRequest, "invalid", "GET", "/api/v1/tasks?state=odd", nil)

	// Someone who may not use an account does not learn whether it is there.
	sa, _ := r.serviceAccount("theirs", "user", ada)
	system := r.id(`INSERT INTO service_accounts (name, is_system) VALUES ('its own', true) RETURNING id::text`)
	var texts []string
	for _, id := range []string{sa.ID, uuid.NewString(), "x", system} {
		texts = append(texts, r.refused(owner, http.StatusForbidden, "service_account_refused", "POST", "/api/v1/tasks", with(func(in *core.Input) { in.RunAsServiceAccountID = id })).Error)
	}
	assert.Equal(t, []string{texts[0], texts[0], texts[0]}, texts[1:])
	var as tasksAPI.TaskAnswer
	r.ok(admin, http.StatusCreated, "POST", "/api/v1/tasks", with(func(in *core.Input) { in.RunAsServiceAccountID = sa.ID }), &as)
	assert.Equal(t, sa.ID, as.RunAs.ID)
	assert.True(t, as.Can.Run.Allowed)
}

func TestAutomationKeepsItsOwnAgents(t *testing.T) {
	r := newRig(t)
	alice, owner := r.person("alice", "user")
	sa, account := r.serviceAccount("deploys", "user", alice)
	it := r.agent(account, nil)
	assert.Equal(t, core.TaskOwner{Type: "service_account", ID: sa.ID, Name: "deploys"}, *it.Owner)
	r.ok(account, http.StatusAccepted, "POST", "/api/v1/tasks/"+it.ID+"/runs", nil, nil)
	r.refused(owner, http.StatusForbidden, "not_owner", "DELETE", "/api/v1/tasks/"+it.ID, nil)
	r.ok(account, http.StatusNoContent, "DELETE", "/api/v1/tasks/"+it.ID, nil, nil)
	r.ok(r.apiKey(alice), http.StatusCreated, "POST", "/api/v1/tasks", core.Input{Prompt: "Count them.", Trigger: core.Trigger{Type: core.TriggerManual}}, nil)
}

func TestListsArePaged(t *testing.T) {
	r := newRig(t)
	_, owner := r.person("alice", "user")
	_, other := r.person("bob", "user")
	for i := range 3 {
		it := r.agent(owner, func(in *core.Input) { in.Name = "agent " + strconv.Itoa(i) })
		r.finished(it.Task)
	}
	r.agent(other, nil)
	var agents tasksAPI.TaskList
	r.ok(owner, http.StatusOK, "GET", "/api/v1/tasks?limit=2&offset=1&mine=true", nil, &agents)
	assert.Equal(t, []int{2, 3, 2, 1}, []int{len(agents.Tasks), agents.Total, agents.Limit, agents.Offset})
	assert.Equal(t, "agent 1", agents.Tasks[0].Name)
	assert.True(t, agents.Tasks[0].Can.Change.Allowed)
	r.ok(owner, http.StatusOK, "GET", "/api/v1/tasks?limit=1000", nil, &agents)
	assert.Equal(t, []int{4, 100}, []int{agents.Total, agents.Limit})
	var found tasksAPI.RunList
	r.ok(other, http.StatusOK, "GET", "/api/v1/task-runs?limit=2", nil, &found)
	assert.Equal(t, []int{2, 3, 2}, []int{len(found.Runs), found.Total, found.Limit})
	assert.Equal(t, "not_reader", found.Runs[0].Can.ReadResult.Code)
	r.ok(other, http.StatusOK, "GET", "/api/v1/task-runs?mine=true", nil, &found)
	assert.NotNil(t, found.Runs)
	assert.Zero(t, found.Total)
}

func TestTheChangesOfAnAgent(t *testing.T) {
	r := newRig(t)
	alice, owner := r.person("alice", "user")
	_, other := r.person("bob", "user")
	_, admin := r.person("ada", "admin")
	scale := func(in *core.Input) {
		in.Actions = []core.ActionBinding{{Source: cluster, Action: "scale"}, {Source: cluster, Action: "workload_status"}}
	}
	it, another := r.agent(owner, scale), r.agent(owner, scale)
	p := r.asks(it.Task, auth.NewUserPrincipal(alice))
	others := r.asks(another.Task, auth.NewUserPrincipal(alice)).ID
	path := "/api/v1/task-proposals?counts=true&task_id=" + it.ID

	var got tasksAPI.ChangeList
	r.ok(owner, http.StatusOK, "GET", path, nil, &got)
	require.Len(t, got.Proposals, 1, "only that agent's")
	assert.Equal(t, p.ID, got.Proposals[0].ID)
	assert.Nil(t, got.Proposals[0].PlanReceipt)
	assert.Equal(t, "Scale", got.Proposals[0].ToolTitle)
	assert.False(t, got.Proposals[0].Can.Approve.Allowed, "owning the agent gives no say in what it changes")
	assert.NotEmpty(t, got.Proposals[0].Can.Approve.Reason)
	assert.False(t, got.Proposals[0].CanApprove)
	assert.Equal(t, map[string]int{"pending": 1}, got.Counts)
	r.ok(owner, http.StatusOK, "GET", path+"&status=succeeded", nil, &got)
	assert.Empty(t, got.Proposals)
	assert.Equal(t, map[string]int{"pending": 1}, got.Counts, "the counts are of every status")
	r.ok(owner, http.StatusOK, "GET", path+"&run_id="+p.RunID, nil, &got)
	assert.Equal(t, 1, got.Total)
	r.ok(owner, http.StatusOK, "GET", path+"&run_id="+uuid.NewString(), nil, &got)
	assert.Zero(t, got.Total, "another run asked for nothing")
	r.ok(other, http.StatusOK, "GET", path, nil, &got)
	assert.Zero(t, got.Total, "someone who neither owns the agent nor may approve sees none")
	assert.Empty(t, got.Counts)
	r.ok(admin, http.StatusOK, "GET", path, nil, &got)
	assert.Equal(t, 1, got.Total)
	assert.True(t, got.Proposals[0].Can.Approve.Allowed)
	assert.True(t, got.Proposals[0].CanApprove)
	assert.True(t, got.Proposals[0].Can.Reject.Allowed)
	raw := r.call(admin, "GET", path, "").Body.String()
	for _, field := range []string{`"can":{"approve"`, `"cancelled":false`} {
		assert.Contains(t, raw, field, "as /api/v1/actions says it")
	}
	r.refused(owner, http.StatusBadRequest, "invalid", "GET", "/api/v1/task-proposals", nil)
	r.refused(owner, http.StatusBadRequest, "invalid", "GET", path+"&status=odd", nil)

	var o core.Overview
	r.ok(admin, http.StatusOK, "GET", "/api/v1/tasks/overview", nil, &o)
	require.Len(t, o.Waiting, 2)
	assert.Equal(t, "Scale", o.Waiting[0].ToolTitle)
	r.ok(owner, http.StatusOK, "GET", "/api/v1/tasks/overview", nil, &o)
	assert.Empty(t, o.Waiting, "owning the agent gives no say in what it changes")

	// Bob asks to undo what the agent changed as a service account.
	r.exec(`UPDATE task_action_proposals SET undo_of = $2, undo_asked_by = (SELECT id::text FROM users WHERE username = 'bob'), run_as_type = 'service_account', run_as_name = 'reporter' WHERE id = $1`, p.ID, others)
	r.ok(admin, http.StatusOK, "GET", path, nil, &got)
	assert.Equal(t, []string{others, "Bob"}, []string{got.Proposals[0].UndoOf, got.Proposals[0].UndoAskedBy})
	r.ok(admin, http.StatusOK, "GET", "/api/v1/tasks/overview", nil, &o)
	for _, w := range o.Waiting {
		if w.ID == p.ID {
			assert.Equal(t, []string{others, "Bob"}, []string{w.UndoOf, w.UndoAskedBy})
		} else {
			assert.Empty(t, w.UndoOf+w.UndoAskedBy)
		}
	}

	r.refused(owner, http.StatusNotFound, "source_not_served", "GET", "/api/v1/task-actions/sources/nowhere", nil)
}

func TestTheWebhook(t *testing.T) {
	r := newRig(t)
	_, owner := r.person("alice", "user")
	_, admin := r.person("ada", "admin")
	var src core.AlertSourceSecret
	w := r.call(admin, "POST", "/api/v1/task-alert-sources", `{"name":"loads","provider":"generic"}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &src))
	list := r.call(admin, "GET", "/api/v1/task-alert-sources", "").Body.String()
	assert.Contains(t, list, src.URL)
	assert.NotContains(t, list, src.Secret)
	r.agent(owner, func(in *core.Input) {
		in.Trigger = core.Trigger{Type: core.TriggerEvent, On: &core.EventTrigger{SourceKind: core.SourceAlert, Plugin: core.ProviderGeneric, Events: []string{core.EventWebhookReceived}, Sources: []string{"loads"}}}
	})

	at := time.Now()
	send := func(url, secret, body string) *httptest.ResponseRecorder {
		// A second apart, since the same signed request counts once
		at = at.Add(time.Second)
		stamp := strconv.FormatInt(at.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		fmt.Fprintf(mac, "%s.%s", stamp, body)
		req := httptest.NewRequest("POST", url, strings.NewReader(body))
		req.Header.Set("X-Marmot-Timestamp", stamp)
		req.Header.Set("X-Marmot-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		out := httptest.NewRecorder()
		r.mux.ServeHTTP(out, req)
		return out
	}
	w = send(src.URL, src.Secret, `{"title":"Nightly load failed"}`)
	assert.Equal(t, http.StatusAccepted, w.Code, w.Body)
	assert.JSONEq(t, `{"accepted":1}`, w.Body.String())
	at = at.Add(-time.Second)
	assert.Contains(t, send(src.URL, src.Secret, `{"title":"Nightly load failed"}`).Body.String(), `"code":"replayed"`)
	assert.Contains(t, send(src.URL, src.Secret, "\xff").Body.String(), `"code":"invalid"`)

	// One that could not be recorded may be sent again exactly as it is.
	exec := func(sql string) {
		_, err := r.db.Exec(t.Context(), sql)
		require.NoError(t, err)
	}
	exec(`ALTER TABLE task_trigger_events RENAME TO away`)
	w = send(src.URL, src.Secret, `{"title":"Weekly load failed"}`)
	exec(`ALTER TABLE away RENAME TO task_trigger_events`)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "60", w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), `"code":"unavailable"`)
	assert.NotContains(t, w.Body.String(), "task_trigger_events")
	at = at.Add(-time.Second)
	assert.JSONEq(t, `{"accepted":1}`, send(src.URL, src.Secret, `{"title":"Weekly load failed"}`).Body.String())

	// Nobody learns which URLs exist, or that this instance has no agents.
	shape := func(w *httptest.ResponseRecorder) string {
		return fmt.Sprint(w.Code, w.Header().Get("Retry-After"), regexp.MustCompile(`"request_id":"[^"]*"`).ReplaceAllString(w.Body.String(), ""))
	}
	wrong := shape(send(src.URL, "not the secret", "x"))
	assert.Contains(t, wrong, `"code":"unauthorised"`)
	base := "https://marmot.example.com/api/v1/hooks/tasks/"
	assert.Equal(t, wrong, shape(send(base+strings.Repeat("a", 43), src.Secret, "x")), "a URL that does not exist")
	assert.Equal(t, wrong, shape(send(base+"short", src.Secret, "x")))
	assert.Equal(t, wrong, shape(r.call(caller{}, "POST", src.URL, "x")), "no signature")
	assert.Equal(t, wrong, shape(r.call(admin, "POST", src.URL, "x")), "a sign-in counts for nothing")
	off := r.routes(tasksAPI.NewHandler(nil, nil, nil, r.users, r.auth, &config.Config{}))
	assert.Equal(t, wrong, shape(r.callOn(off, caller{}, "POST", src.URL, "x")))

	big := httptest.NewRequest("POST", src.URL, io.LimitReader(endless{}, core.MaxWebhookBody+1))
	big.ContentLength = -1
	w = httptest.NewRecorder()
	r.mux.ServeHTTP(w, big)
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Contains(t, w.Body.String(), `"code":"too_large"`)

	for _, url := range []string{src.URL, base + strings.Repeat("b", 43)} {
		for range 30 {
			if w = send(url, "wrong", "x"); w.Code == http.StatusTooManyRequests {
				break
			}
		}
		assert.Equal(t, http.StatusTooManyRequests, w.Code, "one that exists and one that does not are limited alike")
		assert.Equal(t, "60", w.Header().Get("Retry-After"))
	}

	// Rotating stops the old URL at once. This one has not been limited yet.
	var first, second core.AlertSourceSecret
	r.ok(admin, http.StatusCreated, "POST", "/api/v1/task-alert-sources", core.AlertSourceInput{Name: "deploys", Provider: core.ProviderGeneric}, &first)
	assert.Equal(t, http.StatusAccepted, send(first.URL, first.Secret, "y").Code)
	r.ok(admin, http.StatusOK, "POST", "/api/v1/task-alert-sources/"+first.ID+"/rotate", nil, &second)
	assert.Equal(t, http.StatusUnauthorized, send(first.URL, first.Secret, "z").Code)
	assert.Equal(t, http.StatusAccepted, send(second.URL, second.Secret, "z").Code)
}

type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func TestAnInstanceWithoutAgentsSaysSo(t *testing.T) {
	r := newRig(t)
	_, admin := r.person("ada", "admin")
	off := r.routes(tasksAPI.NewHandler(nil, nil, nil, r.users, r.auth, &config.Config{}))
	w := r.callOn(off, admin, "GET", "/api/v1/tasks/capabilities", "")
	var can tasksAPI.CapabilitiesAnswer
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &can))
	assert.Equal(t, []any{200, false, "disabled", "disabled"}, []any{w.Code, can.Enabled, can.Reason, can.Can.Create.Code})
	w = r.callOn(off, admin, "GET", "/api/v1/tasks", "")
	assert.Equal(t, http.StatusNotImplemented, w.Code)
	assert.Contains(t, w.Body.String(), `"code":"disabled"`)
	assert.Equal(t, http.StatusUnauthorized, r.callOn(off, caller{}, "GET", "/api/v1/tasks", "").Code)
}

func TestAnAgentSavedHereRunsAndAnswers(t *testing.T) {
	r := newRig(t)
	_, admin := r.person("ada", "admin")
	r.model.set(nil, nil,
		toolCall("run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(*) AS orders FROM orders"}),
		toolCall("submit_result", map[string]any{"outcome": "completed", "summary": "There were {{f1}} orders yesterday.", "figures": []map[string]any{{"id": "f1", "label": "Orders", "query": "q1", "row": 1, "column": "orders"}}}))
	r.agents.Start(r.ctx)
	t.Cleanup(r.agents.Stop)
	it := r.agent(admin, func(in *core.Input) { in.Sources = []string{"warehouse"} })
	var run, again tasksAPI.RunAnswer
	r.ok(admin, http.StatusAccepted, "POST", "/api/v1/tasks/"+it.ID+"/runs", nil, &run)
	assert.True(t, run.Can.Cancel.Allowed)
	require.Eventually(t, func() bool {
		r.ok(admin, http.StatusOK, "GET", "/api/v1/task-runs/"+run.ID, nil, &again)
		return again.FinishedAt != nil
	}, 30*time.Second, 50*time.Millisecond)
	require.NotNil(t, again.Result, again.Error)
	assert.Equal(t, "There were 1284 orders yesterday.", again.Result.Summary)
	r.ok(admin, http.StatusOK, "GET", "/api/v1/tasks/"+it.ID, nil, it)
	assert.Equal(t, run.ID, it.LatestResult.ID)
}
