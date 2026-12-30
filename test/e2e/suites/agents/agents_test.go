//go:build e2e

// Package agents takes agents through a running Marmot from a sentence to an undone change: two scripted models are connected, an agent is drafted, saved, run by hand and on its schedule, found in search, and the change it asks for is approved, run, undone and read back from the log. Then agents are started by a signed webhook and by what happens in the catalog and to a pipeline, those that are paused or listen for something else are not, a member who may not read results is told so, and a customer's address never reaches a model outside the network. The models are fakes/model, the changes are made by the test plugin faketools, which keeps a counter in a file, and the numbers come from a real PostgreSQL through the postgresql plugin.
package agents

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/fakes/model"
	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "agents"), Project: harness.ProjectName("suite-agents")}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// shop is what every subtest shares: the people, the models' server and the two pipelines.
type shop struct {
	c      *harness.Client
	models *model.Server
	// ada is an admin, alice owns the agents and may query sources, and bob is a member with nothing more.
	ada, alice, bob *harness.Person
	// warehouse is the pipeline agents query. counter is the one whose tool changes the number in counterFile.
	warehouse, counter *harness.Pipeline
	counterFile        string
	// writer drafts agents, as the default model for chat. worker runs them, as the default for agents.
	writer, worker *model.Model
	workerID       string
}

// Prices of the worker, in US dollars per million tokens.
const (
	inputPrice  = 2.0
	outputPrice = 10.0
)

const countOrders = "SELECT count(*) AS waiting FROM orders WHERE status = 'waiting'"

func TestAgents(t *testing.T) {
	s := open(t)
	t.Run("from a sentence to an undone change", s.fromASentence)
	t.Run("a signed webhook starts an agent and not one that is paused", s.webhook)
	t.Run("a change in the catalog and a failed pipeline start agents", s.ownEvents)
	t.Run("a member who may not read results", s.notForEveryone)
	t.Run("personal data stays off a model outside the network", s.keptInside)
}

func open(t *testing.T) *shop {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	fx.Exec(t, "warehouse", fx.File(t, "seed.sql"), "psql", "-q", "-v", "ON_ERROR_STOP=1", "-U", "shop", "-d", "agentshop")

	s := &shop{c: c, models: model.Start(t)}
	// Only admins may query sources until someone lets others.
	analyst := harness.UniqueName("e2e-analyst")
	var role struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/roles", map[string]any{"name": analyst, "description": "May query", "permission_keys": []string{"assets:query"}}, http.StatusOK, &role)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/roles/"+role.ID, nil) })
	s.ada = c.NewPerson(t, harness.UniqueName("e2e-ada"), "admin")
	s.alice = c.NewPerson(t, harness.UniqueName("e2e-alice"), "user", analyst)
	s.bob = c.NewPerson(t, harness.UniqueName("e2e-bob"), "user")
	s.connectModels(t)
	s.addPipelines(t)
	return s
}

// connect connects a scripted model to Marmot as one that runs here.
func (s *shop) connect(t *testing.T, name string) (*model.Model, string) {
	t.Helper()
	return s.connectAt(t, name, "local")
}

func (s *shop) connectAt(t *testing.T, name, location string) (*model.Model, string) {
	t.Helper()
	name = harness.UniqueName(name)
	var conn struct {
		ID string `json:"id"`
	}
	s.c.JSON(t, http.MethodPost, "/api/v1/models", map[string]any{
		"name": name, "protocol": "openai", "base_url": s.models.URL, "location": location, "model": name, "context_tokens": 200000, "api_key": "key-of-" + name,
		"input_price_per_mtok": inputPrice, "output_price_per_mtok": outputPrice,
	}, http.StatusCreated, &conn)
	t.Cleanup(func() { s.c.Do(t, http.MethodDelete, "/api/v1/models/"+conn.ID, nil) })
	return s.models.Model(name), conn.ID
}

func (s *shop) connectModels(t *testing.T) {
	t.Helper()
	// The defaults are the instance's own, so they go back to what they were. This is registered first to run after the connections are gone.
	type defaults struct {
		Chat  string `json:"chat_model_id"`
		Tasks string `json:"tasks_model_id"`
	}
	var before, now defaults
	s.c.JSON(t, http.MethodGet, "/api/v1/models/defaults", nil, http.StatusOK, &before)
	t.Cleanup(func() { s.c.JSON(t, http.MethodPut, "/api/v1/models/defaults", before, http.StatusOK, nil) })

	var writerID string
	s.writer, writerID = s.connect(t, "e2e-writer")
	s.worker, s.workerID = s.connect(t, "e2e-worker")
	s.worker.Script(model.Say("OK"))
	var tested struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	s.c.JSON(t, http.MethodPost, "/api/v1/models/"+s.workerID+"/test", nil, http.StatusOK, &tested)
	if !tested.OK {
		t.Fatalf("testing the connection: %s", tested.Message)
	}
	if got := s.worker.Sent()[0].Key; got != "key-of-"+s.worker.Name {
		t.Errorf("the worker was sent the key %q", got)
	}
	s.c.JSON(t, http.MethodPut, "/api/v1/models/defaults", defaults{Chat: writerID, Tasks: s.workerID}, http.StatusOK, &now)
	if now.Chat != writerID || now.Tasks != s.workerID {
		t.Fatalf("the defaults are %+v", now)
	}
}

