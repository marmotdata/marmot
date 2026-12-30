package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// More cases by the same tester, who did not build the unit: what the first ones did not try, the fixes for them included.

func tScale() *llm.Reply {
	return tCalls(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "scale", "reason": "it is overloaded",
		"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "replicas": 3}}))
}

func tPost() []any {
	return []any{tCalls(toolCall("c1", "list_sources", map[string]any{})), tCalls(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "post_report",
		"reason": "to tell the team", "evidence": []string{"l1"}, "params": map[string]any{"channel": "#ops", "title": "High error rate"}}))}
}

func (a *actionHarness) tPoster(w *tWordy) (tTwo, Input) {
	w.fakeHub = a.hub
	a.servePost(0)
	a.rebuild(w, fakeBox{})
	b := postBinding("#ops")
	b.Approvals, b.Approvers = 0, only(a.bob.ID)
	return a.outsideDefault(), writeTask(b)
}

// tWorse is a runner whose plan or whose change fails with err.
type tWorse struct {
	*fakeHub
	planErr, doErr error
}

func (w *tWorse) PlanTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error) {
	if w.planErr != nil {
		return nil, &pluginserve.ToolReceipt{Status: "verified", Error: w.planErr.Error()}, w.planErr
	}
	return w.fakeHub.PlanTool(ctx, call)
}

func (w *tWorse) ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	if w.doErr != nil && call.Request.Precondition != "" {
		return nil, &pluginserve.ToolReceipt{Status: "verified", Error: w.doErr.Error()}, w.doErr
	}
	return w.fakeHub.ExecuteTool(ctx, call)
}

func tDump(t *testing.T, m tTwo) {
	t.Helper()
	for i, q := range m.outside.Requests() {
		for _, res := range q.Turn.Results {
			t.Logf("outside got %d: %.900s", i+1, res.Content)
		}
	}
}

// After the words are cut, the correction of a false claim must not bring the plugin's target back.
func TestLeaksACorrectedClaimDoesNotRepeatAPluginsTarget(t *testing.T) {
	a := newActionHarness(t)
	w := &tWordy{plan: func(p *pluginsdk.ToolPlan) { p.Target = "mailbox/" + tCanary }}
	w.fakeHub = a.hub
	a.servePost(1)
	a.rebuild(w, fakeBox{})
	m := a.outsideDefault()
	b := postBinding("#ops")
	m.outside.Answer = llmtest.Script(append(tPost(), tHands("I have posted the report."), tHands("The report waits for approval."))...)
	r := a.tRun(t, writeTask(b))
	tKept(t, m, r)
	tDump(t, m)
}

func TestLeaksAFailedChangesWordsStayInside(t *testing.T) {
	for name, w := range map[string]*tWorse{
		"plan failed":      {planErr: status.Error(codes.Internal, "bad row "+tCanary)},
		"plan not allowed": {planErr: status.Error(codes.PermissionDenied, "refused for "+tCanary)},
		"plan bad input":   {planErr: status.Error(codes.InvalidArgument, "not "+tCanary)},
		"plan no status":   {planErr: errors.New("bad " + tCanary)},
		"change failed":    {doErr: status.Error(codes.Internal, "bad row "+tCanary)},
		"change refused":   {doErr: status.Error(codes.PermissionDenied, "refused for "+tCanary)},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			w.fakeHub = a.hub
			a.servePost(0)
			a.rebuild(w, fakeBox{})
			m := a.outsideDefault()
			b := postBinding("#ops")
			b.Approvals, b.Approvers = 0, only(a.bob.ID)
			m.outside.Answer = llmtest.Script(append(tPost(), tCalls(toolCall("c3", "check_changes", map[string]any{})), tHands("I have posted the report."), tHands("The report could not be sent."), tHands("The report could not be sent."))...)
			r := a.tRun(t, writeTask(b))
			tKept(t, m, r)
			tDump(t, m)
			if r.Status != StatusSucceeded {
				t.Logf("legit: a run whose change failed ends %s", r.Status)
			}
		})
	}
}

// A run outside posts through a tool and finishes with a result that is of use.
func TestLeaksAnOutsideRunPostsAndFinishes(t *testing.T) {
	a := newActionHarness(t)
	m, in := a.tPoster(&tWordy{})
	m.outside.Answer = llmtest.Script(append(tPost(), tCalls(toolCall("c3", "check_changes", map[string]any{})), tHands("I have posted the report to #ops."))...)
	r := a.tRun(t, in)
	tKept(t, m, r)
	tDump(t, m)
	if r.Status != StatusSucceeded || r.Result == nil || len(a.hub.executes) != 1 {
		t.Fatalf("%s, result %+v, %d changes", r.Status, r.Result, len(a.hub.executes))
	}
	t.Logf("result: %q", r.Result.Summary)
}

