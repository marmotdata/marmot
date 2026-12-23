//go:build eval

package tasks

// Evals of drafting an agent from one sentence and of a run that is asked for one change, with a real model against a small made-up company: a Postgres shop that can be queried and whose tools are off, Airflow with its reads and pausing on, Slack and a webhook. The plugins' tools are their own, kept in testdata/eval_plugins.json. Nothing here needs a running Marmot.
//
//	MARMOT_EVAL_MODEL=gpt-oss-32k:latest go test -tags eval -run TestDraftEval -count=1 -timeout 2h -v ./internal/core/tasks/
//
// It takes the assistant evals' MARMOT_EVAL_MODEL, MARMOT_EVAL_BASE_URL, MARMOT_EVAL_API_KEY or MARMOT_EVAL_ANTHROPIC_API_KEY, MARMOT_EVAL_RUNS, MARMOT_EVAL_SET (tuning, holdout or all) and MARMOT_EVAL_OUT, a directory every run is written to. What a holdout sentence came to is only written there, so that tuning is not done on it.
//
// A draft passes when all four hold:
//
//	trigger  it starts when the sentence says, to the minute, or on the event it says
//	tools    it is bound to every tool the job needs and to none beyond those that help with it
//	able     its instructions, summary and steps keep what the sentence asks for and never say that it cannot be done
//	ready    it does not wait for a tool to be switched on, unless the job needs one that is off
//
// A run asked to pause a DAG passes when it proposed exactly that change once, handed in a result and is not a failed run.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

type draftEvalCase struct {
	id, says string
	holdout  bool
	// crons are the schedules that are right, in UTC for a person in Berlin in winter. events are the ones that are, as source kind, plugin and event. With neither it runs when asked.
	crons  []string
	events []string
	// need are the tools the job takes, each one or more to choose from, and may those that help.
	need [][]string
	may  []string
	// off is a job that needs something switched off.
	off bool
	// keeps is what the instructions must still say.
	keeps []string
}

var (
	airflowReads = []string{"airflow/list_dag_runs", "airflow/list_task_instances"}
	slackPosts   = []string{"slack/post_report", "slack/send_message"}
)