func (s *shop) addPipelines(t *testing.T) {
	t.Helper()
	port, err := strconv.Atoi(fx.Port(t, "warehouse", 5432))
	if err != nil {
		t.Fatal(err)
	}
	// Nobody may query a pipeline until it is made queryable.
	s.warehouse = &harness.Pipeline{}
	s.c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": harness.UniqueName("e2e-agents-warehouse"), "plugin_id": "postgresql", "cron_expression": "", "enabled": false, "queryable": true,
		"config": map[string]any{
			"host": "127.0.0.1", "port": port, "user": "shop", "password": "shop", "ssl_mode": "disable", "zone": harness.UniqueName("e2e-agents"),
			"filter": map[string]any{"include": []string{"^agentshop$"}}, "query_database": "agentshop",
		},
	}, http.StatusCreated, s.warehouse)
	t.Cleanup(func() { s.c.DeletePipeline(t, s.warehouse.ID) })
	harness.RequireSucceeded(t, s.c.RunPipeline(t, s.warehouse.ID, 3*time.Minute))

	dir, err := os.MkdirTemp(s.c.T.Var("MARMOT_E2E_FILES_DIR"), "agents-")
	if err != nil {
		t.Fatalf("a folder for the counter: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s.counterFile = filepath.Join(dir, "counter")
	s.setCounter(t, "2")
	s.counter = s.c.CreatePipeline(t, harness.UniqueName("e2e-agents-counter"), "faketools", map[string]any{"state_file": s.counterFile})
	t.Cleanup(func() { s.c.DeletePipeline(t, s.counter.ID) })
	path := "/api/v1/pipeline-tools/" + s.counter.ID
	s.ada.JSON(t, http.MethodPut, path, map[string]any{"tools": []string{"put_count"}, "triggers": map[string]any{}}, http.StatusOK, nil)
	harness.Until(t, 2*time.Minute, "the local runner serving the counter's tool", func() bool {
		var now struct {
			Tools []struct {
				Name    string `json:"name"`
				On      bool   `json:"on"`
				Serving bool   `json:"serving"`
			} `json:"tools"`
		}
		s.ada.JSON(t, http.MethodGet, path, nil, http.StatusOK, &now)
		for _, tool := range now.Tools {
			if tool.Name == "put_count" {
				return tool.On && tool.Serving
			}
		}
		return false
	})
}

func (s *shop) setCounter(t *testing.T, n string) {
	t.Helper()
	if err := os.WriteFile(s.counterFile, []byte(n), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *shop) wantCounter(t *testing.T, want, when string) {
	t.Helper()
	raw, err := os.ReadFile(s.counterFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != want {
		t.Fatalf("the counter is %s %s, want %s", raw, when, want)
	}
}

type allowed struct {
	Allowed bool   `json:"allowed"`
	Code    string `json:"code"`
	Reason  string `json:"reason"`
}

type agent struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Owner   struct {
		ID string `json:"id"`
	} `json:"owner"`
	RunAs struct {
		ID string `json:"id"`
	} `json:"run_as"`
	AssetID      string     `json:"asset_id"`
	NextRunAt    *time.Time `json:"next_run_at"`
	LatestResult *run       `json:"latest_result"`
	Can          struct {
		Run         allowed `json:"run"`
		ReadResults allowed `json:"read_results"`
	} `json:"can"`
}

type run struct {
	ID           string     `json:"id"`
	Status       string     `json:"status"`
	Trigger      string     `json:"trigger"`
	Model        string     `json:"model"`
	ConnectionID string     `json:"model_connection_id"`
	Error        string     `json:"error"`
	ErrorCode    string     `json:"error_code"`
	ScheduledFor time.Time  `json:"scheduled_for"`
	FinishedAt   *time.Time `json:"finished_at"`
	Usage        struct {
		Steps   int      `json:"steps"`
		Queries int      `json:"queries"`
		Cost    *float64 `json:"estimated_cost_usd"`
	} `json:"usage"`
	Result *struct {
		Summary string `json:"summary"`
		Figures []struct {
			Display string `json:"display"`
			QueryID string `json:"query_id"`
		} `json:"figures"`
		Queries []struct {
			QueryID   string `json:"query_id"`
			Source    string `json:"source"`
			Statement string `json:"statement"`
		} `json:"queries"`
	} `json:"result"`
	Can struct {
		ReadResult allowed `json:"read_result"`
	} `json:"can"`
}

// save saves an agent for alice and deletes it when the test ends.
func (s *shop) save(t *testing.T, in map[string]any) agent {
	t.Helper()
	var a agent
	s.alice.JSON(t, http.MethodPost, "/api/v1/tasks", in, http.StatusCreated, &a)
	t.Cleanup(func() { s.alice.Do(t, http.MethodDelete, "/api/v1/tasks/"+a.ID, nil) })
	return a
}

func (s *shop) agent(t *testing.T, as *harness.Client, id string) agent {
	t.Helper()
	var a agent
	as.JSON(t, http.MethodGet, "/api/v1/tasks/"+id, nil, http.StatusOK, &a)
	return a
}

func (s *shop) runs(t *testing.T, as *harness.Client, agentID string) []run {
	t.Helper()
	var list struct {
		Runs []run `json:"runs"`
	}
	as.JSON(t, http.MethodGet, "/api/v1/tasks/"+agentID+"/runs", nil, http.StatusOK, &list)
	return list.Runs
}

// finished waits for a run to end, requires it to have succeeded and returns it as alice reads it.
func (s *shop) finished(t *testing.T, id string) run {
	t.Helper()
	var r run
	harness.Until(t, 2*time.Minute, "the run ending", func() bool {
		s.alice.JSON(t, http.MethodGet, "/api/v1/task-runs/"+id, nil, http.StatusOK, &r)
		return r.FinishedAt != nil
	})
	if r.Status != "succeeded" || r.Result == nil {
		sent := s.worker.Sent()
		for _, one := range sent[max(0, len(sent)-3):] {
			t.Logf("the worker was told: %s", one.Told())
		}
		t.Fatalf("run %s ended %s: %s", id, r.Status, r.Error)
	}
	return r
}

func (s *shop) runNow(t *testing.T, agentID string) run {
	t.Helper()
	var r run
	s.alice.JSON(t, http.MethodPost, "/api/v1/tasks/"+agentID+"/runs", nil, http.StatusAccepted, &r)
	return s.finished(t, r.ID)
}

// refused requires a refusal with a status and code.
func refused(t *testing.T, r *harness.Response, status int, code string) {
	t.Helper()
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.Body, &e)
	if r.Status != status || e.Code != code {
		t.Errorf("answered %d %s, want %d and the code %s", r.Status, r.Body, status, code)
	}
}

func wantIn(t *testing.T, what, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("%s does not have %q: %s", what, p, text)
		}
	}
}

