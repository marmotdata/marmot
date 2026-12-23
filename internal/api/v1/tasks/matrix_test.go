package tasks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"

	core "github.com/marmotdata/marmot/internal/core/tasks"
)

// Every route with a sign-in, asked by everyone there is, about an agent that belongs to alice. A cell is the status and, after a space, the code. A 403 without one is a missing permission.
func TestWhoMayDoWhat(t *testing.T) {
	r := newRig(t)
	alice, owner := r.person("alice", "user")
	_, other := r.person("bob", "user")
	_, admin := r.person("ada", "admin")
	_, viewer := r.person("vera", r.role("viewer", "tasks:view"))
	_, reader := r.person("rita", r.role("reader", "tasks:view", "tasks:read", "tool:use"))
	_, account := r.serviceAccount("deploys", r.role("automation", "tasks:view", "tasks:manage", "tool:use", "assets:view"), alice)
	people := []struct {
		name string
		caller
	}{{"owner", owner}, {"other", other}, {"admin", admin}, {"account", account}, {"reader", reader}, {"viewer", viewer}, {"nobody", caller{}}, {"assistant", owner.viaAssistant()}}

	const (
		mine   = "403 not_owner"
		none   = "401"
		perm   = "403"
		runAs  = "403 not_run_as"
		gone   = "404 not_found"
		hand   = "403 assistant_not_allowed"
		admins = "403 admin_only"
	)
	agent := `{"name":"%s","prompt":"How many orders came in yesterday?","trigger":{"type":"manual"}}`
	source := func() string {
		return r.id(`INSERT INTO task_alert_sources (name, provider, endpoint_id, secret_sha256) VALUES ($1, 'alertmanager', $1, '\x00') RETURNING id::text`, uuid.NewString())
	}
	all := func(s string) [8]string { return [8]string{s, s, s, s, s, s, none, s} }
	draft := func() string {
		id := uuid.NewString()
		r.exec(`INSERT INTO task_drafts (id, user_id, input, expires_at) VALUES ($1, $2, $3, now() + interval '1 day')`, id, alice.ID, `{"id":"`+id+`","prompt":"x","trigger":{"type":"manual"}}`)
		return id
	}
	// Each cell has an agent of its own with a run that waits, one that found something and an event that is held: the first %s is it, its waiting run, its finished run, a draft of alice's or an alert source.
	for _, route := range []struct {
		method, path, body string
		about              string
		//        owner, other, admin, account, reader, viewer, nobody, assistant
		want [8]string
	}{
		{"GET", "/tasks/capabilities", "", "", all("200")},
		{"GET", "/tasks/overview", "", "", all("200")},
		{"GET", "/tasks", "", "", all("200")},
		{"GET", "/tasks/%s", "", "agent", all("200")},
		{"GET", "/tasks/%s/runs", "", "agent", all("200")},
		{"GET", "/task-runs", "", "", all("200")},
		{"GET", "/task-runs/%s", "", "finished", all("200")},
		{"GET", "/task-event-sources", "", "", all("200")},
		{"GET", "/task-proposals?task_id=%s", "", "agent", [8]string{"200", "200", "200", "200", "200", perm, none, "200"}},
		{"GET", "/task-actions/sources/prod", "", "", [8]string{"200", "200", "200", "200", perm, perm, none, "200"}},

		{"POST", "/tasks", agent, "", [8]string{"201", "201", "201", "201", perm, perm, none, hand}},
		{"PUT", "/tasks/%s", agent, "agent", [8]string{"200", mine, "200", mine, perm, perm, none, hand}},
		{"DELETE", "/tasks/%s", "", "agent", [8]string{"204", mine, "204", mine, perm, perm, none, hand}},
		{"POST", "/tasks/%s/rename", `{"name":"%s"}`, "agent", [8]string{"200", mine, "200", mine, perm, perm, none, hand}},
		{"POST", "/tasks/%s/pause", "", "agent", [8]string{"200", mine, "200", mine, perm, perm, none, "200"}},
		{"POST", "/tasks/%s/resume", "", "agent", [8]string{"200", mine, runAs, mine, perm, perm, none, hand}},
		{"POST", "/tasks/%s/actions/pause", "", "agent", [8]string{"200", mine, "200", mine, perm, perm, none, "200"}},
		{"POST", "/tasks/%s/actions/resume", "", "agent", [8]string{"200", mine, "200", mine, perm, perm, none, hand}},
		{"POST", "/tasks/%s/held-events/run", "", "agent", [8]string{"202", mine, runAs, mine, perm, perm, none, hand}},
		{"POST", "/tasks/%s/held-events/discard", "", "agent", [8]string{"200", mine, "200", mine, perm, perm, none, hand}},
		{"POST", "/tasks/%s/runs", "", "agent", [8]string{"202", mine, runAs, mine, perm, perm, none, hand}},
		{"POST", "/task-runs/%s/cancel", "", "waiting", [8]string{"200", mine, "200", mine, perm, perm, none, "200"}},

		{"POST", "/tasks/draft", `{}`, "", [8]string{"400 invalid", "400 invalid", "400 invalid", "400 invalid", perm, perm, none, "400 invalid"}},
		{"GET", "/task-drafts/%s", "", "draft", [8]string{"200", gone, gone, gone, perm, perm, none, "200"}},
		{"POST", "/task-drafts/%s/take", "", "draft", [8]string{"200", gone, gone, gone, perm, perm, none, hand}},

		{"GET", "/task-alert-sources", "", "", [8]string{admins, admins, "200", admins, perm, perm, none, hand}},
		{"POST", "/task-alert-sources", `{"name":"%s","provider":"alertmanager"}`, "", [8]string{admins, admins, "201", admins, perm, perm, none, hand}},
		{"POST", "/task-alert-sources/%s/rotate", "", "source", [8]string{admins, admins, "200", admins, perm, perm, none, hand}},
		{"DELETE", "/task-alert-sources/%s", "", "source", [8]string{admins, admins, "204", admins, perm, perm, none, hand}},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			r.t = t
			for i, who := range people {
				path, body := route.path, route.body
				var it *tasksAPI.TaskAnswer
				if strings.Contains(path, "%s") {
					it = r.agent(owner, nil)
					finished := r.finished(it.Task)
					waiting := r.waiting(it.ID)
					r.hold(it.ID)
					id := map[string]func() string{
						"agent": func() string { return it.ID }, "finished": func() string { return finished }, "waiting": func() string { return waiting }, "draft": draft, "source": source,
					}[route.about]()
					path = fmt.Sprintf(path, id)
				}
				if strings.Contains(body, "%s") {
					body = fmt.Sprintf(body, uuid.NewString())
				}
				before := r.state(it)
				w := r.call(who.caller, route.method, "/api/v1"+path, body)
				var e tasksAPI.Refusal
				_ = json.Unmarshal(w.Body.Bytes(), &e)
				got := strings.TrimSpace(fmt.Sprint(w.Code, " ", e.Code))
				assert.Equal(t, route.want[i], got, "%s: %s", who.name, w.Body)
				if w.Code >= 400 {
					assert.Equal(t, before, r.state(it), "%s was refused, so nothing changed", who.name)
				}
			}
		})
	}

	t.Run("an admin asked by the assistant is refused too", func(t *testing.T) {
		r.t = t
		it := r.agent(owner, nil)
		r.refused(admin.viaAssistant(), http.StatusForbidden, "assistant_not_allowed", "PUT", "/api/v1/tasks/"+it.ID, fmt.Sprintf(agent, "x"))
		r.refused(admin.viaAssistant(), http.StatusForbidden, "assistant_not_allowed", "GET", "/api/v1/task-alert-sources", nil)
	})

	t.Run("no route is left out", func(t *testing.T) {
		open := regexp.MustCompile(`^/api/v1/hooks/`)
		n := 0
		for _, route := range tasksAPI.NewHandler(r.agents, r.changes, r.present, r.users, r.auth, nil).Routes() {
			if !open.MatchString(route.Path) {
				n++
				assert.GreaterOrEqual(t, len(route.Middleware), 2, "%s %s asks who is calling and what they may do", route.Method, route.Path)
			}
		}
		assert.Equal(t, 29, n, "add the new route to the table above")
	})
}