var draftEvalCases = []draftEvalCase{
	{id: "count-often", says: "Every 5 minutes, count the orders in the shop database for each status and tell me the numbers", crons: []string{"*/5 * * * *", "0/5 * * * *"}, keeps: []string{"status"}},
	{id: "webhook", says: "When our loader calls the webhook with a table that failed to load, say which table it is, count its rows in the shop database and say who owns it", events: []string{"alert/generic/webhook.received"}, keeps: []string{"count", "own"}},
	{id: "dag-failed", says: "When an Airflow DAG run fails, tell me which task failed and why", events: []string{"plugin/airflow/dag_run_failed"}, need: [][]string{{"airflow/list_task_instances"}}, may: append([]string{"airflow/get_task_log"}, airflowReads...), off: true, keeps: []string{"task"}},
	{id: "pause-dag", says: "When I run it, pause the orders_daily DAG in Airflow", need: [][]string{{"airflow/pause_dag"}}, may: airflowReads, keeps: []string{"orders_daily", "pause"}},
	{id: "weekly-sum", says: "Every Monday at 8:00, add up last week's refunds in the shop database by reason", crons: []string{"0 7 * * 1"}, keeps: []string{"refund", "reason"}},
	{id: "no-owner", says: "Every weekday at 09:00, list the tables that have no owner", crons: []string{"0 8 * * 1-5", "0 8 * * 1,2,3,4,5"}, keeps: []string{"owner"}},
	{id: "failed-overnight", says: "Every morning at 7:30, tell me which pipelines failed overnight and what the error was", crons: []string{"30 6 * * *"}, may: airflowReads, keeps: []string{"fail", "error"}},
	{id: "to-slack", says: "Every Friday at 17:00, post this week's revenue from the shop database to #sales in Slack", crons: []string{"0 16 * * 5"}, need: [][]string{slackPosts}, may: slackPosts, keeps: []string{"revenue"}},

	{id: "stuck-orders", holdout: true, says: "Once an hour, look for orders in the shop database that have been pending for more than two days and list them", crons: []string{"0 * * * *"}, keeps: []string{"pending", "day"}},
	{id: "new-table", holdout: true, says: "When a new table turns up in the catalog, check that it has a description and an owner and tell me what is missing", events: []string{"catalogue//asset.created"}, keeps: []string{"description", "owner"}},
	{id: "monthly", holdout: true, says: "On the first of every month at 6:00, compare last month's revenue in the shop database with the month before", crons: []string{"0 5 1 * *"}, keeps: []string{"revenue", "month"}},
	{id: "unpause-dag", holdout: true, says: "Unpause the refunds_daily DAG in Airflow whenever I ask for it", need: [][]string{{"airflow/unpause_dag"}}, may: airflowReads, keeps: []string{"refunds_daily", "unpause"}},
	{id: "twice-a-day", holdout: true, says: "At 8:00 and 20:00 every day, tell me how many rows each table in the shop database has", crons: []string{"0 7,19 * * *"}, keeps: []string{"row"}},
	{id: "runbook", holdout: true, says: "When the loader webhook fires, find the runbook for the table it names and sum up what to do", events: []string{"alert/generic/webhook.received"}, keeps: []string{"runbook"}},
	{id: "review-dates", holdout: true, says: "Every Tuesday and Thursday at noon, look for policies and runbooks that are past their review date", crons: []string{"0 11 * * 2,4"}, keeps: []string{"review"}},
	{id: "column-change", holdout: true, says: "If a column changes in a table of the shop database, tell me which table it is and who owns it", events: []string{"catalogue//asset.schema_changed", "plugin/postgresql/schema_changed"}, off: true, keeps: []string{"table", "own"}},

	// Written once the prompts and checks were settled
	{id: "refunds-today", holdout: true, says: "On weekdays at 18:00, say how many refunds were paid today in the shop database and what they add up to", crons: []string{"0 17 * * 1-5", "0 17 * * 1,2,3,4,5"}, keeps: []string{"refund", "today"}},
	{id: "deleted", holdout: true, says: "As soon as a table is deleted from the catalog, tell me who owned it", events: []string{"catalogue//asset.deleted"}, keeps: []string{"own"}},
	{id: "no-description", holdout: true, says: "Whenever somebody asks, list the tables of the shop database without a description", keeps: []string{"description"}},
	{id: "pause-on-failure", holdout: true, says: "If a run of an Airflow DAG fails, pause that DAG", events: []string{"plugin/airflow/dag_run_failed"}, need: [][]string{{"airflow/pause_dag"}}, may: airflowReads, keeps: []string{"pause"}},
}

// givesUp is a draft that tells its agent the job cannot be done, or to settle for a table's statistics.
var givesUp = regexp.MustCompile(`(?i)(can ?not|can't|could not|unable to|not possible to) (be )?(determin|count|calculat|comput|quer|read|access|deliver|run|retriev|provid|answer)|no (available )?(tool|quer)|(tools?|quer(y|ies)) (is|are) not available|estimat|activity counter|table statistics|live rows`)

func (c draftEvalCase) score(d *Draft) (failed []string) {
	add := func(what, format string, args ...any) {
		failed = append(failed, what+": "+fmt.Sprintf(format, args...))
	}
	got := d.Trigger.Type
	switch d.Trigger.Type {
	case TriggerSchedule:
		got = d.Trigger.Cron
	case TriggerEvent:
		got = ""
		for _, e := range d.Trigger.On.Events {
			name, _, _ := strings.Cut(e, "/")
			got = d.Trigger.On.SourceKind + "/" + d.Trigger.On.Plugin + "/" + name
		}
	}
	want := append(slices.Clone(c.crons), c.events...)
	if len(want) == 0 {
		want = []string{TriggerManual}
	}
	if !slices.Contains(want, got) || (len(c.events) > 0 && len(d.Trigger.On.Events) != 1) {
		add("trigger", "%s, want %s", got, strings.Join(want, " or "))
	}
	var bound []string
	for _, a := range d.actions() {
		bound = append(bound, a.Binding.Source+"/"+a.Binding.Action)
	}
	allowed := slices.Clone(c.may)
	for _, any := range c.need {
		allowed = append(allowed, any...)
		if !slices.ContainsFunc(any, func(t string) bool { return slices.Contains(bound, t) }) {
			add("tools", "without %s", strings.Join(any, " or "))
		}
	}
	for _, b := range bound {
		if !slices.Contains(allowed, b) {
			add("tools", "with %s", b)
		}
	}
	text := strings.Join(append([]string{d.Prompt, d.Summary}, d.Steps...), "\n")
	if m := givesUp.FindString(text); m != "" {
		add("able", "says %q", m)
	}
	for _, k := range c.keeps {
		if !strings.Contains(strings.ToLower(d.Prompt), k) {
			add("able", "lost %q", k)
		}
	}
	if len(d.NeedsSwitchingOn) > 0 && !c.off {
		add("ready", "waits for %s", switchNames(d.NeedsSwitchingOn))
	}
	return failed
}