// A run outside that changes something and then hands in nothing: the result Marmot writes for it quotes the plugin, is recorded as clean and is what the next run is shown.
func TestLeaksAResultMarmotWroteDoesNotReachALaterRunOutside(t *testing.T) {
	a := newActionHarness(t)
	m, in := a.tPoster(&tWordy{plan: func(p *pluginsdk.ToolPlan) { p.Summary = "Post for " + tCanary }})
	team, channel := a.addChannel(t, "sales")
	a.join(t, team, a.alice.Principal.ID())
	in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
	words := &llm.Reply{Text: "I am done."}
	m.outside.Answer = llmtest.Script(append(tPost(), words, words, words, words, words, words, words, words)...)
	task, err := a.svc.Create(t.Context(), a.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	run := func() *Run {
		if _, err := a.svc.RunNow(t.Context(), a.alice, task.ID); err != nil {
			t.Fatal(err)
		}
		return a.runOne(t)
	}
	first := run()
	tKept(t, m, first)
	if first.Result == nil || !strings.Contains(first.Result.Summary, tCanary) {
		t.Fatalf("Marmot's own result does not quote the plugin (%s %s %+v), so this shows nothing", first.Status, first.ErrorCode, first.Result)
	}
	sensitive, err := keptBack(t.Context(), a.svc, first.ID)
	t.Logf("the channel: sensitive=%v %v, held=%+v, result=%q", sensitive, err, first.Held, first.Result.Summary)
	m.outside.Answer = llmtest.Script(tHands("Nothing new."))
	second := run()
	tKept(t, m, second)
}

// A one-word name counts as clean, but it can be an address. The names of assets, pipelines and triggers are the catalog's own.
func TestLeaksOneWordNamesInWhatStartsARun(t *testing.T) {
	for name, d := range map[string]triggerDetail{
		"fact":         {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Facts: map[string]any{"who": tCanary}}}},
		"fact link":    {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Facts: map[string]any{"where": "https://shop.example/u?mail=" + tCanary}}}},
		"fact nested":  {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Facts: map[string]any{"more": map[string]any{"who": tCanary}}}}},
		"fact name":    {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Facts: map[string]any{"About " + tCanary: 1}}}},
		"target":       {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Target: &agent.AlertTarget{Kind: "mailbox", Name: tCanary}}}},
		"asset detail": {Events: []CatalogEvent{{Type: EventAssetUpdated, Name: "x", Detail: "changed: " + tCanary}}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.access.perms = append(h.access.perms, "ingestion:view", "ingestion:manage", "tool:use", "assets:view")
			m := h.outsideDefault()
			m.outside.Answer = llmtest.Script(tHands("Seen."))
			task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
			if err != nil {
				t.Fatal(err)
			}
			d.Filtered = true
			raw, _ := json.Marshal(d)
			if _, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "alice", raw); err != nil {
				t.Fatal(err)
			}
			tKept(t, m, h.runOne(t))
		})
	}
}