// change is the part of a tool's change the tests read.
type change struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Version string `json:"version"`
	Error   string `json:"error"`
	RunID   string `json:"run_id"`
	Source  string `json:"source"`
	Action  string `json:"action"`
	RunAs   struct {
		ID string `json:"id"`
	} `json:"run_as"`
	Can struct {
		Approve allowed `json:"approve"`
		Undo    allowed `json:"undo"`
	} `json:"can"`
}

func (s *shop) change(t *testing.T, id string) change {
	t.Helper()
	var c change
	s.ada.JSON(t, http.MethodGet, "/api/v1/actions/"+id, nil, http.StatusOK, &c)
	return c
}

// approve has ada approve a change as she reads it, and requires it to have run.
func (s *shop) approve(t *testing.T, id string) {
	t.Helper()
	c := s.change(t, id)
	if c.Status != "pending" || !c.Can.Approve.Allowed {
		t.Fatalf("the change is %s and an admin approving it: %+v", c.Status, c.Can.Approve)
	}
	var done change
	s.ada.JSON(t, http.MethodPost, "/api/v1/actions/"+id+"/approve", map[string]string{"version": c.Version}, http.StatusOK, &done)
	if done.Status != "succeeded" {
		t.Fatalf("the approved change is %s: %s", done.Status, done.Error)
	}
}

// answersWithTheCount is the last step of a run that counted the orders, in words that give the number only as a figure read from the query.
func answersWithTheCount(text string) model.Step {
	return model.Use("submit_result", map[string]any{
		"outcome": "completed", "summary": text,
		"figures": []map[string]any{{"id": "waiting", "label": "Orders waiting", "query": "q1", "row": 1, "column": "waiting"}},
	})
}