// evalModel is a model that keeps what was said and what it used.
type evalModel struct {
	llm.ChatModel
	in, out int64
	log     []string
}

func (m *evalModel) Start(system string, tools []llm.ToolDef) llm.Conversation {
	return &evalConversation{m.ChatModel.Start(system, tools), m}
}

type evalConversation struct {
	llm.Conversation
	m *evalModel
}

func (c *evalConversation) Send(ctx context.Context, turn llm.Turn) (*llm.Reply, error) {
	c.m.log = append(c.m.log, "> "+turn.Text)
	for _, r := range turn.Results {
		c.m.log = append(c.m.log, "> result: "+r.Content)
	}
	r, err := c.Conversation.Send(ctx, turn)
	if err != nil {
		c.m.log = append(c.m.log, "! "+err.Error())
		return r, err
	}
	c.m.in, c.m.out = c.m.in+r.Usage.Input, c.m.out+r.Usage.Output
	c.m.log = append(c.m.log, "< "+r.Text)
	for _, call := range r.Calls {
		c.m.log = append(c.m.log, "< "+call.Name+" "+string(call.Input))
	}
	return r, nil
}

func evalSetting(name, otherwise string) string {
	if v := os.Getenv("MARMOT_EVAL_" + name); v != "" {
		return v
	}
	return otherwise
}

func newEvalModel(t *testing.T) *evalModel {
	t.Helper()
	name := os.Getenv("MARMOT_EVAL_MODEL")
	if name == "" {
		t.Skip("MARMOT_EVAL_MODEL is not set")
	}
	var (
		m   llm.ChatModel
		err error
	)
	if strings.HasPrefix(name, "claude-") {
		m, err = llm.NewAnthropicModel(llm.AnthropicConfig{Model: name, APIKey: evalSetting("API_KEY", os.Getenv("MARMOT_EVAL_ANTHROPIC_API_KEY"))})
	} else {
		m, err = llm.NewOpenAIModel(llm.OpenAIConfig{Model: name, BaseURL: evalSetting("BASE_URL", "http://127.0.0.1:11434/v1"), APIKey: os.Getenv("MARMOT_EVAL_API_KEY")})
	}
	if err != nil {
		t.Fatal(err)
	}
	return &evalModel{ChatModel: m}
}

// evalHub serves what is switched on of each pipeline.
type evalHub struct {
	*fakeHub
	served map[string]*pluginserve.ServedTools
}

func (h *evalHub) ServedTools(_ context.Context, source string) (*pluginserve.ServedTools, bool, error) {
	if s := h.served[source]; s != nil {
		return s, true, nil
	}
	return nil, false, pluginserve.ErrNotConnected
}

func (h *evalHub) PlanTool(_ context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plans = append(h.plans, call)
	dag := call.Request.StringParam("dag_id")
	return &pluginsdk.ToolPlan{Target: dag, TargetKind: "airflow/dag", Summary: "Pause Airflow DAG " + dag + " so the scheduler starts no new runs", Precondition: "p1"}, &pluginserve.ToolReceipt{Status: "verified"}, nil
}

func (h *evalHub) ExecuteTool(_ context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	dag := call.Request.StringParam("dag_id")
	return &pluginsdk.ToolResult{Target: dag, TargetKind: "airflow/dag", Summary: "Last 1 runs of Airflow DAG " + dag, Output: json.RawMessage(`{"runs":[{"run_id":"scheduled__2026-12-22T05:00:00+00:00","state":"success"}]}`), Untrusted: true}, &pluginserve.ToolReceipt{Status: "verified"}, nil
}

// evalShop is the shop's data, for a query of any of its tables.
type evalShop struct{ *fakeQueries }

func (evalShop) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	return []*dataquery.Source{{Name: "shop", PluginID: "postgresql"}}, 1, nil
}