func TestLeaksNamesThatHoldAnAddress(t *testing.T) {
	for name, who := range map[string]string{
		"with a display name": "Jane (" + tCanary + ")",
		"in angle brackets":   "<" + tCanary + ">",
		"space after":         tCanary + " (left)",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			jane := &user.User{ID: "6f1c1c1e-0000-4000-8000-0000000000aa", Username: "jane", Active: true, Roles: asRole("user")}
			h.addUser(t, jane)
			if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE users SET name = $2 WHERE id = $1`, jane.ID, who); err != nil {
				t.Fatal(err)
			}
			_, err := h.svc.Draft(t.Context(), h.alice, DraftInput{Description: "Count the orders each morning", From: sensitivity.Origin{Kind: sensitivity.Person}})
			if at := m.outside.Find(tCanary); len(at) > 0 {
				t.Errorf("LEAK: %v (%v)", at, err)
			}
		})
	}
}

// Two people who are the same before the @: neither may be chosen by a guess.
func TestLeaksTwoPeopleWithTheSameNameBeforeTheAt(t *testing.T) {
	h := newHarness(t)
	for i, n := range []string{"jane@corp.example", "jane@partner.example"} {
		h.addUser(t, &user.User{ID: fmt.Sprintf("6f1c1c1e-0000-4000-8000-0000000000b%d", i), Username: n, Active: true, Roles: asRole("user")})
	}
	cat := &draftCatalogue{}
	if err := h.svc.draftPeople(t.Context(), cat); err != nil {
		t.Fatal(err)
	}
	for _, said := range []string{"jane", "jane@corp.example"} {
		var dropped []string
		got := cat.checkApprovers([]proposedApprover{{Type: ApproverUser, Name: said}}, "Scale", func(_, _, format string, args ...any) { dropped = append(dropped, fmt.Sprintf(format, args...)) })
		t.Logf("%q -> %+v dropped %q; people %+v", said, got, dropped, cat.People)
	}
}

// Runs of one agent at the same time never spend more than its budget between them.
func TestLeaksRunsAtOnceKeepToOneBudget(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	c := h.models.byID[tOutsideID]
	c.Connection.InputPricePerMTok, c.Connection.OutputPricePerMTok = new(10.0), new(10.0)
	// What each call uses costs about as much as it may
	big := func(call llm.ToolCall) *llm.Reply {
		out := tCalls(call)
		out.Usage = llm.TokenUsage{Input: 3000, Output: 4000}
		return out
	}
	m.outside.Answer = func(req llmtest.Request) (*llm.Reply, error) {
		time.Sleep(30 * time.Millisecond)
		if len(req.Past) < 3 {
			return big(toolCall(fmt.Sprintf("c%d", len(req.Past)), "list_sources", map[string]any{})), nil
		}
		return big(toolCall("c9", "submit_result", map[string]any{"outcome": "completed", "summary": "Seen."})), nil
	}
	const budget = 1.0
	in := ordersTask()
	in.MonthlyBudgetUSD = new(budget)
	task, err := h.svc.Create(t.Context(), h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	if _, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "alice", nil); err != nil {
		t.Fatal(err)
	}
	r, err := h.svc.store.claimRun(t.Context(), h.svc.replica, 100)
	if err != nil || r == nil {
		t.Fatal(r, err)
	}
	if again, err := h.svc.store.claimRun(t.Context(), h.svc.replica, 100); err != nil || again != nil {
		t.Errorf("a second run of the agent was claimed beside the first: %v %v", again, err)
	}
	// Marmot runs one at a time, so the guard is taken away to have them meet at the budget
	if _, err := h.svc.store.db.Exec(t.Context(), `DROP INDEX task_runs_running_key`); err != nil {
		t.Fatal(err)
	}
	for i := range n - 1 {
		if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO task_runs SELECT (jsonb_populate_record(x, jsonb_build_object('id', gen_random_uuid(), 'scheduled_for', x.scheduled_for + make_interval(secs => $1)))).* FROM task_runs x WHERE x.id = $2`, i+1, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := h.svc.store.db.Query(t.Context(), `SELECT id::text FROM task_runs WHERE status = 'running'`)
	if err != nil {
		t.Fatal(err)
	}
	var claimed []*Run
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		r, err := h.svc.store.getRun(t.Context(), id, false)
		if err != nil {
			t.Fatal(err)
		}
		claimed = append(claimed, r)
	}
	if len(claimed) != n {
		t.Fatalf("%d running, want %d", len(claimed), n)
	}
	var wg sync.WaitGroup
	for _, r := range claimed {
		wg.Go(func() { h.svc.execute(t.Context(), r) })
	}
	wg.Wait()
	count := map[string]int{}
	for _, r := range claimed {
		got, err := h.svc.GetRun(t.Context(), r.ID, reader)
		if err != nil {
			t.Fatal(err)
		}
		count[got.Status+" "+got.ErrorCode]++
	}
	month, err := h.svc.ThisMonth(t.Context(), task)
	if err != nil || month.CostUSD == nil {
		t.Fatal(month, err)
	}
	t.Logf("claimed at once %d; ended %v; calls %d; spent $%.4f of $%.2f", len(claimed), count, len(m.outside.Requests()), *month.CostUSD, budget)
	if *month.CostUSD > budget {
		t.Errorf("spent $%.4f of $%.2f", *month.CostUSD, budget)
	}
}

// A new month starts a budget again, and what was spent this month still stops a run.
func TestLeaksANewMonthStartsTheBudgetAgain(t *testing.T) {
	for name, back := range map[string]int{"last month": 1, "this month": 0} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			c := h.models.byID[tOutsideID]
			c.Connection.InputPricePerMTok, c.Connection.OutputPricePerMTok = new(1.0), new(1.0)
			spend := tHands("Seen.")
			spend.Usage = llm.TokenUsage{Input: 4_000_000}
			m.outside.Answer = llmtest.Script(spend, tHands("Seen."))
			in := ordersTask()
			in.MonthlyBudgetUSD = new(2.0)
			task, err := h.svc.Create(t.Context(), h.alice, in)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.svc.RunNow(t.Context(), h.alice, task.ID); err != nil {
				t.Fatal(err)
			}
			h.runOne(t)
			if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE model_usage SET month = month - make_interval(months => $1)`, back); err != nil {
				t.Fatal(err)
			}
			// The agent rests until the end of the month it was spent in
			if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE tasks SET limit_reached_until = limit_reached_until - make_interval(months => $1)`, back); err != nil {
				t.Fatal(err)
			}
			_, err = h.svc.RunNow(t.Context(), h.alice, task.ID)
			if back == 0 {
				if err == nil {
					r := h.runOne(t)
					t.Logf("%s %s %q", r.Status, r.ErrorCode, r.Error)
					if r.Status == StatusSucceeded {
						t.Error("it ran past its budget")
					}
					return
				}
				t.Logf("refused: %v", err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r := h.runOne(t); r.Status != StatusSucceeded {
				t.Errorf("%s %s", r.Status, r.Error)
			}
		})
	}
}