// state is all a refusal must leave alone.
func (r *rig) state(t *tasksAPI.TaskAnswer) string {
	r.t.Helper()
	if t == nil {
		return ""
	}
	return r.id(`SELECT concat_ws('|',
		(SELECT to_jsonb(x)::text FROM tasks x WHERE id = $1),
		(SELECT string_agg(to_jsonb(x)::text, ',' ORDER BY id) FROM task_runs x WHERE task_id = $1),
		(SELECT string_agg(outcome, ',' ORDER BY event_id) FROM task_trigger_matches WHERE task_id = $1),
		(SELECT count(*) FROM task_drafts), (SELECT count(*) FROM task_alert_sources))`, t.ID)
}

// What a run found is for its owner, who it ran as, admins and those who may read every agent's results, on every route that could carry it.
func TestOnlySomeMayReadWhatAnAgentFound(t *testing.T) {
	r := newRig(t)
	_, owner := r.person("alice", "user")
	_, other := r.person("bob", "user")
	_, admin := r.person("ada", "admin")
	_, viewer := r.person("vera", r.role("viewer", "tasks:view"))
	_, reader := r.person("rita", r.role("reader", "tasks:view", "tasks:read"))
	_, account := r.serviceAccount("deploys", "user", nil)
	it := r.agent(owner, nil)
	run := r.finished(it.Task)

	for name, c := range map[string]struct {
		caller
		reads bool
	}{"owner": {owner, true}, "admin": {admin, true}, "reader": {reader, true}, "other": {other, false}, "viewer": {viewer, false}, "account": {account, false}} {
		for _, path := range []string{"/tasks", "/tasks?mine=false&state=active", "/tasks/" + it.ID, "/tasks/" + it.ID + "/runs", "/task-runs", "/task-runs/" + run} {
			w := r.call(c.caller, "GET", "/api/v1"+path, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body)
			assert.Contains(t, w.Body.String(), it.ID, "%s sees that the agent is there", name)
			assert.Equal(t, c.reads, strings.Contains(w.Body.String(), "1,284"), "%s at %s: %s", name, path, w.Body)
			assert.NotContains(t, w.Body.String(), map[bool]string{true: "\x00", false: "payroll"}[c.reads], "%s at %s", name, path)
		}
		var got tasksAPI.RunAnswer
		r.ok(c.caller, http.StatusOK, "GET", "/api/v1/task-runs/"+run, nil, &got)
		assert.Equal(t, c.reads, got.Can.ReadResult.Allowed)
		assert.Equal(t, c.reads, got.Result != nil && len(got.Steps) == 1)
		var a tasksAPI.TaskAnswer
		r.ok(c.caller, http.StatusOK, "GET", "/api/v1/tasks/"+it.ID, nil, &a)
		assert.Equal(t, c.reads, a.Can.ReadResults.Allowed)
		if !c.reads {
			assert.Equal(t, "not_reader", a.Can.ReadResults.Code)
		}
	}
}