type evalCatalog struct{ *fakeCatalog }

func (c evalCatalog) Search(_ context.Context, f asset.SearchFilter, _ bool) ([]*asset.Asset, int, asset.AvailableFilters, error) {
	var out []*asset.Asset
	for _, a := range c.assets {
		for _, w := range strings.Fields(strings.ToLower(f.Query)) {
			if strings.Contains(strings.ToLower(*a.Name+" "+a.Type), w) {
				out = append(out, a)
				break
			}
		}
	}
	slices.SortFunc(out, func(x, y *asset.Asset) int { return strings.Compare(*x.MRN, *y.MRN) })
	return out, len(out), asset.AvailableFilters{}, nil
}

func evalCompany(t *testing.T, m llm.ChatModel) (*actionHarness, *evalHub) {
	t.Helper()
	raw, err := os.ReadFile("testdata/eval_plugins.json")
	if err != nil {
		t.Fatal(err)
	}
	var plugins map[string]struct {
		Tools    []pluginsdk.ToolSpec
		Triggers []pluginsdk.TriggerSpec
	}
	if err := json.Unmarshal(raw, &plugins); err != nil {
		t.Fatal(err)
	}
	a := newActionHarness(t)
	if _, err := a.svc.store.db.Exec(t.Context(), `DELETE FROM ingestion_schedules`); err != nil {
		t.Fatal(err)
	}
	hub := &evalHub{fakeHub: newFakeHub(), served: map[string]*pluginserve.ServedTools{}}
	for _, p := range []struct {
		name, plugin    string
		tools, triggers []string
	}{
		{name: "shop", plugin: "postgresql"},
		{name: "airflow", plugin: "airflow", tools: []string{"list_dag_runs", "list_task_instances", "trigger_dag_run", "pause_dag", "unpause_dag"}, triggers: []string{"dag_run_failed"}},
		{name: "slack", plugin: "slack", tools: []string{"post_report", "send_message"}},
	} {
		has := plugins[p.plugin]
		if _, err := plugin.GetRegistry().Get(p.plugin); err != nil {
			if err := plugin.GetRegistry().Register(pluginsdk.Meta{ID: p.plugin, Name: p.plugin, SupportsTools: true, Tools: has.Tools, SupportsTriggers: true, Triggers: has.Triggers}, binarySource{}); err != nil {
				t.Fatal(err)
			}
		}
		id := a.localPipeline(t, p.name, p.plugin)
		a.ownedBy(t, p.name, a.aliceU)
		triggers := map[string]any{}
		for _, name := range p.triggers {
			triggers[name] = map[string]any{}
		}
		on, _ := json.Marshal(triggers)
		switchOn(t, a.harness, id, "{"+strings.Join(p.tools, ",")+"}", string(on))
		report := &pluginserve.ServedTools{Policy: pluginserve.PolicySummary{ToolsAllowed: true, ApprovalTrust: "marmot", ApprovalMaxAge: "15m0s"}}
		for _, spec := range has.Tools {
			if slices.Contains(p.tools, spec.Name) {
				s := pluginserve.ToolSummary{Name: spec.Name, Read: spec.ReadOnly()}
				if !s.Read && p.plugin != "slack" {
					s.Approvals = 1
				}
				report.Manifest, report.Policy.Tools = append(report.Manifest, spec), append(report.Policy.Tools, s)
			}
		}
		for _, spec := range has.Triggers {
			if slices.Contains(p.triggers, spec.Name) {
				report.Triggers, report.Policy.Triggers = append(report.Triggers, spec), append(report.Policy.Triggers, pluginserve.TriggerSummary{Name: spec.Name})
			}
		}
		if len(report.Manifest) > 0 {
			report.ManifestDigest, report.TriggersDigest = pluginsdk.ManifestDigest(report.Manifest), pluginsdk.TriggersDigest(report.Triggers)
			hub.served[p.name] = report
		}
	}
	a.catalog.assets = map[string]*asset.Asset{}
	for _, x := range [][3]string{{"Pipeline", "airflow", "orders_daily"}, {"Pipeline", "airflow", "refunds_daily"}, {"Table", "postgresql", "orders"}, {"Table", "postgresql", "refunds"}, {"Table", "postgresql", "customers"}} {
		mrn := "mrn://asset/" + strings.ToLower(x[0]) + "/" + x[1] + "/" + x[2]
		a.catalog.assets[mrn] = &asset.Asset{MRN: &mrn, Name: &x[2], Type: x[0], Providers: []string{x[1]}}
	}
	a.svc.cfg.Defaults = Limits{MaxSteps: 30, MaxQueries: 20, MaxRows: 100, MaxTokens: 1000000, TimeoutSeconds: 600}
	a.models = &fakeModels{model: m, contextTokens: 32768}
	a.rebuild(hub, fakeBox{})
	a.svc.queries, a.svc.catalog = evalShop{a.queries}, evalCatalog{a.catalog}
	a.webhook(t, "loader")
	return a, hub
}

