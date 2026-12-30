package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/core/tasks/taskstest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// --- fakes ---

type scripted struct {
	mu      sync.Mutex
	replies []func(llm.Turn) *llm.Reply
	turns   []llm.Turn
	// err, when set, is what every call returns instead of a reply
	err error
	// before, when set, is called with the number of each call before it is answered
	before func(n int)
}

func (m *scripted) Name() string                                 { return "scripted" }
func (m *scripted) Start(string, []llm.ToolDef) llm.Conversation { return m }
func (m *scripted) Chat(string, string, []llm.ToolDef, json.RawMessage) (llm.Chat, error) {
	return m, nil
}
func (m *scripted) SendStream(ctx context.Context, turn llm.Turn, _ func(string)) (*llm.Reply, error) {
	return m.Send(ctx, turn)
}
func (m *scripted) History() (json.RawMessage, error) {
	return nil, errors.New("tasks never store a history")
}
func (m *scripted) TrimResults(func(llm.PastResult) (string, bool)) {}
func (m *scripted) Send(ctx context.Context, turn llm.Turn) (*llm.Reply, error) {
	m.mu.Lock()
	m.turns = append(m.turns, turn)
	n, before := len(m.turns), m.before
	m.mu.Unlock()
	if before != nil {
		before(n)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	if n > len(m.replies) {
		return nil, errors.New("script exhausted")
	}
	return m.replies[n-1](turn), nil
}

func toolCall(id, name string, input any) llm.ToolCall {
	raw, _ := json.Marshal(input)
	return llm.ToolCall{ID: id, Name: name, Input: raw}
}

func reply(calls ...llm.ToolCall) func(llm.Turn) *llm.Reply {
	return func(llm.Turn) *llm.Reply {
		return &llm.Reply{Calls: calls, Stop: llm.StopToolUse, Usage: llm.TokenUsage{Input: 100, Output: 10}}
	}
}

type fakeQueries struct {
	mu         sync.Mutex
	principals []auth.Principal
	inputs     []dataquery.QueryInput
	clients    []string
	deny       bool
	// served are sources a runner serves, visible to the run-as principal.
	served []string
	// result, when set, is what every query returns.
	result *dataquery.QueryResult
	// err, when set, is why every query fails, and tables are what every source lists.
	err    error
	tables []dataquery.SourceTable
}

func (f *fakeQueries) Query(_ context.Context, p auth.Principal, in dataquery.QueryInput, client string) (*dataquery.QueryResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.principals = append(f.principals, p)
	f.inputs = append(f.inputs, in)
	f.clients = append(f.clients, client)
	id := fmt.Sprintf("00000000-0000-0000-0000-%012d", len(f.inputs))
	if f.deny {
		return nil, &dataquery.DeniedError{Refusal: dataquery.Refusal{QueryID: id, Reason: "assets:query is needed on orders"}}
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.result != nil {
		out := *f.result
		out.QueryID = id
		return &out, nil
	}
	return &dataquery.QueryResult{QueryID: id, Columns: []dataquery.QueryColumn{{Name: "orders", Type: "bigint"}}, Rows: [][]any{{int64(1284)}}}, nil
}

func (f *fakeQueries) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	out := []*dataquery.Source{{Name: "warehouse", PluginID: "postgresql"}, {Name: "hr", PluginID: "postgresql"}}
	for _, name := range f.served {
		out = append(out, &dataquery.Source{Name: name, PluginID: "kubernetes"})
	}
	return out, len(out), nil
}

func (f *fakeQueries) ListSourceTables(context.Context, auth.Principal, string, string, int) ([]dataquery.SourceTable, error) {
	return slices.Clone(f.tables), nil
}

type fakeCatalog struct {
	filters []asset.SearchFilter
	assets  map[string]*asset.Asset
}

func (f *fakeCatalog) Search(_ context.Context, filter asset.SearchFilter, _ bool) ([]*asset.Asset, int, asset.AvailableFilters, error) {
	f.filters = append(f.filters, filter)
	return nil, 0, asset.AvailableFilters{}, nil
}

func (f *fakeCatalog) GetByMRN(_ context.Context, mrn string) (*asset.Asset, error) {
	if a, ok := f.assets[mrn]; ok {
		return a, nil
	}
	return nil, asset.ErrAssetNotFound
}

func (f *fakeCatalog) GetTermsOf(context.Context, []string) (map[string][]asset.AssetTerm, error) {
	return nil, nil
}

func (f *fakeCatalog) GetByIDs(_ context.Context, ids []string) (out []*asset.Asset, err error) {
	for _, a := range f.assets {
		if slices.Contains(ids, a.ID) {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *fakeCatalog) GetTerms(context.Context, string) ([]asset.AssetTerm, error) { return nil, nil }

// fakeAccess is the access of an instance on roles, except that everyone may do what perms say, written "resource:action". It counts how often it is asked and how many searches were narrowed.
type fakeAccess struct {
	*FlatAccess
	mu       sync.Mutex
	resolved []RunAs
	narrowed int
	perms    []string
}

func newFakeAccess(users Users, accounts ServiceAccounts, perms ...string) *fakeAccess {
	return &fakeAccess{FlatAccess: NewFlatAccess(users, accounts, isSystem), perms: perms}
}

func (f *fakeAccess) Resolve(ctx context.Context, runAs RunAs) (Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, runAs)
	id, err := f.FlatAccess.Resolve(ctx, runAs)
	if err != nil {
		return nil, err
	}
	return countedIdentity{identityWith(id.Principal(), f.perms...), f}, nil
}

type countedIdentity struct {
	Identity
	access *fakeAccess
}

func (i countedIdentity) NarrowSearch(f *asset.SearchFilter) bool {
	i.access.mu.Lock()
	i.access.narrowed++
	i.access.mu.Unlock()
	return i.Identity.NarrowSearch(f)
}

// permitted is a principal whose permissions are replaced by perms.
type permitted struct {
	auth.Principal
	perms []string
}

func (p permitted) IsAdmin() bool { return false }
func (p permitted) HasPermission(resource, action string) bool {
	return slices.Contains(p.perms, resource+":"+action)
}

func identityWith(p auth.Principal, perms ...string) Identity {
	return flatIdentity{principal: permitted{p, perms}}
}

// fakeModels finds one connection named "scripted", the default for everything, or err. byID are others a task may be given. A run and a draft go through the real gate, under rule, which lets everything through unless a test sets it.
type fakeModels struct {
	model llm.ChatModel
	// contextTokens is the window of the default connection.
	contextTokens int
	byID          map[string]*modelconn.Resolved
	err           error
	mu            sync.Mutex
	purposes      []modelconn.Purpose
	// db holds the ledger the gate writes to. With none a call is not counted.
	db         *pgxpool.Pool
	rule       modelconn.SensitiveData
	classifier sensitivity.Classifier
	// planning is the default planning connection.
	planning string
}

func (f *fakeModels) Resolve(_ context.Context, p modelconn.Purpose, id string) (*modelconn.Resolved, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purposes = append(f.purposes, p)
	if m, ok := f.byID[id]; ok {
		return m, nil
	}
	if id != "" && id != defaultConnection {
		return nil, fmt.Errorf("connection %s: %w", id, modelconn.ErrNotFound)
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.standard(), nil
}

const defaultConnection = "conn-default"

func (f *fakeModels) standard() *modelconn.Resolved {
	return &modelconn.Resolved{Model: f.model, Connection: modelconn.Connection{ID: defaultConnection, Name: "Default model", Model: f.model.Name(), ContextTokens: f.contextTokens}}
}

// real is the service these connections would make, as they are now.
func (f *fakeModels) real() *modelconn.Service {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := maps.Clone(f.byID)
	if all == nil {
		all = map[string]*modelconn.Resolved{}
	}
	if _, ok := all[defaultConnection]; !ok && f.err == nil {
		all[defaultConnection] = f.standard()
	}
	return taskstest.Connected(f.db, taskstest.Settings{
		Rule: f.rule, Classifier: f.classifier, Defaults: modelconn.Defaults{ChatModelID: defaultConnection, TasksModelID: defaultConnection, PlanningModelID: f.planning},
	}, slices.Collect(maps.Values(all))...)
}

func (f *fakeModels) Open(ctx context.Context, o modelconn.Opening) (modelconn.Session, error) {
	return f.real().Open(ctx, o)
}

func (f *fakeModels) ForAgent(ctx context.Context, run, planning, fallback string) (modelconn.AgentModels, error) {
	return f.real().ForAgent(ctx, run, planning, fallback)
}

func (f *fakeModels) MayHave(ctx context.Context, id string, h sensitivity.Held) bool {
	return f.real().MayHave(ctx, id, h)
}

// fakeReporter keeps what it was told.
type fakeReporter struct {
	mu       sync.Mutex
	runs     []*Run
	tasks    []*Task
	titles   []string
	messages []string
}

func (f *fakeReporter) RunFinished(_ context.Context, t *Task, r *Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs, f.tasks = append(f.runs, r), append(f.tasks, t)
}

func (f *fakeReporter) NeedsYou(_ context.Context, _ *Task, title, message string, _ map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titles, f.messages = append(f.titles, title), append(f.messages, message)
}

// reader may read every task's results through a role, and stranger none: neither owns a task here.
var (
	reader   = asUser(person("6f1c1c1e-0000-4000-8000-00000000000a", [2]string{"tasks", "read"}))
	stranger = asUser(person("6f1c1c1e-0000-4000-8000-00000000000b", [2]string{"tasks", "view"}))
)

// --- harness ---

type harness struct {
	svc     *Service
	model   *scripted
	models  *fakeModels
	report  *fakeReporter
	queries *fakeQueries
	catalog *fakeCatalog
	access  *fakeAccess
	users   *fakeUsers
	robots  *fakeAccounts
	alice   Actor
}

// harnessed holds the tests that have a harness, each once, and slots bounds how many run at a time: each has a database of its own, and creating them one after another took minutes.
var (
	harnessed sync.Map
	slots     = make(chan struct{}, 4)
)

func newHarness(t *testing.T) *harness {
	t.Helper()
	if _, again := harnessed.LoadOrStore(t, true); !again {
		t.Parallel()
		slots <- struct{}{}
		t.Cleanup(func() { <-slots })
	}
	pool := pgtest.TempDB(t)
	alice := &user.User{ID: "6f1c1c1e-0000-4000-8000-000000000001", Username: "alice", Active: true, Roles: asRole("user")}
	users := &fakeUsers{byID: map[string]*user.User{alice.ID: alice}}
	robots := &fakeAccounts{byID: map[string]*serviceaccount.ServiceAccount{}}
	h := &harness{
		report:  &fakeReporter{},
		robots:  robots,
		model:   &scripted{},
		queries: &fakeQueries{},
		catalog: &fakeCatalog{},
		access:  newFakeAccess(users, robots, "assets:view", "assets:query"),
		users:   users,
		alice:   Actor{Principal: auth.NewUserPrincipal(alice)},
	}
	h.models = &fakeModels{model: h.model, contextTokens: 200000, db: pool}
	insertUser(t, pool, alice)
	h.svc = NewService(Config{
		Defaults:          Limits{MaxSteps: 10, MaxQueries: 5, MaxRows: 100, MaxTokens: 100000, TimeoutSeconds: 60},
		Ceilings:          Limits{MaxSteps: 50, MaxQueries: 50, MaxRows: 1000, MaxTokens: 2000000, TimeoutSeconds: 1800},
		MaxConcurrentRuns: 1,
	}, Deps{
		DB: pool, Models: h.models, Queries: h.queries, Catalog: h.catalog, Access: h.access,
		ServiceAccounts: h.robots, Reporter: h.report,
	})
	return h
}

// addUser adds a person who can sign in, to the database too since tasks name their owner.
func (h *harness) addUser(t *testing.T, u *user.User) {
	t.Helper()
	h.users.byID[u.ID] = u
	insertUser(t, h.svc.store.db, u)
}

// addAccount adds a service account, to the database too since tasks name their owner.
func (h *harness) addAccount(t *testing.T, sa *serviceaccount.ServiceAccount) {
	t.Helper()
	h.robots.byID[sa.ID] = sa
	if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO service_accounts (id, name) VALUES ($1, $2)`, sa.ID, sa.Name); err != nil {
		t.Fatal(err)
	}
}

// asRole is the built-in user or admin role, as a signed-in person's principal carries it.
func asRole(name string) []user.Role {
	r := user.Role{Name: name}
	if name == "user" {
		r.Permissions = []user.Permission{{ResourceType: "tool", Action: "use"}, {ResourceType: "tool", Action: "approve"}, {ResourceType: "assets", Action: "view"}}
	}
	return []user.Role{r}
}

// insertUser adds u with the roles it carries.
func insertUser(t *testing.T, db *pgxpool.Pool, u *user.User) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `INSERT INTO users (id, username, name) VALUES ($1, $2, $2)`, u.ID, u.Username); err != nil {
		t.Fatal(err)
	}
	for _, r := range u.Roles {
		if _, err := db.Exec(t.Context(), `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = $2`, u.ID, r.Name); err != nil {
			t.Fatal(err)
		}
	}
}

// runOne claims the next due run and runs it to the end.
func (h *harness) runOne(t *testing.T) *Run {
	t.Helper()
	ctx := t.Context()
	claimed, err := h.svc.store.claimRun(ctx, h.svc.replica, h.svc.cfg.MaxConcurrentRuns)
	if err != nil || claimed == nil {
		t.Fatalf("claiming: %v %v", claimed, err)
	}
	h.svc.execute(ctx, claimed)
	run, err := h.svc.GetRun(ctx, claimed.ID, reader)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func ordersTask() Input {
	return Input{
		Name:    "orders",
		Prompt:  "How many orders are there?",
		Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1"},
		Sources: []string{"warehouse"},
	}
}

// --- tests ---

func TestRunEndToEnd(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	if task.RunAs != (RunAs{Type: RunAsUser, ID: "6f1c1c1e-0000-4000-8000-000000000001", Name: "alice"}) {
		t.Fatalf("runs as its creator: %+v", task.RunAs)
	}

	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(*) AS orders FROM orders"})),
		reply(toolCall("c2", "submit_result", map[string]any{
			"outcome": "completed",
			"summary": "There are {{n}} orders.",
			"figures": []map[string]any{{"id": "n", "label": "Orders", "query": "q1", "row": 1, "column": "orders"}},
		})),
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := h.runOne(t)

	if run.Status != StatusSucceeded {
		t.Fatalf("status %s: %s %s", run.Status, run.ErrorCode, run.Error)
	}
	if run.Result == nil || run.Result.Summary != "There are 1,284 orders." && run.Result.Summary != "There are 1284 orders." {
		t.Fatalf("result: %+v", run.Result)
	}
	if fig := run.Result.Figures[0]; fig.QueryID != "00000000-0000-0000-0000-000000000001" {
		t.Errorf("a figure names the governed query it came from: %+v", fig)
	}
	if run.RunAs.Name != "alice" || run.Model != "scripted" || run.Usage.Steps != 2 || run.Usage.Queries != 1 {
		t.Errorf("run record: %+v", run)
	}
	if st := firstTool(run.Steps); st == nil || st.QueryID == "" {
		t.Errorf("the query step carries its audit id: %+v", run.Steps)
	}

	// The query went through the governed service as alice, marked as a task.
	if p := h.queries.principals[0]; p.Type() != auth.PrincipalTypeUser || p.ID() != task.RunAs.ID {
		t.Errorf("query principal: %s %s", p.Type(), p.ID())
	}
	if h.queries.clients[0] != ClientTask || h.queries.inputs[0].Agent != "task:orders" {
		t.Errorf("query marked as a task: %q %q", h.queries.clients[0], h.queries.inputs[0].Agent)
	}
	if origin := h.queries.inputs[0].Origin; origin != "task_run:"+run.ID {
		t.Errorf("the query names the run that made it as its origin: %q, run %s", origin, run.ID)
	}

	// Without tasks:read the run has no result and no steps.
	bare, err := h.svc.GetRun(ctx, run.ID, stranger)
	if err != nil || bare.Result != nil || bare.Steps != nil {
		t.Errorf("redacted run: %+v %v", bare, err)
	}
}

func TestSourcesOutsideTheTaskAreRefused(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "run_query", map[string]any{"source": "hr", "statement": "SELECT salary FROM people"})),
		reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "The hr source is not available to this task."})),
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := h.runOne(t)
	if len(h.queries.inputs) != 0 {
		t.Fatal("a source outside the task never reaches the query service")
	}
	if st := firstTool(run.Steps); st == nil || st.Status != string(agent.StepDenied) {
		t.Errorf("step: %+v", st)
	}
}

func TestGovernedDenialReachesTheRecord(t *testing.T) {
	h := newHarness(t)
	h.queries.deny = true
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT 1"})),
		reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Access to orders is needed."})),
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := h.runOne(t)
	st := firstTool(run.Steps)
	if st == nil || st.Status != string(agent.StepDenied) || st.QueryID == "" {
		t.Errorf("a refused query is recorded as denied with its audit id: %+v", st)
	}
}

func TestGrantsAreResolvedOnEveryCall(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "search_catalog", map[string]any{"query": "orders"})),
		reply(toolCall("c2", "search_catalog", map[string]any{"query": "orders"})),
		reply(toolCall("c3", "submit_result", map[string]any{"outcome": "completed", "summary": "Nothing found."})),
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	before, narrowed := len(h.access.resolved), h.access.narrowed
	h.runOne(t)
	// One resolution at the start of the run, one each for listing the sources and the one source's tables for the agent's map, and one per tool call.
	if got := len(h.access.resolved) - before; got != 5 {
		t.Errorf("resolutions: %d", got)
	}
	if n := len(h.catalog.filters); n == 0 || h.access.narrowed-narrowed < n {
		t.Errorf("a catalog search is always narrowed: %d searches, %d narrowed", n, h.access.narrowed-narrowed)
	}
}

func TestRunAsGoneFailsAndPauses(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	h.users.byID["6f1c1c1e-0000-4000-8000-000000000001"].Active = false
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := h.runOne(t)
	if run.Status != StatusFailed || run.ErrorCode != CodeRunAsUnavailable {
		t.Fatalf("run: %s %s", run.Status, run.ErrorCode)
	}
	if len(h.model.turns) != 0 {
		t.Error("the model is never called")
	}
	got, _ := h.svc.Get(ctx, task.ID)
	if got.Enabled || got.DisabledReason == "" {
		t.Errorf("task paused with a reason: %+v", got)
	}
	// Saving the task again re-owns it and clears the reason.
	h.users.byID["6f1c1c1e-0000-4000-8000-000000000001"].Active = true
	in := ordersTask()
	enabled := true
	in.Enabled = &enabled
	updated, err := h.svc.Update(ctx, h.alice, task.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if updated.DisabledReason != "" || !updated.Enabled {
		t.Errorf("updated: %+v", updated)
	}
}

func TestOnlyUsersAndServiceAccountsOwnTasks(t *testing.T) {
	h := newHarness(t)
	anon := Actor{Principal: auth.NewUserPrincipal(&user.User{ID: "x", Username: "anonymous", Active: true})}
	if _, err := h.svc.Create(t.Context(), anon, ordersTask()); !errors.Is(err, ErrRunAsNotAllowed) {
		t.Errorf("anonymous: %v", err)
	}
	in := ordersTask()
	in.RunAsServiceAccountID = "sa"
	if _, err := h.svc.Create(t.Context(), h.alice, in); !errors.Is(err, ErrServiceAccountForbidden) {
		t.Errorf("naming a service account needs serviceAccount:manage: %v", err)
	}
}

func TestNameIsUnique(t *testing.T) {
	h := newHarness(t)
	if _, err := h.svc.Create(t.Context(), h.alice, ordersTask()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Create(t.Context(), h.alice, ordersTask()); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("duplicate: %v", err)
	}
}

// A task nobody named takes its prompt's first line, and asking the same question again numbers the name rather than failing.
func TestUnnamedTasksAreNamedAfterTheirPrompt(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.Name = ""
	in.Prompt = "  How many orders came in yesterday?\nSplit them by region."
	var names []string
	for range 3 {
		task, err := h.svc.Create(ctx, h.alice, in)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, task.Name)
	}
	want := []string{"How many orders came in yesterday?", "How many orders came in yesterday? (2)", "How many orders came in yesterday? (3)"}
	if !slices.Equal(names, want) {
		t.Errorf("names = %q", names)
	}
	// A name someone chose is theirs to fix, not numbered behind their back.
	in.Name = names[0]
	if _, err := h.svc.Create(ctx, h.alice, in); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("a chosen duplicate: %v", err)
	}
	if long := nameFromPrompt(strings.Repeat("word ", 40)); utf8.RuneCountInString(long) > autoNameRunes+1 || !strings.HasSuffix(long, "…") {
		t.Errorf("a long prompt's name: %q", long)
	}
}

// Renaming changes the name and nothing else: the task keeps running as its owner. An update without a name keeps the name it had.
func TestRenameKeepsTheOwner(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := h.svc.Rename(ctx, h.alice, task.ID, "  Weekly orders  ")
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Name != "Weekly orders" || renamed.RunAs != task.RunAs || renamed.UpdatedBy != task.UpdatedBy {
		t.Errorf("renamed: %+v", renamed)
	}
	other := ordersTask()
	other.Name = "stock"
	if _, err := h.svc.Create(ctx, h.alice, other); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, "STOCK"); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("renaming onto a taken name: %v", err)
	}
	var verr *ValidationError
	if _, err := h.svc.Rename(ctx, h.alice, task.ID, " "); !errors.As(err, &verr) {
		t.Errorf("an empty name: %v", err)
	}
	if _, err := h.svc.Rename(ctx, h.alice, "00000000-0000-4000-8000-000000000000", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("renaming a missing task: %v", err)
	}
	in := ordersTask()
	in.Name = ""
	updated, err := h.svc.Update(ctx, h.alice, task.ID, in)
	if err != nil || updated.Name != "Weekly orders" {
		t.Errorf("an update without a name: %v %+v", err, updated)
	}
}

// The overview shows one person's runs in progress and what runs next, soonest first and then what waits for events, and never someone else's.
func TestOverviewIsOnePersonsState(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	bob := &user.User{ID: "6f1c1c1e-0000-4000-8000-000000000002", Username: "bob", Active: true}
	h.addUser(t, bob)
	bobActor := Actor{Principal: auth.NewUserPrincipal(bob)}

	weekly := ordersTask()
	weekly.Name = "weekly"
	daily := ordersTask()
	daily.Name, daily.Trigger = "daily", Trigger{Type: TriggerSchedule, Cron: "0 * * * *"}
	onData := ordersTask()
	onData.Name, onData.Trigger = "on data", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}}}
	asked := ordersTask()
	asked.Name, asked.Trigger = "asked", Trigger{Type: TriggerManual}
	var askedTask *Task
	for _, in := range []Input{weekly, daily, onData, asked} {
		task, err := h.svc.Create(ctx, h.alice, in)
		if err != nil {
			t.Fatal(err)
		}
		if in.Name == "asked" {
			askedTask = task
		}
	}
	bobs := ordersTask()
	bobs.Name = "bobs"
	if _, err := h.svc.Create(ctx, bobActor, bobs); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, askedTask.ID); err != nil {
		t.Fatal(err)
	}

	o, err := h.svc.Overview(ctx, OwnerOf(h.alice), reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	var next []string
	for _, n := range o.Upcoming {
		next = append(next, n.TaskName)
	}
	if !slices.Equal(next, []string{"daily", "weekly", "on data"}) {
		t.Errorf("upcoming = %v", next)
	}
	if len(o.Running) != 1 || o.Running[0].TaskName != "asked" || o.Running[0].Status != StatusPending {
		t.Errorf("running = %+v", o.Running)
	}
	if o.Usage.MonthResetsAt.Day() != 1 || o.Usage.RunsPerDay != 0 {
		t.Errorf("usage = %+v", o.Usage)
	}

	theirs, err := h.svc.Overview(ctx, OwnerOf(bobActor), reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(theirs.Running) != 0 || len(theirs.Upcoming) != 1 || theirs.Upcoming[0].TaskName != "bobs" {
		t.Errorf("bob's overview: %+v", theirs)
	}
}

func TestPlanCaps(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.svc.cfg.Plan = PlanLimits{Tasks: 1, RunsPerDay: 1}
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	in := ordersTask()
	in.Name = "second"
	var le *limitspkg.ErrLimitExceeded
	if _, err := h.svc.Create(ctx, h.alice, in); !errors.As(err, &le) || le.Resource != ResourceTasks {
		t.Errorf("task cap: %v", err)
	}
	h.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", "submit_result", map[string]any{"outcome": "completed", "summary": "Done."}))}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if run := h.runOne(t); run.Status != StatusSucceeded {
		t.Fatalf("first run: %s %s", run.Status, run.Error)
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); !errors.As(err, &le) {
		t.Errorf("runs per day cap: %v", err)
	}
}

func TestScheduleEnqueuesOncePerSlot(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	later := task.NextRunAt.Add(time.Minute)
	for range 2 {
		if _, err := h.svc.store.enqueueDue(ctx, later); err != nil {
			t.Fatal(err)
		}
	}
	runs, total, _, err := h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, stranger)
	if err != nil || total != 1 || runs[0].Trigger != TriggerSchedule || !runs[0].ScheduledFor.Equal(*task.NextRunAt) {
		t.Fatalf("one run for the slot: %d %v", total, err)
	}
	got, _ := h.svc.Get(ctx, task.ID)
	if !got.NextRunAt.After(later) {
		t.Errorf("the task moved to its next slot: %v", got.NextRunAt)
	}
}

// A manual task never starts on its own: it has no next run, the scheduler passes it by, and Run now is the only way it runs.
func TestManualTaskRunsOnlyWhenAsked(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.Trigger = Trigger{Type: TriggerManual}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if task.NextRunAt != nil {
		t.Errorf("a manual task has no next run: %v", task.NextRunAt)
	}
	if _, err := h.svc.store.enqueueDue(ctx, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, total, _, err := h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, stranger); err != nil || total != 0 {
		t.Fatalf("the scheduler started a manual task: %d runs, %v", total, err)
	}
	run, err := h.svc.RunNow(ctx, h.alice, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Trigger != TriggerManual {
		t.Errorf("run trigger = %q, want manual", run.Trigger)
	}
	got, _ := h.svc.Get(ctx, task.ID)
	if got.NextRunAt != nil || !got.Enabled {
		t.Errorf("running it now leaves it enabled with no next run: %+v", got)
	}
}

func TestOnceTaskIsNotRerunByAnEdit(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	at := time.Now().Add(-time.Minute).UTC()
	in.Trigger = Trigger{Type: TriggerOnce, RunAt: &at}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.enqueueDue(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	in.Description = "edited"
	if _, err := h.svc.Update(ctx, h.alice, task.ID, in); err != nil {
		t.Fatal(err)
	}
	got, _ := h.svc.Get(ctx, task.ID)
	if got.NextRunAt != nil {
		t.Errorf("an edit does not schedule a slot that already ran: %v", got.NextRunAt)
	}
	if got.Trigger.RunAt == nil || !got.Trigger.RunAt.Equal(at.Truncate(time.Microsecond)) {
		t.Errorf("run_at is kept as written: %v", got.Trigger.RunAt)
	}
}

func TestEventsCoalesceIntoOnePendingRun(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.Trigger = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetSchemaChanged}}}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	h.svc.now = func() time.Time { return now }
	for i := range maxEventsPerRun + 3 {
		ev := assetCandidate(EventAssetSchemaChanged, &asset.Asset{MRN: ptr(fmt.Sprintf("mrn://t/%d", i))}, now)
		if _, err := h.svc.deliver(ctx, ev, ""); err != nil {
			t.Fatal(err)
		}
	}
	runs, total, _, err := h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, stranger)
	if err != nil || total != 1 {
		t.Fatalf("one pending run: %d %v", total, err)
	}
	if string(runs[0].TriggerDetail) != fmt.Sprintf(`{"event_count": %d}`, maxEventsPerRun+3) &&
		string(runs[0].TriggerDetail) != fmt.Sprintf(`{"event_count":%d}`, maxEventsPerRun+3) {
		t.Errorf("listing shows only the count: %s", runs[0].TriggerDetail)
	}
	stored, _ := h.svc.store.getRun(ctx, runs[0].ID, false)
	var d triggerDetail
	_ = json.Unmarshal(stored.TriggerDetail, &d)
	if len(d.Events) != maxEventsPerRun || d.Dropped != 3 {
		t.Errorf("kept %d, dropped %d", len(d.Events), d.Dropped)
	}
	if !runs[0].ScheduledFor.After(now.Add(20 * time.Second)) {
		t.Errorf("the run waits for the rest of the burst: %v", runs[0].ScheduledFor)
	}
}

func TestPauseCancelsPendingRuns(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, _ := h.svc.Create(ctx, h.alice, ordersTask())
	run, err := h.svc.RunNow(ctx, h.alice, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pause(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := h.svc.GetRun(ctx, run.ID, stranger)
	if got.Status != StatusCancelled {
		t.Errorf("pending run after pause: %s", got.Status)
	}
	if _, err := h.svc.CancelRun(ctx, h.alice, run.ID); !errors.Is(err, ErrRunFinished) {
		t.Errorf("cancelling a finished run: %v", err)
	}
}

func TestClaimRespectsConcurrency(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	a, _ := h.svc.Create(ctx, h.alice, ordersTask())
	in := ordersTask()
	in.Name = "b"
	b, _ := h.svc.Create(ctx, h.alice, in)
	if _, err := h.svc.RunNow(ctx, h.alice, a.ID); err != nil {
		t.Fatal(err)
	}
	first, err := h.svc.store.claimRun(ctx, "r1", 2)
	if err != nil || first == nil {
		t.Fatal(err)
	}
	// A second run of a, and one of b, queued while a runs.
	for _, id := range []string{a.ID, b.ID} {
		if _, err := h.svc.RunNow(ctx, h.alice, id); err != nil {
			t.Fatal(err)
		}
	}
	second, err := h.svc.store.claimRun(ctx, "r2", 2)
	if err != nil || second == nil || second.TaskID == first.TaskID {
		t.Fatalf("a second run of the same task waits: %+v %v", second, err)
	}
	third, err := h.svc.store.claimRun(ctx, "r3", 2)
	if err != nil || third != nil {
		t.Fatalf("the instance limit holds: %+v %v", third, err)
	}
}

// Three tasks wait and none is running yet, so nothing but the limit can keep the third back.
func TestNoMoreRunsAtOnceThanTheLimit(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	for _, name := range []string{"a", "b", "c"} {
		in := ordersTask()
		in.Name = name
		task, err := h.svc.Create(ctx, h.alice, in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(limit int) *Run {
		t.Helper()
		run, err := h.svc.store.claimRun(ctx, "r", limit)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	if claim(2) == nil || claim(2) == nil {
		t.Fatal("two run at once")
	}
	if run := claim(2); run != nil {
		t.Errorf("a third run started with a limit of two: %+v", run)
	}
	if claim(3) == nil {
		t.Error("the third was not ready to run, so the limit was not what kept it back")
	}
}

func TestStaleRunsAreFailedNotRerun(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, _ := h.svc.Create(ctx, h.alice, ordersTask())
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	claimed, _ := h.svc.store.claimRun(ctx, "gone", 5)
	if err := h.svc.failStale(ctx, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := h.svc.GetRun(ctx, claimed.ID, stranger)
	if got.Status != StatusFailed || got.ErrorCode != CodeInterrupted {
		t.Errorf("stale run: %s %s", got.Status, got.ErrorCode)
	}
}

// scopedIdentity sees a fixed set of MRNs only, as access that is not all or nothing would let it.
type scopedIdentity struct {
	Identity
	visible map[string]bool
}

func (i scopedIdentity) SeesAsset(_ context.Context, _, mrn string) (bool, error) {
	return i.visible[mrn], nil
}
func (i scopedIdentity) SeesEveryAsset(string) bool { return false }
func (i scopedIdentity) Can(string, string) bool    { return false }

func TestVisibleEventsFollowTheRunAsPrincipal(t *testing.T) {
	s := &Service{}
	var id Identity = identityWith(asUser(person("alice")))
	raw, _ := json.Marshal(triggerDetail{Events: []CatalogEvent{
		{Type: EventAssetCreated, MRN: "mrn://a"},
		{Type: EventAssetCreated, MRN: "mrn://secret"},
		{Type: EventLineageChanged, MRN: "mrn://a", SourceMRN: "mrn://secret"},
		{Type: EventLineageChanged, MRN: "mrn://a", SourceMRN: "mrn://b"},
		{Type: EventAssetDeleted, MRN: "mrn://b"},
		{Type: EventIngestionFinished, Pipeline: "nightly", Result: ResultFailed, Detail: "password rejected"},
	}, Dropped: 2})

	// No assets:view at all: nothing is visible.
	got := s.visibleEvents(t.Context(), id, raw)
	if len(got.Events) != 0 || got.Dropped != 8 || !got.Filtered {
		t.Fatalf("no access: %+v", got)
	}

	// Scoped assets:view and ingestion:view on a single source.
	id = scopedIdentity{visible: map[string]bool{"mrn://a": true, "mrn://b": true}}
	got = s.visibleEvents(t.Context(), id, raw)
	var kept []string
	for _, ev := range got.Events {
		kept = append(kept, ev.Type+":"+ev.MRN+"<"+ev.SourceMRN)
	}
	want := []string{"asset.created:mrn://a<", "lineage.changed:mrn://a<mrn://b"}
	if fmt.Sprint(kept) != fmt.Sprint(want) || got.Dropped != 6 {
		t.Errorf("kept %v dropped %d, want %v and 6", kept, got.Dropped, want)
	}
}

func TestUnfilteredEventsAreOnlyCounted(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.Trigger = Trigger{Type: TriggerEvent, Events: []string{EventAssetCreated}}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.deliver(ctx, assetCandidate(EventAssetCreated, &asset.Asset{MRN: ptr("mrn://secret")}, time.Now()), ""); err != nil {
		t.Fatal(err)
	}
	runs, _, _, _ := h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, stranger)
	full, err := h.svc.GetRun(ctx, runs[0].ID, reader)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(full.TriggerDetail), "secret") {
		t.Errorf("a pending run's events are not filtered yet, so only counted: %s", full.TriggerDetail)
	}

	// Moving the task off events cancels the run that was waiting.
	in.Trigger = Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1"}
	if _, err := h.svc.Update(ctx, h.alice, task.ID, in); err != nil {
		t.Fatal(err)
	}
	got, _ := h.svc.GetRun(ctx, runs[0].ID, stranger)
	if got.Status != StatusCancelled {
		t.Errorf("pending event run after the trigger changed: %s", got.Status)
	}
}

func TestUntraceableFailureDoesNotQuoteData(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, _ := h.svc.Create(ctx, h.alice, ordersTask())
	bad := reply(toolCall("s", "submit_result", map[string]any{"outcome": "completed", "summary": "Revenue was 48213."}))
	h.model.replies = []func(llm.Turn) *llm.Reply{bad, bad, bad}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	run := h.runOne(t)
	if run.ErrorCode != agent.CodeUntraceable || strings.Contains(run.Error, "48213") {
		t.Errorf("run error is shown to tasks:view callers and must not quote data: %s %q", run.ErrorCode, run.Error)
	}
}

func TestCeilingsApplyToExistingTasks(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.Limits.MaxSteps = 40
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	h.svc.cfg.Ceilings.MaxSteps = 1
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "list_sources", map[string]any{})),
		reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Done."})),
	}
	if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if run := h.runOne(t); run.ErrorCode != agent.CodeStepLimit {
		t.Errorf("a lowered ceiling bounds a stored limit: %s %s", run.Status, run.ErrorCode)
	}
}

func TestOnlyTheRunAsPrincipalRunsOrResumes(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	bob := &user.User{ID: "6f1c1c1e-0000-4000-8000-000000000002", Username: "bob", Active: true}
	h.addUser(t, bob)
	// An administrator may change the task, and still not run it with alice's access
	asBob := Actor{Principal: asUser(admin(bob.ID))}
	if _, err := h.svc.RunNow(ctx, asBob, task.ID); !errors.Is(err, ErrNotRunAs) {
		t.Errorf("bob runs alice's task: %v", err)
	}
	if _, err := h.svc.Pause(ctx, h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Resume(ctx, asBob, task.ID); !errors.Is(err, ErrNotRunAs) {
		t.Errorf("bob resumes alice's task: %v", err)
	}
	// An edit that leaves enabled out keeps the task paused, and makes it bob's, after which bob may resume and run it, with his own access.
	in := ordersTask()
	in.Enabled = nil
	updated, err := h.svc.Update(ctx, asBob, task.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || updated.RunAs.ID != bob.ID {
		t.Errorf("after bob's edit: enabled=%v run_as=%+v", updated.Enabled, updated.RunAs)
	}
	if _, err := h.svc.Resume(ctx, asBob, task.ID); err != nil {
		t.Fatal(err)
	}
	first, err := h.svc.RunNow(ctx, asBob, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := h.svc.RunNow(ctx, asBob, task.ID)
	if err != nil || again.ID != first.ID {
		t.Errorf("a second run-now returns the waiting run: %v %v", again, err)
	}
}

func TestLookAlikeNamesAreTheSameName(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	in := ordersTask()
	in.Name = "Weekly orders"
	if _, err := h.svc.Create(ctx, h.alice, in); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"weekly orders", "WEEKLY ORDERS", "\uff37eekly orders"} {
		in.Name = name
		if _, err := h.svc.Create(ctx, h.alice, in); !errors.Is(err, ErrAlreadyExists) {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"Weekly\u200borders", "Weekly orders\u202e"} {
		in.Name = name
		var verr *ValidationError
		if _, err := h.svc.Create(ctx, h.alice, in); !errors.As(err, &verr) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestScheduleFloorHoldsWhenQueued(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	// An expression whose firings are two minutes apart only on a date validation does not sample, as the red team found. Written straight to the table, as if validation had let it through.
	slot := time.Date(2033, 5, 1, 23, 0, 0, 0, time.UTC)
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE tasks SET cron = '0,2 23 1 5 *', next_run_at = $2 WHERE id = $1`, task.ID, slot); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.enqueueDue(ctx, slot.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ := h.svc.Get(ctx, task.ID)
	if got.NextRunAt == nil || got.NextRunAt.Sub(slot) < minScheduleInterval {
		t.Errorf("next slot %v is under %v after %v", got.NextRunAt, minScheduleInterval, slot)
	}
}

func TestMalformedServiceAccountID(t *testing.T) {
	h := newHarness(t)
	in := ordersTask()
	in.RunAsServiceAccountID = "not-a-uuid"
	actor := Actor{Principal: asUser(admin("6f1c1c1e-0000-4000-8000-00000000000c"))}
	var verr *ValidationError
	if _, err := h.svc.Create(t.Context(), actor, in); !errors.As(err, &verr) {
		t.Errorf("want a validation error, got %v", err)
	}
}

func TestOutcomeDecidesTheStatus(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	task, err := h.svc.Create(ctx, h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		outcome, status, code string
	}{
		{agent.OutcomeCompleted, StatusSucceeded, ""},
		{agent.OutcomePartial, StatusSucceeded, ""},
		{agent.OutcomeNotCompleted, StatusFailed, CodeNotCompleted},
		{agent.OutcomeDeclined, StatusFailed, CodeDeclined},
	} {
		h.model.turns = nil
		h.model.replies = []func(llm.Turn) *llm.Reply{
			reply(toolCall("s", "submit_result", map[string]any{"outcome": tc.outcome, "summary": "The " + tc.outcome + " answer."})),
		}
		if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
			t.Fatal(err)
		}
		run := h.runOne(t)
		if run.Status != tc.status || run.ErrorCode != tc.code || run.Outcome != tc.outcome {
			t.Errorf("%s: status %s code %s outcome %s", tc.outcome, run.Status, run.ErrorCode, run.Outcome)
		}
		if run.Result == nil || run.Result.Summary != "The "+tc.outcome+" answer." {
			t.Errorf("%s: the explanation is kept as the result: %+v", tc.outcome, run.Result)
		}
	}

	// Lists carry an excerpt for readers only, and the task its latest result.
	runs, _, _, err := h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, reader)
	if err != nil || runs[0].Excerpt != "The declined answer." || runs[0].Result != nil {
		t.Errorf("reader's list: %q %v", runs[0].Excerpt, err)
	}
	runs, _, _, _ = h.svc.ListRuns(ctx, task.ID, RunFilter{Limit: 10}, stranger)
	if runs[0].Excerpt != "" {
		t.Errorf("viewer's list has an excerpt: %q", runs[0].Excerpt)
	}
	got, err := h.svc.GetWithResult(ctx, task.ID, reader)
	if err != nil || got.LatestResult == nil || got.LatestResult.Outcome != agent.OutcomeDeclined || got.LatestResult.Result == nil {
		t.Errorf("latest result: %+v %v", got.LatestResult, err)
	}
	got, _ = h.svc.GetWithResult(ctx, task.ID, stranger)
	if got.LatestResult != nil {
		t.Error("a viewer gets the latest result")
	}
}

func TestListFiltersAndTheResultsFeed(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	bob := &user.User{ID: "6f1c1c1e-0000-4000-8000-000000000002", Username: "bob", Active: true}
	h.addUser(t, bob)
	bobActor := Actor{Principal: auth.NewUserPrincipal(bob)}

	create := func(actor Actor, name string) *Task {
		t.Helper()
		in := ordersTask()
		in.Name = name
		task, err := h.svc.Create(ctx, actor, in)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	run := func(actor Actor, task *Task, outcome string) {
		t.Helper()
		h.model.turns = nil
		h.model.replies = []func(llm.Turn) *llm.Reply{
			reply(toolCall("s", "submit_result", map[string]any{"outcome": outcome, "summary": name(task) + " " + outcome + "."})),
		}
		if _, err := h.svc.RunNow(ctx, actor, task.ID); err != nil {
			t.Fatal(err)
		}
		h.runOne(t)
	}
	orders := create(h.alice, "orders")
	paused := create(h.alice, "paused")
	stock := create(bobActor, "stock")
	if _, err := h.svc.Pause(ctx, h.alice, paused.ID); err != nil {
		t.Fatal(err)
	}
	partly := create(bobActor, "partly")
	run(h.alice, orders, agent.OutcomeDeclined)
	run(bobActor, stock, agent.OutcomeCompleted)
	run(bobActor, partly, agent.OutcomePartial)

	names := func(f ListFilter) ([]string, int) {
		t.Helper()
		list, total, attention, err := h.svc.List(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(list))
		for _, task := range list {
			out = append(out, task.Name)
		}
		if total != len(out) {
			t.Errorf("total %d for %v", total, out)
		}
		return out, attention
	}
	aliceOwner := OwnerOf(h.alice)
	repeating, once := true, false
	for _, tc := range []struct {
		filter    ListFilter
		want      []string
		attention int
	}{
		{ListFilter{}, []string{"orders", "partly", "paused", "stock"}, 2},
		{ListFilter{Owner: aliceOwner}, []string{"orders", "paused"}, 1},
		{ListFilter{Owner: OwnerOf(bobActor)}, []string{"partly", "stock"}, 1},
		// A task a person paused does not need attention; a declined run and one that partly ran do.
		{ListFilter{State: StateAttention}, []string{"orders", "partly"}, 2},
		{ListFilter{State: StatePaused}, []string{"paused"}, 2},
		{ListFilter{State: StateActive}, []string{"orders", "partly", "stock"}, 2},
		{ListFilter{State: StateRunning}, []string{}, 2},
		{ListFilter{Trigger: TriggerEvent}, []string{}, 0},
		{ListFilter{Sort: SortRecent}, []string{"partly", "stock", "orders", "paused"}, 2},
		{ListFilter{Search: "stoc"}, []string{"stock"}, 0},
		// All of them run on a schedule, so none of them is a one-off.
		{ListFilter{Repeating: &repeating}, []string{"orders", "partly", "paused", "stock"}, 2},
		{ListFilter{Repeating: &once}, []string{}, 0},
	} {
		got, attention := names(tc.filter)
		if !slices.Equal(got, tc.want) || attention != tc.attention {
			t.Errorf("%+v: got %v attention %d, want %v attention %d", tc.filter, got, attention, tc.want, tc.attention)
		}
	}
	var verr *ValidationError
	if _, _, _, err := h.svc.List(ctx, ListFilter{State: "bogus"}); !errors.As(err, &verr) {
		t.Errorf("unknown state: %v", err)
	}

	// Sorted by attention, what needs a look comes first, then what is running, then what runs next; the counts ignore the state filter.
	if _, err := h.svc.RunNow(ctx, bobActor, stock.ID); err != nil {
		t.Fatal(err)
	}
	list, _, counts, err := h.svc.ListCounted(ctx, ListFilter{Sort: SortAttention})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(list))
	for _, task := range list {
		got = append(got, task.Name)
	}
	if want := []string{"orders", "partly", "stock", "paused"}; !slices.Equal(got, want) {
		t.Errorf("sorted by attention: %v, want %v", got, want)
	}
	if counts != (ListCounts{Attention: 2, Running: 1, Paused: 1}) {
		t.Errorf("counts: %+v", counts)
	}
	if running, _ := names(ListFilter{State: StateRunning}); !slices.Equal(running, []string{"stock"}) {
		t.Errorf("running: %v", running)
	}
	h.model.turns = nil
	h.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("s", "submit_result", map[string]any{"outcome": agent.OutcomeCompleted, "summary": "stock completed."})),
	}
	h.runOne(t)

	results := func(f ResultFilter, viewer auth.Principal) []*Run {
		t.Helper()
		runs, total, err := h.svc.ListResults(ctx, f, viewer)
		if err != nil || total != len(runs) {
			t.Fatalf("results: %d %v", total, err)
		}
		return runs
	}
	all := results(ResultFilter{}, reader)
	if len(all) != 4 || all[0].TaskName != "stock" || all[0].Excerpt != "stock completed." || all[0].Result != nil {
		t.Errorf("feed, newest first, with excerpts: %+v", all)
	}
	if mine := results(ResultFilter{Owner: aliceOwner}, reader); len(mine) != 1 || mine[0].TaskName != "orders" {
		t.Errorf("alice's feed: %+v", mine)
	}
	if att := results(ResultFilter{Attention: true}, reader); len(att) != 1 || att[0].Outcome != agent.OutcomeDeclined {
		t.Errorf("attention feed: %+v", att)
	}
	// A failure a later run has superseded no longer needs attention.
	run(h.alice, orders, agent.OutcomeCompleted)
	if att := results(ResultFilter{Attention: true}, reader); len(att) != 0 {
		t.Errorf("superseded failure still needs attention: %+v", att)
	}
	if bare := results(ResultFilter{}, stranger); bare[0].Excerpt != "" {
		t.Errorf("a viewer's feed has an excerpt: %q", bare[0].Excerpt)
	}

	// The list carries each task's latest answer as an excerpt, only when asked.
	latest := func(viewer auth.Principal) map[string]*Run {
		t.Helper()
		list, _, _, err := h.svc.List(ctx, ListFilter{Viewer: viewer})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*Run{}
		for _, task := range list {
			out[task.Name] = task.LatestResult
		}
		return out
	}
	withResults := latest(reader)
	if r := withResults["orders"]; r == nil || r.Excerpt != "orders completed." || r.Result != nil {
		t.Errorf("orders' latest result on the list: %+v", r)
	}
	if r := withResults["paused"]; r != nil {
		t.Errorf("a task that never ran has a result: %+v", r)
	}
	for name, r := range latest(stranger) {
		if r != nil {
			t.Errorf("%s has a result on a list that did not ask for one", name)
		}
	}
}

func name(t *Task) string { return t.Name }

// firstTool is the first step the agent itself took, after the notes the harness records before it starts.
func firstTool(steps []Step) *Step {
	for i := range steps {
		if steps[i].Kind == string(agent.StepTool) {
			return &steps[i]
		}
	}
	return nil
}

func TestRunsWaitUntilTheSourcesCanBeQueried(t *testing.T) {
	h := newHarness(t)
	ready := make(chan struct{})
	h.svc.ready = ready
	h.model.replies = []func(llm.Turn) *llm.Reply{done("Nothing is wrong.")}
	h.svc.Start(t.Context())
	t.Cleanup(h.svc.Stop)
	task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.svc.RunNow(t.Context(), h.alice, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	status := func() string {
		got, err := h.svc.GetRun(t.Context(), r.ID, reader)
		if err != nil {
			t.Fatal(err)
		}
		return got.Status
	}
	time.Sleep(pollInterval + time.Second)
	if s := status(); s != StatusPending {
		t.Fatalf("it is %s before the plugins are loaded", s)
	}
	close(ready)
	for end := time.Now().Add(30 * time.Second); status() != StatusSucceeded; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it never ran")
		}
	}
}