func (s *shop) fromASentence(t *testing.T) {
	word := "Heron" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// A few minutes on, so the schedule comes round after everything below that does not wait for it.
	due := time.Now().UTC().Add(4 * time.Minute).Truncate(time.Minute)
	const sentence = "Every day, count the orders that wait and ask to set the counter to match."

	// Drafting: the writer is given the sentence and what alice could give an agent, and what it proposes comes back as a draft.
	s.writer.Script(model.Use("propose_task", map[string]any{
		"name": word + " counts orders", "summary": "Every day, counts the orders that wait and asks to set the counter to match.",
		"steps":        []string{"Count the orders that wait", "Ask to set the counter to that number", "Say how many there are"},
		"instructions": "Count the orders that wait. Ask to set the counter to that number, and say how many there are.",
		"when":         map[string]any{"type": "schedule", "cron": fmt.Sprintf("%d %d * * *", due.Minute(), due.Hour()), "summary": "Every day"},
		"tools":        []map[string]any{{"source": s.counter.Name, "action": "put_count", "reason": "To set the counter"}},
		"assumptions":  []string{}, "questions": []any{},
	}))
	var draft struct {
		ID      string         `json:"id"`
		Model   string         `json:"model"`
		Name    string         `json:"name"`
		Prompt  string         `json:"prompt"`
		Trigger map[string]any `json:"trigger"`
		Writes  []struct {
			Binding map[string]any `json:"binding"`
		} `json:"writes"`
		Dropped []string `json:"dropped"`
		RunsOn  struct {
			ID string `json:"id"`
		} `json:"runs_on"`
		NeedsSwitchingOn []any `json:"needs_switching_on"`
	}
	s.alice.JSON(t, http.MethodPost, "/api/v1/tasks/draft", map[string]string{"description": sentence, "time_zone": "UTC"}, http.StatusOK, &draft)
	asked := s.writer.Sent()
	if len(asked) != 1 || !asked[0].Offers("propose_task") {
		t.Fatalf("the writer had %d requests, want one that offers propose_task", len(asked))
	}
	wantIn(t, "what the writer was told", asked[0].Told(), sentence, s.counter.Name, "put_count")
	if draft.Model != s.writer.Name || draft.RunsOn.ID != s.workerID {
		t.Errorf("drafted by %s to run on %s, want %s and %s", draft.Model, draft.RunsOn.ID, s.writer.Name, s.workerID)
	}
	if len(draft.Writes) != 1 || draft.Writes[0].Binding["approvals"] != float64(1) || len(draft.Dropped) != 0 || len(draft.NeedsSwitchingOn) != 0 {
		t.Fatalf("the draft is not one tool that takes one approval: %+v", draft)
	}

	// Saving: alice agrees to the draft and adds the source it counts in.
	a := s.save(t, map[string]any{
		"name": draft.Name, "prompt": draft.Prompt, "trigger": draft.Trigger, "draft_id": draft.ID,
		"actions": []any{draft.Writes[0].Binding}, "sources": []string{s.warehouse.Name},
	})
	if !a.Enabled || a.Owner.ID != s.alice.ID || a.RunAs.ID != s.alice.ID {
		t.Fatalf("the saved agent: %+v", a)
	}
	if a.NextRunAt == nil || !a.NextRunAt.Equal(due) {
		t.Fatalf("it runs next at %v, want %v", a.NextRunAt, due)
	}
	refused(t, s.alice.Do(t, http.MethodGet, "/api/v1/task-drafts/"+draft.ID, nil), http.StatusNotFound, "not_found")

	// By hand: it counts, asks for the change and answers.
	before := len(s.worker.Sent())
	s.worker.Script(
		model.Use("run_query", map[string]any{"source": s.warehouse.Name, "statement": countOrders}),
		model.Use("propose_action", map[string]any{"source": s.counter.Name, "action": "put_count", "params": map[string]any{"count": 4}, "reason": "The counter should say how many orders wait.", "evidence": []string{"q1"}}),
		answersWithTheCount("There are {{waiting}} orders waiting. I proposed setting the counter to match."),
	)
	r := s.runNow(t, a.ID)
	if r.Trigger != "manual" || r.Model != s.worker.Name || r.ConnectionID != s.workerID {
		t.Errorf("the run was started by %s on %s (%s)", r.Trigger, r.Model, r.ConnectionID)
	}
	if want := "There are 4 orders waiting. I proposed setting the counter to match."; r.Result.Summary != want {
		t.Errorf("the result is %q, want %q", r.Result.Summary, want)
	}
	if len(r.Result.Figures) != 1 || len(r.Result.Queries) != 1 || r.Result.Figures[0].Display != "4" || r.Result.Figures[0].QueryID == "" ||
		r.Result.Figures[0].QueryID != r.Result.Queries[0].QueryID || r.Result.Queries[0].Source != s.warehouse.Name || r.Result.Queries[0].Statement != countOrders {
		t.Errorf("the number is not traced to its query: %+v", r.Result)
	}
	const steps = 3
	if cost := float64(steps) * (model.InputTokens*inputPrice + model.OutputTokens*outputPrice) / 1e6; r.Usage.Steps != steps || r.Usage.Queries != 1 || r.Usage.Cost == nil || math.Abs(*r.Usage.Cost-cost) > 1e-9 {
		t.Errorf("the run used %+v, want %d steps, one query and a cost of %f", r.Usage, steps, cost)
	}
	told := s.worker.Sent()[before:]
	if len(told) != steps {
		t.Fatalf("the worker had %d requests, want %d", len(told), steps)
	}
	if !told[0].Offers("run_query") || !told[0].Offers("propose_action") {
		t.Errorf("the worker was offered %+v", told[0].Tools)
	}
	wantIn(t, "the worker's first message", told[0].Told(), draft.Prompt)
	wantIn(t, "what the query gave", told[1].Told(), "query: q1", "waiting", "[4]")
	wantIn(t, "what became of asking", told[2].Told(), "waiting for one person's approval")
	s.wantCounter(t, "2", "before anyone approved")

	s.found(t, a, r)
	c := s.decided(t, a, r)
	s.audited(t, a, r, c)

	// On its schedule: nobody asks, and the time comes.
	s.worker.Script(
		model.Use("run_query", map[string]any{"source": s.warehouse.Name, "statement": countOrders}),
		answersWithTheCount("Still {{waiting}} orders waiting."),
	)
	var scheduled string
	harness.Until(t, time.Until(due)+2*time.Minute, "the schedule starting a run", func() bool {
		for _, one := range s.runs(t, s.alice.Client, a.ID) {
			if one.Trigger == "schedule" {
				scheduled = one.ID
			}
		}
		return scheduled != ""
	})
	r = s.finished(t, scheduled)
	if r.Result.Summary != "Still 4 orders waiting." || !r.ScheduledFor.Equal(due) {
		t.Errorf("the scheduled run, for %s: %q", r.ScheduledFor, r.Result.Summary)
	}
	if got := s.runs(t, s.alice.Client, a.ID); len(got) != 2 {
		t.Errorf("the agent ran %d times, want once by hand and once on its schedule", len(got))
	}
	if left := s.worker.Left(); left != 0 {
		t.Errorf("%d steps of the worker's script were never asked for", left)
	}
}

