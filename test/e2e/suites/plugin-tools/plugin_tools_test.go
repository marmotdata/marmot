//go:build e2e

// Package plugintools takes the tools of pipelines' plugins through Marmots of its own: switching one on, a change that takes two people or one who types a name, a plan that went stale, pausing everything, a plugin too old for chat and MCP, and two servers on one database when the one that runs the tools is killed. The records are checked with `marmot ingest verify-audit-log` at the end. TestContainer does the shortest way through on the Docker image with its default storage, and TestKubernetes takes a real plugin's tools and events through a cluster.
//
// It starts its own servers because a pause and the number of admins hold for a whole Marmot, which other suites share.
package plugintools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/fakes/model"
	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "plugin-tools"), Project: harness.ProjectName("suite-plugin-tools")}

func TestMain(m *testing.M) {
	// Nothing the tests start may find a cluster of the developer's.
	kubeconfig, err := os.CreateTemp("", "kubeconfig")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("KUBECONFIG", kubeconfig.Name())
	code := m.Run()
	_ = os.Remove(kubeconfig.Name())
	fx.Down()
	k3s.Down()
	os.Exit(code)
}

// shop is what every subtest shares.
type shop struct {
	bin, plugins string
	env          []string
	// runs holds the runner's lock at first. Requests go to waits unless a test says otherwise, so what they ask for is passed on.
	runs, waits *server
	// admin is the only one who may approve until ada joins. alice's agent asks for changes, on a model that answers by script.
	admin *harness.Client
	alice *harness.Person
	model *model.Model
	agent string
	// counter is the pipeline whose tools change the number in file.
	counter *harness.Pipeline
	file    string
	ran     []string
}

type option struct {
	Allowed bool     `json:"allowed"`
	Code    string   `json:"code"`
	Needs   []string `json:"needs"`
}

type change struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Status  string `json:"status"`
	Version string `json:"version"`
	Origin  string `json:"origin"`
	Error   string `json:"error"`
	Target  string `json:"target"`
	Plan    struct {
		Before   json.RawMessage `json:"before"`
		After    json.RawMessage `json:"after"`
		Warnings []string        `json:"warnings"`
	} `json:"plan"`
	ConfirmName       string `json:"confirm_name"`
	ApprovalsRequired int    `json:"approvals_required"`
	Approvals         []struct {
		Username string `json:"username"`
	} `json:"approvals"`
	Can struct {
		Approve option `json:"approve"`
		Reject  option `json:"reject"`
		Replan  option `json:"replan"`
	} `json:"can"`
}

type runner struct {
	Status      string `json:"status"`
	Healthy     bool   `json:"healthy"`
	Message     string `json:"message"`
	AuditFaults []any  `json:"audit_faults"`
}