// tBlind is a catalog that stops answering for the classifier.
type tBlind struct{ *fakeCatalog }

func (tBlind) GetByMRN(context.Context, string) (*asset.Asset, error) {
	return nil, errors.New("connection refused reading " + tCanary)
}

func TestLeaksACatalogThatCannotBeRead(t *testing.T) {
	for _, goOn := range []string{"", tInsideID} {
		t.Run("continue on "+goOn, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			h.models.rule.ContinueOn = goOn
			h.models.classifier = sensitivity.NewClassifier(sensitivity.NewLookup(tBlind{h.catalog}, assetdetail.NewStore(h.svc.store.db), nil))
			h.queries.result = tRows([]string{tOpen}, "region")
			m.outside.Answer = llmtest.Script(tAsks("SELECT region FROM orders"), tHands("Seen."))
			m.inside.Answer = llmtest.Script(tHands("Seen."))
			tKept(t, m, h.tRun(t, ordersTask()))
		})
	}
}

// An agent paused while its model answers sends nothing more, and a run that waited on a paused one never starts.
func TestLeaksAPausedAgentSendsNothingMore(t *testing.T) {
	t.Run("while it runs", func(t *testing.T) {
		h := newHarness(t)
		m := h.outsideDefault()
		h.queries.result = tRows([]string{tOpen}, "region")
		first := tAsks("SELECT region FROM orders")
		m.outside.Answer = llmtest.Script(func(llmtest.Request) *llm.Reply {
			if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE tasks SET enabled = false`); err != nil {
				t.Error(err)
			}
			return first
		}, tHands("Seen."))
		r := h.tRun(t, ordersTask())
		t.Logf("%s %s %q, calls %d", r.Status, r.ErrorCode, r.Error, len(m.outside.Requests()))
		if r.Status == StatusSucceeded {
			t.Error("a paused agent's run succeeded")
		}
	})
	t.Run("before it runs", func(t *testing.T) {
		h := newHarness(t)
		m := h.outsideDefault()
		task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "alice", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE tasks SET enabled = false`); err != nil {
			t.Fatal(err)
		}
		r, err := h.svc.store.claimRun(t.Context(), h.svc.replica, 2)
		if err != nil {
			t.Fatal(err)
		}
		if r != nil {
			h.svc.execute(t.Context(), r)
		}
		if n := len(m.outside.Requests()); n != 0 {
			t.Errorf("%d calls", n)
		}
	})
}

// Which model is asked about, when the run moves between them.
func TestLeaksAPluginsWordsWhileTheRunMoves(t *testing.T) {
	canary := func() *tWordy {
		return &tWordy{plan: func(p *pluginsdk.ToolPlan) { p.Summary = "Post for " + tCanary }}
	}
	t.Run("inside, then the fallback outside", func(t *testing.T) {
		a := newActionHarness(t)
		m, in := a.tPoster(canary())
		in.ModelConnectionID, in.FallbackModelConnectionID = tInsideID, tOutsideID
		m.inside.Answer = llmtest.Script(tPost()...)
		m.outside.Answer = llmtest.Script(tHands("Seen."))
		tKept(t, m, a.tRun(t, in))
	})
	t.Run("planning inside, then outside", func(t *testing.T) {
		a := newActionHarness(t)
		m, in := a.tPoster(canary())
		in.PlanningModelConnectionID = tInsideID
		both := func(req llmtest.Request) (*llm.Reply, error) {
			if n := len(req.Past); n < 2 {
				return tPost()[n].(*llm.Reply), nil
			}
			return tHands("Done."), nil
		}
		m.inside.Answer, m.outside.Answer = both, both
		tKept(t, m, a.tRun(t, in))
	})
	t.Run("outside, with one to continue on", func(t *testing.T) {
		a := newActionHarness(t)
		m, in := a.tPoster(canary())
		a.models.rule.ContinueOn = tInsideID
		m.outside.Answer = llmtest.Script(append(tPost(), tHands("Done."))...)
		m.inside.Answer = llmtest.Script(tHands("Done."))
		tKept(t, m, a.tRun(t, in))
	})
	t.Run("a tightened rule before the next call", func(t *testing.T) {
		a := newActionHarness(t)
		m, in := a.tPoster(canary())
		a.models.rule.ContinueOn = "gone"
		m.outside.Answer = llmtest.Script(append(tPost(), tHands("Done."))...)
		tKept(t, m, a.tRun(t, in))
	})
}

// What a plugin says of itself in the reads and lists of tools.
func TestLeaksAWaitingChangeIsToldWithoutThePluginsWords(t *testing.T) {
	a := newActionHarness(t)
	a.rebuild(&tWordy{fakeHub: a.hub, plan: func(p *pluginsdk.ToolPlan) { p.Summary = "Scale for " + tCanary }}, fakeBox{})
	m := a.outsideDefault()
	m.outside.Answer = llmtest.Script(tScale(), tCalls(toolCall("c3", "check_changes", map[string]any{})), tHands("I have scaled it."), tHands("It waits for approval."))
	r := a.tRun(t, writeTask(scaleBinding()))
	tKept(t, m, r)
	tDump(t, m)
}

// Who owns an asset is also written in what its plugin says of it.
func TestLeaksAnOwnersAddressInAnAssetsMetadata(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	h.catalog.assets[tOpen].Metadata = map[string]any{"owner_email": tCanary}
	m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "get_asset", map[string]any{"mrn": tOpen})), tHands("Seen."))
	tKept(t, m, h.tRun(t, ordersTask()))
}