// found checks that alice reads the result on the agent, and that search has the agent once although an asset stands for it in the catalog.
func (s *shop) found(t *testing.T, a agent, r run) {
	t.Helper()
	now := s.agent(t, s.alice.Client, a.ID)
	if now.LatestResult == nil || now.LatestResult.ID != r.ID || !now.Can.ReadResults.Allowed {
		t.Errorf("the agent's latest result is %+v, want run %s", now.LatestResult, r.ID)
	}
	if now.AssetID == "" {
		t.Fatal("no asset stands for the agent in the catalog")
	}
	if as := s.c.Asset(t, now.AssetID); as.Type != "Agent" || as.Name == nil || *as.Name != a.Name || !slices.Equal(as.Providers, []string{"Marmot"}) {
		t.Errorf("the agent's asset: %+v", as)
	}
	word, _, _ := strings.Cut(a.Name, " ")
	var hits struct {
		Results []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"results"`
	}
	s.bob.JSON(t, http.MethodGet, "/api/v1/search"+harness.Q("q", word), nil, http.StatusOK, &hits)
	if len(hits.Results) != 1 || hits.Results[0].Type != "task" || hits.Results[0].ID != a.ID {
		t.Errorf("searching for %s found %+v, want the agent %s once", word, hits.Results, a.ID)
	}
}

// decided takes the change a run asked for through a refusal, an approval and an undo, and returns it.
func (s *shop) decided(t *testing.T, a agent, r run) change {
	t.Helper()
	var asked struct {
		Proposals []change `json:"proposals"`
	}
	s.alice.JSON(t, http.MethodGet, "/api/v1/task-proposals"+harness.Q("task_id", a.ID), nil, http.StatusOK, &asked)
	if len(asked.Proposals) != 1 {
		t.Fatalf("the agent asked for %d changes, want one", len(asked.Proposals))
	}
	c := asked.Proposals[0]
	if c.RunID != r.ID || c.Source != s.counter.Name || c.Action != "put_count" || c.RunAs.ID != s.alice.ID || c.Status != "pending" {
		t.Errorf("the change: %+v", c)
	}
	refused(t, s.alice.Do(t, http.MethodPost, "/api/v1/actions/"+c.ID+"/approve", map[string]string{"version": c.Version}), http.StatusForbidden, "not_allowed")
	s.wantCounter(t, "2", "after its agent's owner tried to approve it")
	s.approve(t, c.ID)
	s.wantCounter(t, "4", "after the approval")

	if now := s.change(t, c.ID); !now.Can.Undo.Allowed {
		t.Fatalf("the change cannot be undone: %+v", now.Can.Undo)
	}
	var undo change
	s.ada.JSON(t, http.MethodPost, "/api/v1/actions/"+c.ID+"/undo", nil, http.StatusCreated, &undo)
	s.wantCounter(t, "4", "before the undo was approved")
	s.approve(t, undo.ID)
	s.wantCounter(t, "2", "after the undo")
	if now := s.change(t, c.ID); now.Status != "undone" {
		t.Errorf("the change is %s after its undo", now.Status)
	}
	return c
}

// audited checks that the log says who asked, approved and undid, that nobody changed it, and that the query log leads back to the run.
func (s *shop) audited(t *testing.T, a agent, r run, c change) {
	t.Helper()
	var log struct {
		Events []struct {
			Kind   string `json:"kind"`
			Actor  string `json:"actor"`
			TaskID string `json:"task_id"`
		} `json:"events"`
	}
	s.ada.JSON(t, http.MethodGet, "/api/v1/actions/"+c.ID+"/events", nil, http.StatusOK, &log)
	want := []string{"proposed", "approved", "executing", "succeeded", "undone"}
	for _, e := range log.Events {
		if e.TaskID != a.ID {
			t.Errorf("the log does not say which agent %s is about: %q", e.Kind, e.TaskID)
		}
		if e.Kind == "approved" && e.Actor != "user:"+s.ada.Username {
			t.Errorf("the log says %s approved it, want %s", e.Actor, s.ada.Username)
		}
		if len(want) > 0 && e.Kind == want[0] {
			want = want[1:]
		}
	}
	if len(want) > 0 {
		t.Errorf("the log does not go on to %v: %+v", want, log.Events)
	}
	var verified struct {
		Valid   bool   `json:"valid"`
		Problem string `json:"problem"`
	}
	s.ada.JSON(t, http.MethodGet, "/api/v1/actions/log/verify", nil, http.StatusOK, &verified)
	if !verified.Valid {
		t.Errorf("the log does not hold: %s", verified.Problem)
	}

	var queries struct {
		Queries []struct {
			ID          string `json:"id"`
			PrincipalID string `json:"principal_id"`
			Statement   string `json:"statement"`
			Status      string `json:"status"`
		} `json:"queries"`
	}
	s.ada.JSON(t, http.MethodGet, "/api/v1/query/history"+harness.Q("origin", "task_run:"+r.ID), nil, http.StatusOK, &queries)
	if len(queries.Queries) != 1 {
		t.Fatalf("the query log has %d queries of the run, want one", len(queries.Queries))
	}
	if q := queries.Queries[0]; q.ID != r.Result.Figures[0].QueryID || q.PrincipalID != s.alice.ID || q.Statement != countOrders || q.Status != "completed" {
		t.Errorf("the logged query: %+v", q)
	}
}

// signed sends a webhook as a sender does, with a signature over the time and the body.
func signed(t *testing.T, url, secret string, at time.Time, body string) *harness.Response {
	t.Helper()
	stamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%s.%s", stamp, body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Marmot-Timestamp", stamp)
	req.Header.Set("X-Marmot-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("sending the webhook: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return &harness.Response{Status: resp.StatusCode, Body: raw}
}

// listens saves an agent that an event starts, on a model of its own, so a run nobody scripted fails the test.
func (s *shop) listens(t *testing.T, what, prompt string, on map[string]any) (*model.Model, agent) {
	t.Helper()
	m, id := s.connect(t, "e2e-"+what)
	return m, s.save(t, map[string]any{
		"name": harness.UniqueName("e2e-" + what), "prompt": prompt, "model_connection_id": id,
		"trigger": map[string]any{"type": "event", "on": on},
	})
}

// webhook has two agents listen to one webhook, each on a model of its own, so a run of the wrong one shows as a request nobody scripted.
func (s *shop) webhook(t *testing.T) {
	var hook struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Secret string `json:"secret"`
	}
	name := harness.UniqueName("e2e-loads")
	s.ada.JSON(t, http.MethodPost, "/api/v1/task-alert-sources", map[string]string{"name": name, "provider": "generic"}, http.StatusCreated, &hook)
	t.Cleanup(func() { s.ada.Do(t, http.MethodDelete, "/api/v1/task-alert-sources/"+hook.ID, nil) })
	refused(t, s.alice.Do(t, http.MethodPost, "/api/v1/task-alert-sources", map[string]string{"name": name + "-hers", "provider": "generic"}), http.StatusForbidden, "admin_only")

	on := map[string]any{"source_kind": "alert", "plugin": "generic", "events": []string{"webhook.received"}, "sources": []string{name}}
	firstModel, first := s.listens(t, "first", "Say which load failed.", on)
	secondModel, second := s.listens(t, "second", "Say which load failed.", on)
	pause := func(a agent) {
		t.Helper()
		s.alice.JSON(t, http.MethodPost, "/api/v1/tasks/"+a.ID+"/pause", nil, http.StatusOK, nil)
		if s.agent(t, s.alice.Client, a.ID).Enabled {
			t.Fatalf("%s is not paused", a.Name)
		}
	}
	pause(second)

	at := time.Now()
	const nightly, weekly = `{"title":"The nightly load failed"}`, `{"title":"The weekly load failed"}`
	refused(t, signed(t, hook.URL, "not the secret", at, nightly), http.StatusUnauthorized, "unauthorised")
	if got := s.runs(t, s.alice.Client, first.ID); len(got) != 0 {
		t.Fatalf("a webhook with a wrong signature started %+v", got)
	}

	// Nothing has been sent yet, so there is nothing to run on.
	refused(t, s.alice.Do(t, http.MethodPost, "/api/v1/tasks/"+first.ID+"/runs", nil), http.StatusConflict, "no_event_yet")

	// wakes sends a webhook and requires it to run awake, which is told what was sent, and not asleep.
	wakes := func(at time.Time, body, title string, awake, asleep agent, m *model.Model) {
		t.Helper()
		had := len(s.runs(t, s.alice.Client, asleep.ID))
		m.Script(model.Use("submit_result", map[string]any{"outcome": "completed", "summary": title + "."}))
		got := signed(t, hook.URL, hook.Secret, at, body)
		if got.Status != http.StatusAccepted || strings.TrimSpace(string(got.Body)) != `{"accepted":1}` {
			t.Fatalf("the signed webhook was answered %d %s", got.Status, got.Body)
		}
		refused(t, signed(t, hook.URL, hook.Secret, at, body), http.StatusConflict, "replayed")
		var started []run
		// A run on an event waits half a minute for more of them.
		harness.Until(t, 2*time.Minute, "the webhook starting a run", func() bool {
			started = s.runs(t, s.alice.Client, awake.ID)
			return len(started) == 1
		})
		r := s.finished(t, started[0].ID)
		if r.Trigger != "event" || r.Result.Summary != title+"." {
			t.Errorf("the run on the webhook, started by %s: %q", r.Trigger, r.Result.Summary)
		}
		sent := m.Sent()
		if len(sent) != 1 {
			t.Fatalf("the model had %d requests, want one", len(sent))
		}
		wantIn(t, "what the agent was told", sent[0].Told(), "Say which load failed.", title)
		if again := s.runs(t, s.alice.Client, asleep.ID); len(again) != had {
			t.Errorf("the webhook started %s, which is paused", asleep.Name)
		}
	}
	wakes(at, nightly, "The nightly load failed", first, second, firstModel)

	// A person who runs it gives it the webhook it had last.
	firstModel.Script(model.Use("submit_result", map[string]any{"outcome": "completed", "summary": "The nightly load failed."}))
	if r := s.runNow(t, first.ID); r.Trigger != "manual" {
		t.Errorf("the run a person started has the trigger %s", r.Trigger)
	}
	if sent := firstModel.Sent(); len(sent) != 2 {
		t.Fatalf("the model had %d requests, want two", len(sent))
	} else {
		wantIn(t, "what the agent was told when a person ran it", sent[1].Told(), "Say which load failed.", "The nightly load failed")
	}

	// The other way round, so it is the pause that stops an agent, and only until someone resumes it.
	pause(first)
	s.alice.JSON(t, http.MethodPost, "/api/v1/tasks/"+second.ID+"/resume", nil, http.StatusOK, nil)
	wakes(at.Add(time.Second), weekly, "The weekly load failed", second, first, secondModel)
	if len(firstModel.Sent()) != 2 {
		t.Errorf("the paused agent asked its model %d times, want twice from before", len(firstModel.Sent()))
	}
}

// ownEvents makes an asset, an edge and a failed pipeline run, each of which an agent listens for, while other agents listen for what does not happen. Everything is of a type only this test uses, so nothing else on the stack starts them.
func (s *shop) ownEvents(t *testing.T) {
	sheet := harness.UniqueName("E2eSheet")
	var broken harness.Pipeline
	s.c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": harness.UniqueName("e2e-agents-broken"), "plugin_id": "postgresql", "cron_expression": "", "enabled": false,
		"config": map[string]any{"host": "127.0.0.1", "port": 1, "user": "shop", "password": "shop", "ssl_mode": "disable"},
	}, http.StatusCreated, &broken)
	t.Cleanup(func() { s.c.DeletePipeline(t, broken.ID) })

	catalog := func(filter map[string]any, events ...string) map[string]any {
		return map[string]any{"source_kind": "catalogue", "events": events, "filter": filter}
	}
	pipeline := func(result string) map[string]any {
		return map[string]any{"source_kind": "pipelines", "events": []string{"ingestion.finished"}, "filter": map[string]any{"pipelines": []string{broken.Name}, "result": result}}
	}
	sheets := map[string]any{"asset_types": []string{sheet}}
	addedModel, added := s.listens(t, "added", "Say what was added.", catalog(sheets, "asset.created"))
	edgesModel, edges := s.listens(t, "edges", "Say what feeds what.", catalog(sheets, "lineage.changed"))
	failedModel, failed := s.listens(t, "failed", "Say why it failed.", pipeline("failed"))
	ofAgentsModel, ofAgents := s.listens(t, "of-agents", "Say which agent changed.", catalog(map[string]any{"asset_types": []string{"Agent"}, "providers": []string{"Marmot"}}, "asset.created", "asset.updated", "asset.deleted"))
	_, otherType := s.listens(t, "other-type", "Say what was added.", catalog(map[string]any{"asset_types": []string{sheet + "2"}}, "asset.created"))
	_, removed := s.listens(t, "removed", "Say what was removed.", catalog(sheets, "asset.deleted"))
	_, succeeded := s.listens(t, "succeeded", "Say what it found.", pipeline("succeeded"))

	// Other agents' own assets have been added since ofAgents began to listen, and one now gets a new name.
	const renamed = "e2e-renamed"
	name := harness.UniqueName(renamed)
	s.alice.JSON(t, http.MethodPut, "/api/v1/tasks/"+removed.ID, map[string]any{
		"name": name, "prompt": "Say what was removed.", "trigger": map[string]any{"type": "event", "on": catalog(sheets, "asset.deleted")},
	}, http.StatusOK, nil)
	harness.Until(t, time.Minute, "the agent's asset having its new name", func() bool {
		id := s.agent(t, s.alice.Client, removed.ID).AssetID
		if id == "" {
			return false
		}
		as := s.c.Asset(t, id)
		return as.Name != nil && *as.Name == name
	})

	says := func(m *model.Model, text string) {
		m.Script(model.Use("submit_result", map[string]any{"outcome": "completed", "summary": text}))
	}
	says(addedModel, "Two sheets.")
	says(edgesModel, "One edge.")
	says(failedModel, "It cannot connect.")
	// An ingestion brings both sheets and the edge, as a pipeline outside Marmot sends them.
	pipelineName := harness.UniqueName("e2e-agents-sheets")
	var started struct {
		RunID string `json:"run_id"`
	}
	s.c.JSON(t, http.MethodPost, "/api/v1/runs/start", map[string]any{"pipeline_name": pipelineName, "source_name": "e2e"}, http.StatusOK, &started)
	t.Cleanup(func() { s.c.Do(t, http.MethodDelete, "/api/v1/pipelines/"+pipelineName, nil) })
	mrn := func(name string) string { return "mrn://asset/" + strings.ToLower(sheet) + "/e2e/" + name }
	asset := func(name string) map[string]any {
		return map[string]any{"name": name, "mrn": mrn(name), "type": sheet, "providers": []string{"E2E"}}
	}
	s.c.JSON(t, http.MethodPost, "/api/v1/runs/assets/batch", map[string]any{
		"pipeline_name": pipelineName, "source_name": "e2e", "run_id": started.RunID, "assets": []any{asset("budget"), asset("forecast")},
		"lineage": []any{map[string]any{"source": mrn("budget"), "target": mrn("forecast"), "type": "FEEDS"}},
	}, http.StatusOK, nil)
	s.c.JSON(t, http.MethodPost, "/api/v1/runs/complete", map[string]any{"run_id": started.RunID, "status": "completed"}, http.StatusOK, nil)
	if r := s.c.RunPipeline(t, broken.ID, 2*time.Minute); r.Status != "failed" {
		t.Fatalf("the pipeline that cannot connect %s", r.Status)
	}

	wakes := func(what string, a agent, m *model.Model, summary string, told ...string) {
		t.Helper()
		var runs []run
		harness.Until(t, 2*time.Minute, what+" starting a run", func() bool {
			runs = s.runs(t, s.alice.Client, a.ID)
			return len(runs) > 0
		})
		if len(runs) != 1 {
			t.Fatalf("%s started %d runs, want one", what, len(runs))
		}
		if r := s.finished(t, runs[0].ID); r.Trigger != "event" || r.Result.Summary != summary {
			t.Errorf("the run on %s, started by %s: %q", what, r.Trigger, r.Result.Summary)
		}
		sent := m.Sent()
		if len(sent) != 1 {
			t.Fatalf("the model had %d requests about %s, want one", len(sent), what)
		}
		wantIn(t, "what the agent was told of "+what, sent[0].Told(), told...)
	}
	wakes("two new assets", added, addedModel, "Two sheets.", "asset.created", mrn("budget"), mrn("forecast"))
	wakes("a new edge", edges, edgesModel, "One edge.", "lineage.changed", mrn("budget"), mrn("forecast"), "edge added")
	wakes("a failed pipeline", failed, failedModel, "It cannot connect.", "ingestion.finished", broken.Name, "failed")

	// An asset like those of agents that stands for none starts the agent that heard nothing of theirs, although they changed first.
	if got := s.runs(t, s.alice.Client, ofAgents.ID); len(got) != 0 {
		t.Fatalf("the assets that stand for agents started %+v", got)
	}
	says(ofAgentsModel, "One that Marmot does not run.")
	var outside struct {
		ID string `json:"id"`
	}
	outsider := harness.UniqueName("e2e-outsider")
	s.c.JSON(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": outsider, "mrn": "mrn://asset/agent/marmot/" + outsider, "type": "Agent", "providers": []string{"Marmot"}}, http.StatusCreated, &outside)
	t.Cleanup(func() { s.c.Do(t, http.MethodDelete, "/api/v1/assets/"+outside.ID, nil) })
	wakes("another agent's asset", ofAgents, ofAgentsModel, "One that Marmot does not run.", outsider)
	if told := ofAgentsModel.Sent()[0].Told(); strings.Contains(told, renamed) || strings.Contains(told, added.Name) {
		t.Errorf("it was told of the assets that stand for agents: %s", told)
	}
	for what, a := range map[string]agent{"assets of another type": otherType, "assets removed": removed, "the pipeline succeeding": succeeded} {
		if got := s.runs(t, s.alice.Client, a.ID); len(got) != 0 {
			t.Errorf("an agent that listens for %s was started: %+v", what, got)
		}
	}
}

func (s *shop) notForEveryone(t *testing.T) {
	const finding = "Payroll is late again"
	m, id := s.connect(t, "e2e-private")
	m.Script(model.Use("submit_result", map[string]any{"outcome": "completed", "summary": finding + "."}))
	a := s.save(t, map[string]any{"name": harness.UniqueName("e2e-private"), "prompt": "Say what is late.", "model_connection_id": id, "trigger": map[string]string{"type": "manual"}})
	r := s.runNow(t, a.ID)

	// Bob sees that there is an agent and that it ran, and never what it found.
	for _, path := range []string{"/api/v1/tasks/" + a.ID, "/api/v1/tasks/" + a.ID + "/runs", "/api/v1/task-runs/" + r.ID, "/api/v1/task-runs?limit=100", "/api/v1/tasks?limit=100", "/api/v1/tasks/overview"} {
		got := s.bob.Do(t, http.MethodGet, path, nil)
		if got.Status != http.StatusOK {
			t.Errorf("%s answered bob %d %s", path, got.Status, got.Body)
		}
		if strings.Contains(string(got.Body), finding) {
			t.Errorf("%s tells bob what the agent found: %s", path, got.Body)
		}
	}
	if his := s.agent(t, s.bob.Client, a.ID); his.Can.ReadResults.Allowed || his.Can.ReadResults.Code != "not_reader" || his.Can.Run.Allowed || his.LatestResult != nil {
		t.Errorf("the agent as bob reads it: %+v", his)
	}
	var his run
	s.bob.JSON(t, http.MethodGet, "/api/v1/task-runs/"+r.ID, nil, http.StatusOK, &his)
	if his.Status != "succeeded" || his.Result != nil || his.Can.ReadResult.Allowed || his.Can.ReadResult.Code != "not_reader" {
		t.Errorf("the run as bob reads it: %+v", his)
	}
	refused(t, s.bob.Do(t, http.MethodPost, "/api/v1/tasks/"+a.ID+"/runs", nil), http.StatusForbidden, "not_owner")
	refused(t, s.bob.Do(t, http.MethodPost, "/api/v1/tasks/"+a.ID+"/pause", nil), http.StatusForbidden, "not_owner")

	// An admin reads it, so it is bob who may not and not that there is nothing.
	var hers run
	s.ada.JSON(t, http.MethodGet, "/api/v1/task-runs/"+r.ID, nil, http.StatusOK, &hers)
	if hers.Result == nil || hers.Result.Summary != finding+"." {
		t.Errorf("the run as an admin reads it: %+v", hers)
	}
}

// keptInside has an agent on a model outside the network read a customer's address. With no other model to go on with the run stops and whoever manages models hears of it, and with one that runs here it goes on there. The address is in no request the outside model ever had.
func (s *shop) keptInside(t *testing.T) {
	const address = "heron.canary@customers.example"
	readsIt := model.Use("run_query", map[string]any{"source": s.warehouse.Name, "statement": "SELECT email FROM customers"})
	outside, outsideID := s.connectAt(t, "e2e-outside", "external")
	inside, insideID := s.connect(t, "e2e-inside")

	// The rule is the instance's own, so it goes back to what it was. This is registered last to run before the models are gone.
	const path = "/api/v1/models/sensitive-data"
	type rule struct {
		Allowed    string `json:"allowed"`
		Untraced   string `json:"untraced"`
		ContinueOn string `json:"continue_on"`
	}
	var before rule
	s.c.JSON(t, http.MethodGet, path, nil, http.StatusOK, &before)
	t.Cleanup(func() { s.c.JSON(t, http.MethodPut, path, before, http.StatusOK, nil) })
	now := rule{Allowed: "local_private", Untraced: "sensitive"}
	s.c.JSON(t, http.MethodPut, path, now, http.StatusOK, nil)

	a := s.save(t, map[string]any{
		"name": harness.UniqueName("e2e-kept-inside"), "prompt": "Say how the customer can be reached.", "sources": []string{s.warehouse.Name},
		"model_connection_id": outsideID, "trigger": map[string]string{"type": "manual"},
	})
	outside.Script(readsIt)
	var stopped run
	s.alice.JSON(t, http.MethodPost, "/api/v1/tasks/"+a.ID+"/runs", nil, http.StatusAccepted, &stopped)
	harness.Until(t, 2*time.Minute, "the run ending", func() bool {
		s.alice.JSON(t, http.MethodGet, "/api/v1/task-runs/"+stopped.ID, nil, http.StatusOK, &stopped)
		return stopped.FinishedAt != nil
	})
	if stopped.Status != "failed" || stopped.ErrorCode != "sensitive_data" || !strings.Contains(stopped.Error, outside.Name) {
		t.Errorf("with nowhere to go on the run ended %s with the code %q: %s", stopped.Status, stopped.ErrorCode, stopped.Error)
	}
	if strings.Contains(stopped.Error, address) {
		t.Errorf("the reason repeats the data: %s", stopped.Error)
	}
	harness.Until(t, time.Minute, "a notice to someone who manages models", func() bool {
		got := s.ada.Do(t, http.MethodGet, "/api/v1/notifications?limit=100", nil)
		return got.Status == http.StatusOK && strings.Contains(string(got.Body), outside.Name+" was not sent personal or confidential data")
	})

	now.ContinueOn = insideID
	s.c.JSON(t, http.MethodPut, path, now, http.StatusOK, nil)
	outside.Script(readsIt)
	inside.Script(model.Use("submit_result", map[string]any{"outcome": "completed", "summary": "The customer can be reached by email."}))
	if r := s.runNow(t, a.ID); r.ConnectionID != insideID {
		t.Errorf("the run ended on %s, want %s", r.ConnectionID, insideID)
	}
	if had := inside.Sent(); len(had) != 1 || !strings.Contains(had[0].Everything(), address) {
		t.Errorf("the model that runs here had %d requests, want one with the address the query gave", len(had))
	}

	had := outside.Sent()
	if len(had) != 2 {
		t.Errorf("the model outside had %d requests, want the first of each run", len(had))
	}
	for i, one := range had {
		if strings.Contains(one.Everything(), address) {
			t.Errorf("request %d took the address outside: %s", i+1, one.Everything())
		}
	}
}