func TestServers(t *testing.T) {
	t.Parallel()
	s := open(t)
	for _, step := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a tool is switched on and served through both servers", s.switchOn},
		{"one admin approves a destructive change by typing its name", s.typedName},
		{"a plan that went stale is planned again", s.stalePlan},
		{"everything is paused and resumed", s.pause},
		{"a plugin too old for chat and MCP is named and runs nothing", s.oldPlugin},
		{"two people approve across the end of the server that ran the tools", s.failover},
		{"the records hold", s.records},
	} {
		// Each goes on from the one before.
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

func open(t *testing.T) *shop {
	target := harness.LoadTarget(t)
	harness.RequireLocal(t, target)
	fx.Up(t)
	dir := t.TempDir()
	s := &shop{bin: target.Bin, plugins: filepath.Join(dir, "plugins"), file: filepath.Join(dir, "counter")}
	if err := os.Mkdir(s.plugins, 0o755); err != nil {
		t.Fatal(err)
	}
	build(t, filepath.Join(s.plugins, "marmot-plugin-e2ecounter"), "counter")
	s.env = append(settings("127.0.0.1", fx.Port(t, "db", 5432), "marmot", newKey(t)), "MARMOT_PLUGINS_DIR="+s.plugins, "MARMOT_PLUGINS_ALLOWED_FILE_PATHS="+s.file)
	s.runs, s.waits = newServer(t, "first", dir, s.env), newServer(t, "second", dir, s.env)
	s.runs.start(t, s.bin)
	s.waits.start(t, s.bin)

	s.admin = signInFirstAdmin(t, s.waits.url)
	// Only admins may use the source of a pipeline until someone lets others.
	s.admin.JSON(t, http.MethodPost, "/api/v1/roles", map[string]any{"name": "analyst", "description": "May query", "permission_keys": []string{"assets:query"}}, http.StatusOK, nil)
	s.alice = s.admin.NewPerson(t, "alice", "user", "analyst")
	models := model.Start(t)
	s.model = models.Model("talker")
	connect(t, s.admin, models.URL)
	s.put(t, 2)
	s.counter = s.admin.CreatePipeline(t, "counter", "e2ecounter", map[string]any{"state_file": s.file})
	return s
}

func (s *shop) put(t *testing.T, n int) {
	t.Helper()
	if err := os.WriteFile(s.file, []byte(fmt.Sprint(n)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// holds checks the counter, which is "" when there is none, and that the plugin ran just what the test saw approved, each once.
func (s *shop) holds(t *testing.T, want string) {
	t.Helper()
	got, err := os.ReadFile(s.file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("the counter is %q, want %q", got, want)
	}
	raw, err := os.ReadFile(s.file + ".ran")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if ran := strings.Fields(strings.ReplaceAll(string(raw), " ", "_")); !slices.Equal(ran, s.ran) {
		t.Fatalf("the plugin ran %q, want %q", ran, s.ran)
	}
}

func (s *shop) expectRan(what string) { s.ran = append(s.ran, what+"_for_user:alice") }

func stateOf(t *testing.T, srv *server, admin *harness.Client) runner {
	t.Helper()
	var now runner
	on(t, srv, admin).JSON(t, http.MethodGet, "/api/v1/local-runner", nil, http.StatusOK, &now)
	return now
}

// switchTools switches a pipeline's tools on.
func switchTools(t *testing.T, admin *harness.Client, pipeline string, tools ...string) {
	t.Helper()
	admin.JSON(t, http.MethodPut, "/api/v1/pipeline-tools/"+pipeline, map[string]any{"tools": tools, "triggers": map[string]any{}}, http.StatusOK, nil)
}

type tool struct {
	Name    string `json:"name"`
	On      bool   `json:"on"`
	Serving bool   `json:"serving"`
}

func toolsOf(t *testing.T, c *harness.Client, pipeline string) []tool {
	t.Helper()
	var now struct {
		Tools []tool `json:"tools"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/pipeline-tools/"+pipeline, nil, http.StatusOK, &now)
	return now.Tools
}

// serving waits until every tool named is on and its runner takes it.
func serving(t *testing.T, c *harness.Client, pipeline string, names ...string) {
	t.Helper()
	harness.Until(t, 90*time.Second, "the runner serving "+strings.Join(names, ", "), func() bool {
		n := 0
		for _, one := range toolsOf(t, c, pipeline) {
			if one.On && one.Serving && slices.Contains(names, one.Name) {
				n++
			}
		}
		return n == len(names)
	})
}

// connect connects the model talker at url and makes it the default for chat and agents.
func connect(t *testing.T, admin *harness.Client, url string) {
	t.Helper()
	id := connectModel(t, admin, url, "talker")
	admin.JSON(t, http.MethodPut, "/api/v1/models/defaults", map[string]string{"chat_model_id": id, "tasks_model_id": id}, http.StatusOK, nil)
}

// connectModel connects a model at url and returns the connection's ID.
func connectModel(t *testing.T, admin *harness.Client, url, name string) string {
	t.Helper()
	var conn struct {
		ID string `json:"id"`
	}
	admin.JSON(t, http.MethodPost, "/api/v1/models", map[string]any{"name": name, "protocol": "openai", "base_url": url, "location": "local", "model": name, "context_tokens": 200000, "api_key": "a-key"}, http.StatusCreated, &conn)
	return conn.ID
}

// asking is what an agent's model does to ask for a change: it reads the counter, asks on the strength of that and says so.
func asking(tool string, params map[string]any) []model.Call {
	return []model.Call{
		{Tool: "observe", Input: map[string]any{"source": "counter", "action": "get_count", "params": map[string]any{}}},
		{Tool: "propose_action", Input: map[string]any{"source": "counter", "action": tool, "params": params, "reason": "The shelf was counted again.", "evidence": []string{"o1"}}},
		{Tool: "submit_result", Input: map[string]any{"outcome": "completed", "summary": "I asked for the change."}},
	}
}

// saveAgent saves an agent for c that may read the counter and ask for the tools named.
func saveAgent(t *testing.T, c *harness.Client, tools ...string) string {
	t.Helper()
	bindings := []map[string]any{{"source": "counter", "action": "get_count"}}
	for _, tool := range tools {
		bindings = append(bindings, map[string]any{"source": "counter", "action": tool})
	}
	var a struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/tasks", map[string]any{"name": "Shelf keeper", "prompt": "Keep the counter right.", "trigger": map[string]string{"type": "manual"}, "actions": bindings}, http.StatusCreated, &a)
	return a.ID
}

// runAgent runs an agent and waits for the run to end.
func runAgent(t *testing.T, c *harness.Client, agent string) string {
	t.Helper()
	var run struct {
		ID         string     `json:"id"`
		Status     string     `json:"status"`
		Error      string     `json:"error"`
		FinishedAt *time.Time `json:"finished_at"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/tasks/"+agent+"/runs", nil, http.StatusAccepted, &run)
	harness.Until(t, 2*time.Minute, "the agent's run ending", func() bool {
		c.JSON(t, http.MethodGet, "/api/v1/task-runs/"+run.ID, nil, http.StatusOK, &run)
		return run.FinishedAt != nil
	})
	if run.Status != "succeeded" {
		t.Fatalf("the agent's run ended %s: %s", run.Status, run.Error)
	}
	return run.ID
}

// asked returns the one change a run asked for, as admin sees it.
func asked(t *testing.T, admin *harness.Client, run, tool string) change {
	t.Helper()
	var list struct {
		Actions []change `json:"actions"`
	}
	admin.JSON(t, http.MethodGet, "/api/v1/actions"+harness.Q("status", "pending", "limit", "100"), nil, http.StatusOK, &list)
	list.Actions = slices.DeleteFunc(list.Actions, func(c change) bool { return c.Origin != "task_run:"+run })
	if len(list.Actions) != 1 || list.Actions[0].Action != tool {
		t.Fatalf("the run asked for %+v, want one %s", list.Actions, tool)
	}
	return look(t, admin, list.Actions[0].ID)
}

func (s *shop) ask(t *testing.T, tool string, params map[string]any) change {
	t.Helper()
	for _, c := range asking(tool, params) {
		s.model.Script(model.Use(c.Tool, c.Input))
	}
	before := len(s.model.Sent())
	run := runAgent(t, s.alice.Client, s.agent)
	if sent := s.model.Sent()[before:]; len(sent) != 3 || !strings.Contains(sent[1].Told(), "The counter is at ") {
		t.Fatalf("the agent did not read the counter: %d requests", len(sent))
	}
	return asked(t, s.admin, run, tool)
}

func look(t *testing.T, c *harness.Client, id string) change {
	t.Helper()
	var out change
	c.JSON(t, http.MethodGet, "/api/v1/actions/"+id, nil, http.StatusOK, &out)
	return out
}

func approve(t *testing.T, c *harness.Client, p change, typed string) change {
	t.Helper()
	var out change
	c.JSON(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/approve", map[string]string{"version": p.Version, "typed": typed}, http.StatusOK, &out)
	return out
}

func succeeded(t *testing.T, c change) {
	t.Helper()
	if c.Status != "succeeded" {
		t.Fatalf("the change is %s: %s", c.Status, c.Error)
	}
}

func refused(t *testing.T, r *harness.Response, status int, code string) {
	t.Helper()
	var e struct {
		Code string `json:"code"`
	}
	r.Decode(t, &e)
	if r.Status != status || e.Code != code {
		t.Fatalf("answered %d %s, want %d %s", r.Status, r.Body, status, code)
	}
}

// useOverMCP asks for a tool of the counter over MCP.
func (s *shop) useOverMCP(t *testing.T, srv *server, args map[string]any) said {
	t.Helper()
	return mcp(t, on(t, srv, s.alice.Client), "run_action", args)
}

var (
	readCount = map[string]any{"pipeline": "counter", "tool": "get_count"}
	putOne    = map[string]any{"pipeline": "counter", "tool": "put_count", "params": map[string]any{"count": 1}}
)

func (s *shop) switchOn(t *testing.T) {
	path := "/api/v1/pipeline-tools/" + s.counter.ID
	before := toolsOf(t, s.admin, s.counter.ID)
	if len(before) != 3 {
		t.Fatalf("the pipeline has %+v, want three tools", before)
	}
	for _, one := range before {
		if one.On || one.Serving {
			t.Errorf("before anyone switched it on: %+v", one)
		}
	}
	for _, srv := range []*server{s.runs, s.waits} {
		if now := stateOf(t, srv, s.admin); now.Status != "idle" {
			t.Errorf("with no tool on, the runner on %s is %s", srv.name, now.Status)
		}
	}
	if got := s.useOverMCP(t, s.waits, readCount); !got.failed || !strings.Contains(got.text, "administrator can switch it on") {
		t.Errorf("a tool that is off answered: %s", got.text)
	}
	if got := s.alice.Do(t, http.MethodPut, path, map[string]any{"tools": []string{"put_count"}, "triggers": map[string]any{}}); got.Status != http.StatusForbidden {
		t.Errorf("alice switching a tool on was answered %d %s", got.Status, got.Body)
	}

	switchTools(t, s.admin, s.counter.ID, "get_count", "put_count", "drop_counter")
	serving(t, s.admin, s.counter.ID, "get_count", "put_count", "drop_counter")
	if stateOf(t, s.waits, s.admin).Status == "leading" {
		s.runs, s.waits = s.waits, s.runs
		s.admin, s.alice.Client = on(t, s.waits, s.admin), on(t, s.waits, s.alice.Client)
	}
	if now := stateOf(t, s.runs, s.admin); now.Status != "leading" || !now.Healthy {
		t.Fatalf("no server runs the tools: %+v", now)
	}
	if now := stateOf(t, s.waits, s.admin); now.Status != "waiting_for_lock" {
		t.Fatalf("the other server is %+v", now)
	}
	s.agent = saveAgent(t, s.alice.Client, "put_count", "drop_counter")
	s.holds(t, "2")
}

func (s *shop) typedName(t *testing.T) {
	p := s.ask(t, "drop_counter", nil)
	if p.ConfirmName != "shelf/counter" || !slices.Equal(p.Can.Approve.Needs, []string{"confirm_name"}) || p.ApprovalsRequired != 1 {
		t.Fatalf("what a sole admin has to do: %+v", p)
	}
	for _, typed := range []string{"", "Shelf/Counter", "shelf", "counter"} {
		refused(t, s.admin.Do(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/approve", map[string]string{"version": p.Version, "typed": typed}), http.StatusUnprocessableEntity, "confirm_name")
	}
	if got := s.alice.Do(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/approve", map[string]string{"version": p.Version, "typed": "shelf/counter"}); got.Status != http.StatusNotFound && got.Status != http.StatusForbidden {
		t.Fatalf("alice approving what she asked for was answered %d %s", got.Status, got.Body)
	}
	s.holds(t, "2")
	// This server does not run the tools, so it passes the change on to the one that does.
	succeeded(t, approve(t, s.admin, p, "shelf/counter"))
	s.expectRan("drop_counter")
	s.holds(t, "")
	s.put(t, 5)
}

func (s *shop) stalePlan(t *testing.T) {
	p := s.ask(t, "put_count", map[string]any{"count": 6})
	// Somebody else changes it after it was planned.
	s.put(t, 9)
	got := approve(t, s.admin, p, "")
	if got.Status != "stale" || !got.Can.Replan.Allowed {
		t.Fatalf("a change planned from 5 on a counter at 9: %+v", got)
	}
	s.holds(t, "9")

	var again change
	s.admin.JSON(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/replan", nil, http.StatusOK, &again)
	if again.Status != "pending" || again.Version == p.Version || len(again.Approvals) != 0 {
		t.Fatalf("planned again: %+v", again)
	}
	// Whoever still looks at the first plan approves nothing.
	refused(t, s.admin.Do(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/approve", map[string]string{"version": p.Version}), http.StatusConflict, "plan_changed")
	s.holds(t, "9")
	succeeded(t, approve(t, on(t, s.runs, s.admin), again, ""))
	s.expectRan("put_count_6")
	s.holds(t, "6")
}

func (s *shop) pause(t *testing.T) {
	p := s.ask(t, "put_count", map[string]any{"count": 7})
	set := func(paused bool) {
		t.Helper()
		var now struct {
			Paused bool `json:"paused"`
		}
		s.admin.JSON(t, http.MethodPut, "/api/v1/actions/settings", map[string]any{"paused": paused, "reason": "an incident"}, http.StatusOK, &now)
		if now.Paused != paused {
			t.Fatalf("paused is %v, want %v", now.Paused, paused)
		}
	}
	set(true)
	for _, srv := range []*server{s.runs, s.waits} {
		refused(t, on(t, srv, s.admin).Do(t, http.MethodPost, "/api/v1/actions/"+p.ID+"/approve", map[string]string{"version": p.Version}), http.StatusConflict, "paused")
		if got := s.useOverMCP(t, srv, readCount); !got.failed || !strings.Contains(got.text, "administrator can let them run again") {
			t.Errorf("a read while everything is paused, through %s: %s", srv.name, got.text)
		}
	}
	if now := look(t, s.admin, p.ID); now.Status != "pending" || now.Can.Approve.Code != "paused" || !now.Can.Reject.Allowed {
		t.Errorf("a waiting change while everything is paused: %+v", now)
	}
	s.holds(t, "6")
	set(false)
	succeeded(t, approve(t, s.admin, p, ""))
	s.expectRan("put_count_7")
	s.holds(t, "7")
}

func (s *shop) oldPlugin(t *testing.T) {
	const want = `The "Counter" plugin of pipeline "counter" runs its tools only for agents`
	for _, args := range []map[string]any{readCount, putOne} {
		for _, srv := range []*server{s.runs, s.waits} {
			if got := s.useOverMCP(t, srv, args); !got.failed || !strings.Contains(got.text, want) {
				t.Errorf("%s over MCP, through %s: %s", args["tool"], srv.name, got.text)
			}
		}
		before := len(s.model.Sent())
		s.model.Script(model.Use("run_action", args), model.Say("Only an agent can run it."))
		if got := s.alice.Do(t, http.MethodPost, "/api/v1/assistant/messages", map[string]string{"text": "What does the counter say, and could it be 1?"}); got.Status != http.StatusOK {
			t.Fatalf("the chat was answered %d %s", got.Status, got.Body)
		}
		sent := s.model.Sent()[before:]
		if len(sent) != 2 || !sent[0].Offers("run_action") {
			t.Fatalf("the chat's model had %d requests, want two with run_action on offer", len(sent))
		}
		if told := sent[1].Told(); !strings.Contains(told, want) {
			t.Errorf("%s in chat, the model was told: %s", args["tool"], told)
		}
	}
	var list struct {
		Total int `json:"total"`
	}
	s.admin.JSON(t, http.MethodGet, "/api/v1/actions"+harness.Q("status", "pending"), nil, http.StatusOK, &list)
	if list.Total != 0 {
		t.Errorf("%d changes wait for approval, want none", list.Total)
	}
	s.holds(t, "7")
}

func (s *shop) failover(t *testing.T) {
	ada := s.admin.NewPerson(t, "ada", "admin")
	drop := s.ask(t, "drop_counter", nil)
	if drop.ApprovalsRequired != 2 || drop.ConfirmName != "" {
		t.Fatalf("a destructive change with two admins: %+v", drop)
	}
	waiting := s.ask(t, "put_count", map[string]any{"count": 3})
	half := approve(t, s.admin, drop, "")
	if half.Status != "approving" || len(half.Approvals) != 1 {
		t.Fatalf("after the first of two approvals: %+v", half)
	}
	refused(t, s.admin.Do(t, http.MethodPost, "/api/v1/actions/"+drop.ID+"/approve", map[string]string{"version": drop.Version}), http.StatusConflict, "already_approved")
	s.holds(t, "7")

	killed := time.Now()
	s.runs.kill(t)
	// Nothing takes over in the first 15 seconds, so that the tools never run in two places.
	if got := s.admin.Do(t, http.MethodPost, "/api/v1/actions/"+waiting.ID+"/replan", nil); got.Status == http.StatusOK {
		t.Errorf("a change was planned with no runner: %s", got.Body)
	}
	harness.Until(t, time.Minute, "the other server running the tools", func() bool {
		now := stateOf(t, s.waits, s.admin)
		return now.Status == "leading" && now.Healthy
	})
	took := time.Since(killed)
	t.Logf("the other server took over after %s", took.Round(100*time.Millisecond))
	if took < 15*time.Second {
		t.Errorf("the other server took over after %s, before the first one's runner was sure to be gone", took)
	}
	serving(t, s.admin, s.counter.ID, "put_count", "drop_counter")

	// The first approval still counts, and the change that waited can be decided.
	done := approve(t, ada.Client, look(t, ada.Client, drop.ID), "")
	succeeded(t, done)
	if len(done.Approvals) != 2 {
		t.Errorf("the change ran on %+v, want two approvals", done.Approvals)
	}
	s.expectRan("drop_counter")
	s.holds(t, "")
	s.put(t, 7)
	succeeded(t, approve(t, ada.Client, waiting, ""))
	s.expectRan("put_count_3")
	s.holds(t, "3")

	// Back again, the first server waits its turn and passes requests on.
	s.runs.start(t, s.bin)
	harness.Until(t, 30*time.Second, "the server that came back waiting for the lock", func() bool { return stateOf(t, s.runs, s.admin).Status == "waiting_for_lock" })
	if now := stateOf(t, s.waits, s.admin); now.Status != "leading" || !now.Healthy || len(now.AuditFaults) != 0 {
		t.Errorf("the server that took over is %+v", now)
	}
	succeeded(t, approve(t, on(t, s.runs, s.admin), s.ask(t, "put_count", map[string]any{"count": 4}), ""))
	s.expectRan("put_count_4")
	s.holds(t, "4")
}

func (s *shop) records(t *testing.T) {
	lines, files := verifyRecords(t, s.bin, s.plugins, s.env, s.admin, s.runs, s.waits)
	// Each server that ran the tools wrote a file, and each call it was sent a line, so there are more lines than changes that ran.
	if files < 2 || lines <= len(s.ran) {
		t.Errorf("%d lines in %d files for %d changes run on two servers", lines, files, len(s.ran))
	}
}

// verifyRecords checks the change log through each server and the runner's audit log on disk, and that an edited copy of the latter does not pass. It returns how many lines and files the audit log has.
func verifyRecords(t *testing.T, bin, plugins string, env []string, admin *harness.Client, servers ...*server) (lines, files int) {
	t.Helper()
	for _, srv := range servers {
		var log struct {
			Valid   bool   `json:"valid"`
			Entries int    `json:"entries"`
			Problem string `json:"problem"`
		}
		on(t, srv, admin).JSON(t, http.MethodGet, "/api/v1/actions/log/verify", nil, http.StatusOK, &log)
		if !log.Valid || log.Entries == 0 {
			t.Errorf("the change log, asked of %s: %+v", srv.name, log)
		}
	}

	audit := filepath.Join(plugins, "audit")
	verify := func(dir string) (string, error) {
		cmd := exec.Command(bin, "ingest", "verify-audit-log", dir, "--with-database")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := verify(audit)
	if err != nil {
		t.Fatalf("the runner's audit log does not hold: %v\n%s", err, out)
	}
	if i := strings.Index(out, " lines in "); i < 0 {
		t.Fatalf("the check said %q", out)
	} else if _, err := fmt.Sscanf(out[strings.LastIndex(out[:i], "\n")+1:], "%d lines in %d files checked", &lines, &files); err != nil {
		t.Fatalf("the check said %q: %v", out, err)
	}

	// A copy with one name changed does not hold, so the check above says something.
	forged := filepath.Join(t.TempDir(), "audit")
	if err := os.CopyFS(forged, os.DirFS(audit)); err != nil {
		t.Fatal(err)
	}
	edited := 0
	names, _ := filepath.Glob(filepath.Join(forged, "*"))
	for _, name := range names {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if changed := strings.Replace(string(raw), "user:alice", "user:mallory", 1); edited == 0 && changed != string(raw) {
			if err := os.WriteFile(name, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}
			edited++
		}
	}
	if edited == 0 {
		t.Fatal("no audit file names alice")
	}
	if out, err := verify(forged); err == nil {
		t.Errorf("an edited audit log passed the check: %s", out)
	}
	return lines, files
}