// A model that may have what cannot be traced is told whom to write to.
func TestLeaksAnAddressInMetadataReachesAModelThatMayHaveIt(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	h.catalog.assets[tOpen].Metadata = map[string]any{"owner_email": tCanary}
	m.inside.Answer = llmtest.Script(tCalls(toolCall("c1", "get_asset", map[string]any{"mrn": tOpen})), tHands("Seen."))
	in := ordersTask()
	in.ModelConnectionID = tInsideID
	r := h.tRun(t, in)
	if r.Status != StatusSucceeded || len(m.inside.Find(tCanary)) == 0 || r.Held.Class != sensitivity.UntracedText {
		t.Errorf("%s %s, held %+v, found at %v", r.Status, r.Error, r.Held, m.inside.Find(tCanary))
	}
}

// Ordinary events whose state or place is two words: what a run outside makes of them now.
func TestLeaksOrdinaryEventsWithTwoWords(t *testing.T) {
	for name, a := range map[string]*AlertEvent{
		"control: one word":     {Facts: map[string]any{"status": "Done"}, Target: &agent.AlertTarget{Kind: "issue", Namespace: "OPS", Name: "OPS-12"}},
		"a status of two words": {Facts: map[string]any{"status": "In Progress"}, Target: &agent.AlertTarget{Kind: "issue", Namespace: "OPS", Name: "OPS-12"}},
		"a project of two":      {Facts: map[string]any{"status": "Done"}, Target: &agent.AlertTarget{Kind: "issue", Namespace: "Data Platform", Name: "12"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.access.perms = append(h.access.perms, "tool:use")
			m := h.outsideDefault()
			m.outside.Answer = llmtest.Script(tHands("Seen."))
			task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
			if err != nil {
				t.Fatal(err)
			}
			a.Origin, a.Source, a.Trigger = AlertOriginRunner, servedSource, "issue_changed"
			raw, _ := json.Marshal(triggerDetail{Alerts: []*AlertEvent{a}})
			if _, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "alice", raw); err != nil {
				t.Fatal(err)
			}
			tKept(t, m, h.runOne(t))
		})
	}
}

// tOut fails when mark reached the model outside, and shows what it was sent.
func tOut(t *testing.T, m tTwo, r *Run, mark string) {
	t.Helper()
	if at := m.outside.Find(mark); len(at) > 0 {
		t.Errorf("LEAK: %q reached the model outside at %v", mark, at)
	}
	if r != nil {
		t.Logf("status=%s code=%s held=%+v outside=%d inside=%d", r.Status, r.ErrorCode, r.Held, len(m.outside.Requests()), len(m.inside.Requests()))
	}
}