// What is not there, what is not theirs to know of and what is not even an ID get one answer.
func TestNotForYouLooksLikeNotThere(t *testing.T) {
	r := newRig(t)
	alice, owner := r.person("alice", "user")
	_, admin := r.person("ada", "admin")
	id := uuid.NewString()
	r.exec(`INSERT INTO task_drafts (id, user_id, input, expires_at) VALUES ($1, $2, '{"prompt":"x"}', now() + interval '1 day')`, id, alice.ID)
	lapsed := uuid.NewString()
	r.exec(`INSERT INTO task_drafts (id, user_id, input, expires_at) VALUES ($1, $2, '{"prompt":"x"}', now() - interval '1 second')`, lapsed, alice.ID)
	r.ok(owner, http.StatusOK, "GET", "/api/v1/task-drafts/"+id, nil, nil)

	shape := func(c caller, method, path, body string) string {
		w := r.call(c, method, path, body)
		return fmt.Sprint(w.Code, regexp.MustCompile(`"request_id":"[^"]*"`).ReplaceAllString(w.Body.String(), ""))
	}
	missing := shape(admin, "GET", "/api/v1/task-drafts/"+uuid.NewString(), "")
	assert.Contains(t, missing, "404")
	assert.Contains(t, missing, `"code":"not_found"`)
	for what, got := range map[string]string{
		"someone else's draft": shape(admin, "GET", "/api/v1/task-drafts/"+id, ""),
		"taking it":            shape(admin, "POST", "/api/v1/task-drafts/"+id+"/take", ""),
		"a lapsed draft":       shape(owner, "GET", "/api/v1/task-drafts/"+lapsed, ""),
		"no id":                shape(owner, "GET", "/api/v1/task-drafts/x", ""),
		"an agent":             shape(owner, "GET", "/api/v1/tasks/"+uuid.NewString(), ""),
		"no agent's id":        shape(owner, "GET", "/api/v1/tasks/x", ""),
		"changing one":         shape(owner, "PUT", "/api/v1/tasks/"+uuid.NewString(), `{"prompt":"x","trigger":{"type":"manual"}}`),
		"its runs":             shape(owner, "GET", "/api/v1/tasks/"+uuid.NewString()+"/runs", ""),
		"its changes":          shape(owner, "GET", "/api/v1/task-proposals?task_id="+uuid.NewString(), ""),
		"a run":                shape(owner, "GET", "/api/v1/task-runs/"+uuid.NewString(), ""),
		"an alert source":      shape(admin, "DELETE", "/api/v1/task-alert-sources/"+uuid.NewString(), ""),
	} {
		assert.Equal(t, missing, got, what)
	}
}