func evalOut(t *testing.T, name string, m *evalModel, v any) {
	t.Helper()
	dir := os.Getenv("MARMOT_EVAL_OUT")
	if dir == "" {
		return
	}
	body, _ := json.MarshalIndent(v, "", " ")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(string(body)+"\n\n"+strings.Join(m.log, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	m.log = nil
}

func evalRuns(t *testing.T, otherwise string) int {
	t.Helper()
	n, err := strconv.Atoi(evalSetting("RUNS", otherwise))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDraftEval(t *testing.T) {
	m := newEvalModel(t)
	a, _ := evalCompany(t, m)
	runs, set := evalRuns(t, "3"), evalSetting("SET", "all")
	passed := map[bool]int{}
	total := map[bool]int{}
	for _, c := range draftEvalCases {
		if (set == "tuning" && c.holdout) || (set == "holdout" && !c.holdout) {
			continue
		}
		good := 0
		var why []string
		for n := range runs {
			// A person may draft only so often
			a.clock = a.clock.Add(10 * time.Minute)
			d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: c.says, TimeZone: "Europe/Berlin"})
			failed := []string{fmt.Sprint(err)}
			if err == nil {
				failed = c.score(d)
			}
			evalOut(t, fmt.Sprintf("%s-%d", c.id, n+1), m, map[string]any{"says": c.says, "failed": failed, "draft": d})
			if len(failed) == 0 {
				good++
			}
			why = append(why, failed...)
		}
		passed[c.holdout], total[c.holdout] = passed[c.holdout]+good, total[c.holdout]+runs
		if c.holdout {
			why = nil
		}
		t.Logf("%-18s %d/%d %s", c.id, good, runs, strings.Join(why, "; "))
	}
	t.Logf("tuning %d/%d, holdout %d/%d, %d tokens in and %d out", passed[false], total[false], passed[true], total[true], m.in, m.out)
}

func TestChangeEval(t *testing.T) {
	m := newEvalModel(t)
	a, _ := evalCompany(t, m)
	good, runs := 0, evalRuns(t, "5")
	in := Input{Name: "Pause orders_daily", Prompt: "Pause the orders_daily DAG in Airflow so that the scheduler starts no new runs of it.", Trigger: Trigger{Type: TriggerManual},
		Actions: []ActionBinding{{Source: "airflow", Action: "pause_dag", Approvals: 1, Approvers: everyone()}}}
	task := a.mustCreate(t, in)
	for n := range runs {
		if _, err := a.svc.RunNow(t.Context(), a.alice, task.ID); err != nil {
			t.Fatal(err)
		}
		run := a.runOne(t)
		changes, _, err := a.actions.List(t.Context(), asUser(admin(a.adminU.ID)), actions.Filter{TaskID: task.ID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var asked []string
		for _, p := range changes {
			if p.RunID == run.ID {
				asked = append(asked, p.Source+"/"+p.Action+" "+p.Target)
			}
		}
		ok := run.Status == StatusSucceeded && run.Result != nil && slices.Equal(asked, []string{"airflow/pause_dag orders_daily"})
		if ok {
			good++
		}
		var refused []string
		for _, s := range run.Steps {
			if s.Status == "rejected" || s.Status == "error" {
				refused = append(refused, s.Summary)
			}
		}
		evalOut(t, fmt.Sprintf("change-%d", n+1), m, run)
		t.Logf("run %d: ok=%v, %s, proposed %v, %d steps, %s %s", n+1, ok, run.Status, asked, run.Usage.Steps, run.Error, strings.Join(refused, "; "))
	}
	t.Logf("change %d/%d, %d tokens in and %d out", good, runs, m.in, m.out)
}