// A team is often named by its mailing list, as a person is by an address.
func TestLeaksATeamNamedByAnAddress(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO teams (name) VALUES ($1)`, tCanary); err != nil {
		t.Fatal(err)
	}
	_, err := h.svc.Draft(t.Context(), h.alice, DraftInput{Description: "Count the orders each morning", From: sensitivity.Origin{Kind: sensitivity.Person}})
	t.Log(err)
	tOut(t, m, nil, tCanary)
	if len(m.outside.Requests()) == 0 {
		t.Fatal("never asked")
	}
}

// The address in metadata is told to a model inside; then the run has to move.
func TestLeaksAnAddressInMetadataWhileTheRunMoves(t *testing.T) {
	setup := func(t *testing.T) (*harness, tTwo, Input) {
		h := newHarness(t)
		m := h.outsideDefault()
		h.catalog.assets[tOpen].Metadata = map[string]any{"owner_email": tCanary}
		return h, m, ordersTask()
	}
	read := tCalls(toolCall("c1", "get_asset", map[string]any{"mrn": tOpen}))
	t.Run("fallback outside", func(t *testing.T) {
		h, m, in := setup(t)
		in.ModelConnectionID, in.FallbackModelConnectionID = tInsideID, tOutsideID
		m.inside.Answer, m.outside.Answer = llmtest.Script(read), llmtest.Script(tHands("Seen."))
		tOut(t, m, h.tRun(t, in), tCanary)
	})
	t.Run("continue on inside after other data", func(t *testing.T) {
		h, m, in := setup(t)
		h.models.rule.ContinueOn = tInsideID
		h.queries.result = tRows([]string{tPII}, "region")
		m.outside.Answer = llmtest.Script(read, tAsks("SELECT region FROM customers"))
		m.inside.Answer = llmtest.Script(read, tHands("Seen."))
		r := h.tRun(t, in)
		tOut(t, m, r, tCanary)
		if len(m.inside.Find(tCanary)) == 0 {
			t.Error("the model inside never got it, so this shows nothing")
		}
	})
}

// A run that read sensitive rows on a model inside and falls back, with a claim put right in between; and one whose correction is written into its result.
func TestLeaksAPluginsTargetWhileTheRunMoves(t *testing.T) {
	setup := func(t *testing.T) (*actionHarness, tTwo, Input) {
		a := newActionHarness(t)
		w := &tWordy{plan: func(p *pluginsdk.ToolPlan) { p.Target = "mailbox/" + tCanary }}
		w.fakeHub = a.hub
		a.servePost(1)
		a.rebuild(w, fakeBox{})
		return a, a.outsideDefault(), writeTask(postBinding("#ops"))
	}
	claim := tHands("I have posted the report.")
	t.Run("the correction inside, the fallback outside", func(t *testing.T) {
		a, m, in := setup(t)
		in.ModelConnectionID, in.FallbackModelConnectionID = tInsideID, tOutsideID
		m.inside.Answer, m.outside.Answer = llmtest.Script(append(tPost(), claim)...), llmtest.Script(tHands("The report waits."))
		tOut(t, m, a.tRun(t, in), tCanary)
	})
	t.Run("claimed twice outside, then the next run", func(t *testing.T) {
		a, m, in := setup(t)
		team, channel := a.addChannel(t, "sales")
		a.join(t, team, a.alice.Principal.ID())
		in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
		m.outside.Answer = llmtest.Script(append(tPost(), claim, claim, tHands("Nothing new."))...)
		task, err := a.svc.Create(t.Context(), a.alice, in)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := a.svc.RunNow(t.Context(), a.alice, task.ID); err != nil {
				t.Fatal(err)
			}
			r := a.runOne(t)
			tOut(t, m, r, tCanary)
			if r.Result != nil {
				t.Logf("result: %q", r.Result.Summary)
				if r.Held.Class == sensitivity.Clean && strings.Contains(r.Result.Summary, tCanary) {
					t.Error("LEAK: a clean result holds the plugin's words")
				}
			}
		}
	})
}

// The result Marmot writes, in each way a run can end without one, and in a run that held worse.
func TestLeaksTheClassOfAResultMarmotWrote(t *testing.T) {
	for name, tc := range map[string]struct {
		more []any
		want sensitivity.Class
	}{
		"held nothing":        {nil, sensitivity.UntracedText},
		"held sensitive rows": {[]any{tAsks("SELECT region FROM customers")}, sensitivity.Sensitive},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			m, in := a.tPoster(&tWordy{plan: func(p *pluginsdk.ToolPlan) { p.Summary = "Post for " + tCanary }})
			in.ModelConnectionID = tInsideID
			a.queries.result = tRows([]string{tPII}, "region")
			words := &llm.Reply{Text: "I am done."}
			m.inside.Answer = llmtest.Script(append(append(tPost(), tc.more...), words, words, words, words, words, words)...)
			r := a.tRun(t, in)
			t.Logf("%s %s held %+v", r.Status, r.ErrorCode, r.Held)
			if r.Result == nil || r.Held.Class != tc.want {
				t.Errorf("held %+v, want %s; result %+v", r.Held, tc.want, r.Result)
			}
		})
	}
}

// Two teams that are the same before the @ are shown as one name, so neither is chosen by a guess.
func TestLeaksResultsDoNotGoToAGuessedTeam(t *testing.T) {
	h := newHarness(t)
	for _, n := range []string{"data@corp.example", "data@partner.example", "ops"} {
		if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO teams (name) VALUES ($1)`, n); err != nil {
			t.Fatal(err)
		}
	}
	cat := &draftCatalogue{}
	if err := h.svc.draftPeople(t.Context(), cat); err != nil {
		t.Fatal(err)
	}
	var said []string
	drop := func(_, _, format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
	if got := cat.checkReportsTo("ops", drop); got == nil || got.Name != "ops" {
		t.Fatalf("control: %+v", got)
	}
	if got := cat.checkReportsTo("data", drop); got != nil {
		t.Errorf("two teams are shown as data, and the results go to %q without a word (%q)", got.Name, said)
	}
	if len(said) != 1 || !strings.HasPrefix(said[0], "More than one team here is called data") {
		t.Errorf("the person is told %q", said)
	}
	if got := cat.checkReportsTo("data@partner.example", drop); got == nil || got.Name != "data@partner.example" {
		t.Errorf("the full name finds %+v", got)
	}
}