// can says beforehand what each route would answer, and an admin is told that saving takes an agent over.
func TestCanSaysWhatTheRoutesWould(t *testing.T) {
	r := newRig(t)
	alice, owner := r.person("alice", "user")
	_, other := r.person("bob", "user")
	ada, admin := r.person("ada", "admin")
	it := r.agent(owner, nil)
	get := func(c caller) *tasksAPI.TaskAnswer {
		t.Helper()
		var out tasksAPI.TaskAnswer
		r.ok(c, http.StatusOK, "GET", "/api/v1/tasks/"+it.ID, nil, &out)
		return &out
	}

	mine := get(owner)
	assert.True(t, mine.Can.Change.Allowed && mine.Can.Run.Allowed && mine.Can.Resume.Allowed)
	assert.Nil(t, mine.Takeover, "saving one's own takes nothing over")
	theirs := get(other)
	assert.Equal(t, []string{"not_owner", "not_owner", "not_owner"}, []string{theirs.Can.Change.Code, theirs.Can.Run.Code, theirs.Can.Resume.Code})
	assert.Nil(t, theirs.Takeover, "someone who may not save it takes nothing over")
	assert.Equal(t, "assistant_not_allowed", get(owner.viaAssistant()).Can.Change.Code)

	before := get(admin)
	assert.True(t, before.Can.Change.Allowed)
	assert.Equal(t, "not_run_as", before.Can.Run.Code)
	require.NotNil(t, before.Takeover)
	assert.Equal(t, core.Takeover{Owner: core.TaskOwner{Type: "user", ID: ada.ID, Name: "Ada"}, RunAs: core.RunAs{Type: "user", ID: ada.ID, Name: "ada"}}, *before.Takeover)
	assert.Equal(t, alice.ID, before.Owner.ID)

	var renamed, after tasksAPI.TaskAnswer
	r.ok(admin, http.StatusOK, "POST", "/api/v1/tasks/"+it.ID+"/rename", tasksAPI.RenameRequest{Name: "Orders"}, &renamed)
	assert.Equal(t, alice.ID, renamed.Owner.ID, "a rename takes nothing over")
	r.ok(admin, http.StatusOK, "PUT", "/api/v1/tasks/"+it.ID, core.Input{Prompt: it.Prompt, Trigger: it.Trigger}, &after)
	assert.Equal(t, before.Takeover.Owner, *after.Owner, "it said what would happen")
	assert.Equal(t, before.Takeover.RunAs, after.RunAs)
	assert.Nil(t, after.Takeover)
	assert.Equal(t, "not_owner", get(owner).Can.Change.Code)

	r.model.set(errNoModel, nil)
	assert.Equal(t, "no_model", get(admin).Can.Run.Code)
	assert.True(t, get(admin).Can.Resume.Allowed, "connecting a model is enough")
	r.refused(admin, http.StatusConflict, "no_model", "POST", "/api/v1/tasks/"+it.ID+"/runs", nil)
	r.model.set(errNoDefault, nil)
	assert.Equal(t, "no_default", get(admin).Can.Run.Code)
	r.refused(admin, http.StatusConflict, "no_default", "POST", "/api/v1/tasks/"+it.ID+"/runs", nil)

	var run tasksAPI.RunAnswer
	r.ok(admin, http.StatusOK, "GET", "/api/v1/task-runs/"+r.finished(after.Task), nil, &run)
	assert.Equal(t, "run_finished", run.Can.Cancel.Code)
	r.refused(admin, http.StatusConflict, "run_finished", "POST", "/api/v1/task-runs/"+run.ID+"/cancel", nil)
}