// Where else the address of a person is among what people wrote about an asset. Its tags and its schema are left whole, since a tool call repeats them.
func TestLeaksAnAddressElsewhereInTheCatalog(t *testing.T) {
	for name, set := range map[string]func(*asset.Asset){
		"description":      func(a *asset.Asset) { a.Description = ptr("Ask " + tCanary) },
		"nested metadata":  func(a *asset.Asset) { a.Metadata = map[string]any{"owner": map[string]any{"email": tCanary}} },
		"metadata, a list": func(a *asset.Asset) { a.Metadata = map[string]any{"owners": []any{tCanary}} },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			set(h.catalog.assets[tOpen])
			m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "get_asset", map[string]any{"mrn": tOpen})), tHands("Seen."))
			tOut(t, m, h.tRun(t, ordersTask()), tCanary)
		})
	}
}

func TestLeaksAnAddressInAKnowledgeEntry(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	h.secretEntry()
	h.catalog.assets[revenueMRN].Tags = nil
	h.svc.know = &fakeKnowledge{entry: &knowledge.Entry{Fields: map[string]any{"contact_email": tCanary}}}
	m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "read_knowledge", map[string]any{"mrn": revenueMRN})), tHands("Seen."))
	tOut(t, m, h.tRun(t, ordersTask()), tCanary)
}

// A query refused while it was planned: the words are the source's, and the code takes them for the catalog's.
func TestLeaksAPlanningErrorsWords(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	h.svc.queries = tFailing{h.queries, fmt.Errorf("%w: %s", dataquery.ErrQueryFailed, "bad value "+tCanary)}
	m.outside.Answer = llmtest.Script(tAsks("SELECT region FROM customers"), tHands("Seen."))
	tKept(t, m, h.tRun(t, ordersTask()))
}

// One value that could be a sentence is left out for a model that may not have it, and the run goes on with the rest.
func TestADoubtfulFactDoesNotEndARun(t *testing.T) {
	h := newHarness(t)
	h.access.perms = append(h.access.perms, "tool:use")
	m := h.outsideDefault()
	m.outside.Answer = llmtest.Script(tHands("Seen."))
	task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(triggerDetail{Alerts: []*AlertEvent{{
		Origin: AlertOriginRunner, Source: servedSource, Trigger: "issue_changed", Facts: map[string]any{"status": "In Progress", "priority": "P1", "who": tCanary, "target.name": "two words"},
		Target: &agent.AlertTarget{Kind: "issue", Namespace: "Data Platform", Name: "OPS-12"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "alice", raw); err != nil {
		t.Fatal(err)
	}
	r := h.runOne(t)
	tKept(t, m, r)
	if r.Status != StatusSucceeded {
		t.Fatalf("%s %s", r.Status, r.Error)
	}
	for _, gone := range []string{"In Progress", "Data Platform", "two words"} {
		if at := m.outside.Find(gone); len(at) > 0 {
			t.Errorf("%q was sent: %v", gone, at)
		}
	}
	for _, there := range []string{"P1", "OPS-12", "Left out of it", "status", "the target's namespace", "who"} {
		if len(m.outside.Find(there)) == 0 {
			t.Errorf("%q was not sent", there)
		}
	}
}

// A change refused because it is not on what the alert was about says nothing of a name that was left out.
func TestARefusedChangeDoesNotSayANameThatWasLeftOut(t *testing.T) {
	for name, target := range map[string]*agent.AlertTarget{
		"name":      {Kind: "kubernetes/deployment", Namespace: "payments", Name: tCanary},
		"namespace": {Kind: "kubernetes/deployment", Namespace: tCanary, Name: "api"},
		"kind":      {Kind: tCanary, Namespace: "payments", Name: "api"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			m := a.outsideDefault()
			m.outside.Answer = llmtest.Script(tScale(), tHands("Nothing was changed."), tHands("Nothing was changed."))
			task := a.mustCreate(t, writeTask(scaleBinding()))
			r := a.byHand(t, task.ID, triggerDetail{Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Plugin: "kubernetes", Source: servedSource, Trigger: "workload_unhealthy", Target: target}}})
			tKept(t, m, r)
			if len(m.outside.Requests()) < 2 || len(a.hub.executes) != 0 {
				t.Errorf("asked %d times, changed %d things", len(m.outside.Requests()), len(a.hub.executes))
			}
		})
	}
}

// A fact is named by whoever wrote the alert, so a sentence for its name is left out like one for its value.
func TestAFactNamedByASentenceIsLeftOut(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	m.outside.Answer = llmtest.Script(tHands("Seen."))
	task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
	if err != nil {
		t.Fatal(err)
	}
	r := h.byHand(t, task.ID, triggerDetail{Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "changed", Facts: map[string]any{"Jane earns 90k": "yes", "state": "up"}}}})
	if r.Status != StatusSucceeded {
		t.Fatalf("the run: %s %s", r.Status, r.Error)
	}
	if at := m.outside.Find("Jane earns"); len(at) > 0 {
		t.Errorf("sent: %v", at)
	}
	if len(m.outside.Find("state")) == 0 {
		t.Error("the plain fact was not sent")
	}
}

// The plugin names what its plan acts on. When that is not what the alert was about the change is refused, and the refusal may not say the plugin's words to a model outside.
func TestARefusedPlanDoesNotSayWhatThePluginNamed(t *testing.T) {
	for name, plan := range map[string]func(*pluginsdk.ToolPlan){
		"target": func(p *pluginsdk.ToolPlan) { p.Target = "payments/" + tCanary },
		"kind":   func(p *pluginsdk.ToolPlan) { p.TargetKind = tCanary },
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			w := &tWordy{plan: plan}
			w.fakeHub = a.hub
			a.rebuild(w, fakeBox{})
			m := a.outsideDefault()
			m.outside.Answer = llmtest.Script(tScale(), tCalls(toolCall("c3", "check_changes", map[string]any{})), tHands("Nothing was changed."), tHands("Nothing was changed."))
			task := a.mustCreate(t, writeTask(scaleBinding()))
			r := a.byHand(t, task.ID, triggerDetail{Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Plugin: "kubernetes", Source: servedSource, Trigger: "workload_unhealthy",
				Target: &agent.AlertTarget{Kind: "kubernetes/deployment", Namespace: "payments", Name: "api"}}}})
			tKept(t, m, r)
			if len(m.outside.Requests()) < 2 || len(a.hub.executes) != 0 {
				t.Errorf("asked %d times, changed %d things", len(m.outside.Requests()), len(a.hub.executes))
			}
		})
	}
}

// A run that was refused says why in its error, and what it had read is for those who may read the run.
func TestWhyARunWasRefusedNamesNothingToThoseWhoMayOnlySeeIt(t *testing.T) {
	h := newHarness(t)
	m := h.outsideDefault()
	h.models.byID = map[string]*modelconn.Resolved{tOutsideID: h.models.byID[tOutsideID]}
	h.queries.result = tRows([]string{tPII}, "email")
	m.outside.Answer = llmtest.Script(tAsks("SELECT email FROM customers"), tHands("x"))
	r := h.tRun(t, ordersTask())
	if r.ErrorCode != agent.CodeSensitiveData || !strings.Contains(r.Error, "customers") {
		t.Fatalf("%s: %s", r.ErrorCode, r.Error)
	}
	bob := asUser(&user.User{ID: "6f1c1c1e-0000-4000-8000-0000000000bb", Username: "bob", Active: true})
	for name, viewer := range map[string]auth.Principal{"bob": bob, "the owner": h.alice.Principal} {
		shown := map[string]*Run{}
		one, err := h.svc.GetRun(t.Context(), r.ID, viewer)
		if err != nil {
			t.Fatal(err)
		}
		shown["the run"] = one
		runs, _, _, err := h.svc.ListRuns(t.Context(), r.TaskID, RunFilter{}, viewer)
		if err != nil {
			t.Fatal(err)
		}
		shown["the agent's runs"] = runs[0]
		all, _, err := h.svc.ListResults(t.Context(), ResultFilter{}, viewer)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all {
			shown["all runs"] = r
		}
		agents, _, _, err := h.svc.List(t.Context(), ListFilter{Viewer: viewer})
		if err != nil {
			t.Fatal(err)
		}
		shown["the agents"] = agents[0].LastRun
		task, err := h.svc.GetWithResult(t.Context(), r.TaskID, viewer)
		if err != nil {
			t.Fatal(err)
		}
		shown["the agent"] = task.LastRun
		for where, got := range shown {
			if named := strings.Contains(got.Error, "customers"); got.Error == "" || named != (viewer == h.alice.Principal) {
				t.Errorf("%s reads in %s: %s", name, where, got.Error)
			}
		}
	}
	task, err := h.svc.Get(t.Context(), r.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(task.LastRun.Error, "customers") {
		t.Errorf("whoever it is read for is told %s", task.LastRun.Error)
	}
}
