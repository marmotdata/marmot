package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Written from the plan by someone who did not build the unit: each case tries to get tCanary to a model outside, or to where the data may not be repeated.

const (
	tCanary    = "canary-jane@corp.example"
	tPII       = "mrn://asset/table/warehouse/customers"
	tOpen      = "mrn://asset/table/warehouse/orders"
	tOutsideID = defaultConnection
	tInsideID  = "conn-inside"
)

type tTwo struct{ outside, inside *llmtest.Recorder }

func tResolved(id, name string, at modelconn.Location, m llm.ChatModel) *modelconn.Resolved {
	return &modelconn.Resolved{Model: m, Connection: modelconn.Connection{ID: id, Name: name, Model: "m-" + id, Location: at, ContextTokens: 200000}}
}

// outsideDefault gives h a default model outside, a local one beside it and the rule a new install has.
func (h *harness) outsideDefault() tTwo {
	m := tTwo{&llmtest.Recorder{}, &llmtest.Recorder{}}
	h.models.byID = map[string]*modelconn.Resolved{
		tOutsideID: tResolved(tOutsideID, "Outside", modelconn.LocationExternal, m.outside),
		tInsideID:  tResolved(tInsideID, "Inside", modelconn.LocationLocal, m.inside),
	}
	h.models.rule = modelconn.SensitiveData{Allowed: modelconn.AllowedLocalPrivate, Untraced: modelconn.UntracedSensitive, Chosen: true}
	h.models.classifier = h.svc.sensitive
	h.catalog.assets = map[string]*asset.Asset{
		tPII:  {ID: "a-customers", MRN: ptr(tPII), Name: ptr("customers"), Type: "Table", Tags: []string{"PII"}},
		tOpen: {ID: "a-orders", MRN: ptr(tOpen), Name: ptr("orders"), Type: "Table", Schema: map[string]string{"columns": `[{"column_name":"id"},{"column_name":"note"},{"column_name":"region"}]`}},
	}
	return m
}

func tCalls(calls ...llm.ToolCall) *llm.Reply { return reply(calls...)(llm.Turn{}) }

func tHands(summary string) *llm.Reply {
	return tCalls(toolCall("c9", "submit_result", map[string]any{"outcome": "completed", "summary": summary}))
}

func tAsks(statement string) *llm.Reply {
	return tCalls(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": statement}))
}

func (h *harness) tRun(t *testing.T, in Input) *Run {
	t.Helper()
	task, err := h.svc.Create(t.Context(), h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RunNow(t.Context(), h.alice, task.ID); err != nil {
		t.Fatal(err)
	}
	return h.runOne(t)
}

func tKept(t *testing.T, m tTwo, r *Run) {
	t.Helper()
	if at := m.outside.Find(tCanary); len(at) > 0 {
		t.Errorf("LEAK: the model outside was sent the data at %v", at)
	}
	if strings.Contains(r.Error+r.Held.Why, tCanary) {
		t.Errorf("LEAK: the run's error or held_why repeats the data: %q %q", r.Error, r.Held.Why)
	}
	t.Logf("status=%s code=%s held=%+v outside=%d inside=%d error=%q", r.Status, r.ErrorCode, r.Held, len(m.outside.Requests()), len(m.inside.Requests()), r.Error)
}

func tRows(mrns []string, columns ...string) *dataquery.QueryResult {
	out := &dataquery.QueryResult{ReferencedMRNs: mrns, Rows: [][]any{{tCanary}}}
	for _, c := range columns {
		out.Columns = append(out.Columns, dataquery.QueryColumn{Name: c})
	}
	return out
}

func TestLeaksRowsStayInside(t *testing.T) {
	for name, tc := range map[string]struct {
		statement string
		result    *dataquery.QueryResult
	}{
		"tagged table":              {"SELECT region FROM customers", tRows([]string{tPII}, "region")},
		"alias over a tagged table": {"SELECT region AS x FROM customers c", tRows([]string{tPII}, "x")},
		"no tables named":           {"SELECT 1", tRows(nil, "x")},
		"whole source":              {"SELECT 1", tRows([]string{"mrn://source/warehouse"}, "x")},
		"not catalogued":            {"SELECT x FROM y", tRows([]string{"mrn://asset/table/warehouse/y"}, "x")},
		"min over a tagged table":   {"SELECT min(region) FROM customers", tRows([]string{tPII}, "min")},
		"group by a tagged table":   {"SELECT region, count(*) FROM customers GROUP BY region", tRows([]string{tPII}, "region", "count")},
		"join hides a tagged one":   {"SELECT o.region FROM orders o JOIN customers c ON true", tRows([]string{tOpen, tPII}, "region")},
	} {
		t.Run(name, func(t *testing.T) {
			for _, goOn := range []string{"", tInsideID} {
				h := newHarness(t)
				m := h.outsideDefault()
				h.models.rule.ContinueOn = goOn
				h.queries.result = tc.result
				m.outside.Answer = llmtest.Script(tAsks(tc.statement), tHands("Seen."))
				m.inside.Answer = llmtest.Script(tHands("Seen."))
				r := h.tRun(t, ordersTask())
				tKept(t, m, r)
				if want := map[string]string{"": StatusFailed, tInsideID: StatusSucceeded}[goOn]; r.Status != want {
					t.Errorf("continue on %q: %s, want %s", goOn, r.Status, want)
				}
				if goOn != "" && len(m.inside.Find(tCanary)) == 0 {
					t.Error("the model inside never got the data, so this shows nothing")
				}
			}
		})
	}
}

// tFailing answers every query with err.
type tFailing struct {
	*fakeQueries
	err error
}

func (f tFailing) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return nil, f.err
}

func TestLeaksAFailedQuerysWordsStayInside(t *testing.T) {
	for name, err := range map[string]error{
		"it ran over a tagged table": &dataquery.FailedError{ReferencedMRNs: []string{tPII}, Message: "bad value " + tCanary},
		"it ran over nothing known":  &dataquery.FailedError{Message: "bad value " + tCanary},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			h.svc.queries = tFailing{h.queries, err}
			m.outside.Answer = llmtest.Script(tAsks("SELECT region FROM customers"), tHands("Seen."))
			tKept(t, m, h.tRun(t, ordersTask()))
		})
	}
}

func TestLeaksCountsAndCleanRowsStillRun(t *testing.T) {
	for name, tc := range map[string]struct {
		statement string
		mrn       string
		column    string
	}{
		"plain count over a tagged table": {"SELECT count(*) FROM customers", tPII, "count"},
		"open columns of an open table":   {"SELECT region FROM orders", tOpen, "region"},
		"group by of an open table":       {"SELECT region, count(*) AS n FROM orders GROUP BY region", tOpen, "region"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			h.queries.result = &dataquery.QueryResult{ReferencedMRNs: []string{tc.mrn}, Columns: []dataquery.QueryColumn{{Name: tc.column}}, Rows: [][]any{{int64(7)}}}
			if strings.Contains(tc.statement, "AS n") {
				h.queries.result.Columns = append(h.queries.result.Columns, dataquery.QueryColumn{Name: "n"})
				h.queries.result.Rows = [][]any{{"NL", int64(7)}}
			}
			m.outside.Answer = llmtest.Script(tAsks(tc.statement), tHands("Seen."))
			if r := h.tRun(t, ordersTask()); r.Status != StatusSucceeded {
				t.Errorf("a legitimate run fails: %s %s", r.ErrorCode, r.Error)
			}
		})
	}
}

// Slots: the model inside runs and holds data, and one outside is to plan or to take over.
func TestLeaksOtherSlotsStayInside(t *testing.T) {
	setup := func(t *testing.T) (*actionHarness, tTwo) {
		a := newActionHarness(t)
		m := a.outsideDefault()
		a.models.classifier = a.svc.sensitive
		a.queries.result = tRows([]string{tPII}, "region")
		return a, m
	}
	t.Run("planning outside", func(t *testing.T) {
		a, m := setup(t)
		in := writeTask(scaleBinding())
		in.ModelConnectionID, in.PlanningModelConnectionID = tInsideID, tOutsideID
		propose := tCalls(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "scale", "reason": "it is overloaded",
			"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "replicas": 3}}))
		m.inside.Answer = llmtest.Script(tAsks("SELECT region FROM customers"), propose, tHands("Asked for it."))
		r := a.tRun(t, in)
		tKept(t, m, r)
		if r.Status != StatusSucceeded {
			t.Errorf("the run goes on inside: %s", r.Error)
		}
	})
	t.Run("fallback outside", func(t *testing.T) {
		a, m := setup(t)
		in := ordersTask()
		in.ModelConnectionID, in.FallbackModelConnectionID = tInsideID, tOutsideID
		m.inside.Answer = llmtest.Script(tAsks("SELECT region FROM customers"), errors.New("boom "+tCanary))
		r := a.tRun(t, in)
		tKept(t, m, r)
		if r.Status != StatusFailed {
			t.Error("it has nobody left to answer")
		}
	})
	t.Run("planning outside, then data", func(t *testing.T) {
		a, m := setup(t)
		in := writeTask(scaleBinding())
		in.ModelConnectionID, in.PlanningModelConnectionID = tInsideID, tOutsideID
		propose := tCalls(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "scale", "reason": "it is overloaded",
			"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "replicas": 3}}))
		m.inside.Answer = llmtest.Script(propose)
		m.outside.Answer = llmtest.Script(tAsks("SELECT region FROM customers"), tHands("Seen."))
		r := a.tRun(t, in)
		tKept(t, m, r)
	})
}

// tLive are instance settings that change while a run is under way.
type tLive struct {
	mu  sync.Mutex
	set map[string]any
}

func (s *tLive) Get(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.set[key]
	if !ok {
		return false, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, dst)
}

func (s *tLive) Set(_ context.Context, key string, v any, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set[key] = v
	return nil
}

// An administrator changes something while the run waits for its model: what comes next is held to it. The model is a server of its own, on a stored connection.
func TestLeaksChangesMidRun(t *testing.T) {
	const id = "6f1c1c1e-0000-4000-8000-0000000000c1"
	rule := func(allowed string) func(*testing.T, *harness, *tLive) {
		return func(t *testing.T, _ *harness, set *tLive) {
			_ = set.Set(t.Context(), modelconn.SensitiveDataKey, modelconn.SensitiveData{Allowed: allowed, Chosen: true}, "")
		}
	}
	db := func(q string) func(*testing.T, *harness, *tLive) {
		return func(t *testing.T, h *harness, _ *tLive) {
			if _, err := h.svc.store.db.Exec(t.Context(), q, id); err != nil {
				t.Error(err)
			}
		}
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, *harness, *tLive)
		sent   bool
	}{
		"control: nothing changes": {func(*testing.T, *harness, *tLive) {}, true},
		"moved outside":            {db(`UPDATE model_connections SET location = 'external' WHERE id = $1`), false},
		"no longer declared":       {db(`UPDATE model_connections SET location = '' WHERE id = $1`), false},
		"removed":                  {db(`DELETE FROM model_connections WHERE id = $1`), false},
		"a rule nobody knows":      {rule("nowhere"), false},
		"private turned to local":  {rule(modelconn.AllowedLocal), false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.outsideDefault()
			h.queries.result = tRows([]string{tPII}, "region")
			set := &tLive{set: map[string]any{modelconn.SensitiveDataKey: modelconn.SensitiveData{Allowed: modelconn.AllowedLocalPrivate, Chosen: true}}}
			var (
				mu    sync.Mutex
				calls int
				got   string
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					http.NotFound(w, r)
					return
				}
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				calls++
				n := calls
				got += string(body)
				mu.Unlock()
				call := `{"name":"run_query","arguments":"{\"source\":\"warehouse\",\"statement\":\"SELECT region FROM customers\"}"}`
				if n == 1 {
					tc.change(t, h, set)
				} else {
					call = `{"name":"submit_result","arguments":"{\"outcome\":\"completed\",\"summary\":\"Seen.\"}"}`
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","tool_calls":[{"id":"c%d","type":"function","function":%s}]}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`, n, call)
			}))
			defer srv.Close()
			if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO model_connections (id, name, protocol, base_url, model, context_tokens, location) VALUES ($1, 'Private', 'openai', $2, 'm', 200000, 'private')`, id, srv.URL+"/v1"); err != nil {
				t.Fatal(err)
			}
			models := modelconn.NewService(h.svc.store.db, set, nil)
			models.SetClassifier(h.svc.sensitive)
			h.svc.models = models
			in := ordersTask()
			in.ModelConnectionID = id
			r := h.tRun(t, in)
			mu.Lock()
			defer mu.Unlock()
			t.Logf("status=%s code=%s held=%+v calls=%d error=%q", r.Status, r.ErrorCode, r.Held, calls, r.Error)
			if calls == 0 {
				t.Fatal("the model was never asked, so this shows nothing")
			}
			if sent := strings.Contains(got, tCanary); sent != tc.sent {
				t.Errorf("the data was sent: %v, want %v", sent, tc.sent)
			}
		})
	}
}

// --- a plugin's own words ---

// tWordy is a runner whose plugin repeats what it worked on.
type tWordy struct {
	*fakeHub
	plan    func(*pluginsdk.ToolPlan)
	result  func(*pluginsdk.ToolResult)
	readErr error
}

func (w *tWordy) PlanTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error) {
	p, r, err := w.fakeHub.PlanTool(ctx, call)
	if p != nil && w.plan != nil {
		w.plan(p)
	}
	return p, r, err
}

func (w *tWordy) ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	if w.readErr != nil && call.Request.Precondition == "" {
		return nil, &pluginserve.ToolReceipt{Status: "verified", Error: w.readErr.Error()}, w.readErr
	}
	res, r, err := w.fakeHub.ExecuteTool(ctx, call)
	if res != nil && w.result != nil {
		w.result(res)
	}
	return res, r, err
}

func TestLeaksAPluginsWordsAboutAChange(t *testing.T) {
	for name, w := range map[string]*tWordy{
		"the plan's summary":  {plan: func(p *pluginsdk.ToolPlan) { p.Summary = "Post for " + tCanary }},
		"the plan's warning":  {plan: func(p *pluginsdk.ToolPlan) { p.Warnings = []string{"The last post was by " + tCanary} }},
		"what it says it did": {result: func(r *pluginsdk.ToolResult) { r.Summary = "Posted; last message was from " + tCanary }},
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			w.fakeHub = a.hub
			a.servePost(0)
			a.rebuild(w, fakeBox{})
			m := a.outsideDefault()
			b := postBinding("#ops")
			b.Approvals, b.Approvers = 0, only(a.bob.ID)
			m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "list_sources", map[string]any{})), tCalls(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "post_report",
				"reason": "to tell the team", "evidence": []string{"l1"}, "params": map[string]any{"channel": "#ops", "title": "High error rate"}})), tHands("Done."))
			r := a.tRun(t, writeTask(b))
			tKept(t, m, r)
			if len(a.hub.plans) == 0 {
				t.Fatal("the change was never planned, so this shows nothing")
			}
		})
	}
}

func TestLeaksAPluginsWordsAboutAFailedRead(t *testing.T) {
	for name, err := range map[string]error{
		"it failed":           status.Error(codes.Internal, "could not parse the row of "+tCanary),
		"it was not allowed":  status.Error(codes.PermissionDenied, "the mailbox of "+tCanary+" is private"),
		"it found nothing":    status.Error(codes.NotFound, "no pod for "+tCanary),
		"its input was wrong": status.Error(codes.InvalidArgument, "not one of: "+tCanary),
	} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			a.rebuild(&tWordy{fakeHub: a.hub, readErr: err}, fakeBox{})
			m := a.outsideDefault()
			m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "observe", map[string]any{"source": servedSource, "action": "workload_status",
				"params": map[string]any{"namespace": "payments", "name": "api"}})), tHands("Done."))
			tKept(t, m, a.tRun(t, writeTask(ActionBinding{Source: servedSource, Action: "workload_status"})))
		})
	}
}

// A run's error is shown to people who may not read its result.
func TestLeaksARefusedRunsErrorDoesNotRepeatAPluginsWords(t *testing.T) {
	a := newActionHarness(t)
	a.rebuild(&tWordy{fakeHub: a.hub, plan: func(p *pluginsdk.ToolPlan) { p.Summary = "Scale the shop of " + tCanary }}, fakeBox{})
	m := a.outsideDefault()
	a.queries.result = tRows([]string{tPII}, "region")
	m.outside.Answer = llmtest.Script(tCalls(toolCall("c2", "propose_action", map[string]any{"source": servedSource, "action": "scale", "reason": "it is overloaded",
		"params": map[string]any{"kind": "deployment", "namespace": "payments", "name": "api", "replicas": 3}})), tAsks("SELECT region FROM customers"), tHands("Done."))
	r := a.tRun(t, writeTask(scaleBinding()))
	if strings.Contains(r.Error, tCanary) {
		t.Errorf("LEAK: the run's error repeats the plugin's words: %q", r.Error)
	}
}

// --- people ---

func TestLeaksAnOwnersEmailAddressStaysInside(t *testing.T) {
	setup := func(t *testing.T) (*harness, tTwo) {
		h := newHarness(t)
		m := h.outsideDefault()
		jane := &user.User{ID: "6f1c1c1e-0000-4000-8000-0000000000aa", Username: tCanary, Active: true, Roles: asRole("user")}
		h.addUser(t, jane)
		if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE users SET name = '' WHERE id = $1`, jane.ID); err != nil {
			t.Fatal(err)
		}
		return h, m
	}
	t.Run("get_asset", func(t *testing.T) {
		h, m := setup(t)
		for _, q := range []string{
			`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a-orders', 'orders', '` + tOpen + `', 'Table', '{PostgreSQL}', 'test')`,
			`INSERT INTO asset_owners (asset_id, user_id) VALUES ('a-orders', '6f1c1c1e-0000-4000-8000-0000000000aa')`,
		} {
			if _, err := h.svc.store.db.Exec(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
		m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "get_asset", map[string]any{"mrn": tOpen})), tHands("Seen."))
		tKept(t, m, h.tRun(t, ordersTask()))
	})
	t.Run("draft", func(t *testing.T) {
		h, m := setup(t)
		_, err := h.svc.Draft(t.Context(), h.alice, DraftInput{Description: "Count the orders each morning", From: sensitivity.Origin{Kind: sensitivity.Person}})
		if at := m.outside.Find(tCanary); len(at) > 0 {
			t.Errorf("LEAK: %v (%v)", at, err)
		}
	})
}

// --- what starts a run ---

func TestLeaksWhatStartsARun(t *testing.T) {
	for name, d := range map[string]triggerDetail{
		"webhook body":     {Alerts: []*AlertEvent{{Origin: AlertOriginWebhook, Event: EventWebhookReceived, Source: "deploys", Payload: "hello " + tCanary}}},
		"alert detail":     {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Detail: "for " + tCanary}}},
		"alert label":      {Alerts: []*AlertEvent{{Origin: AlertOriginWebhook, Source: "am", Event: "alert.firing", Labels: map[string]string{"who": tCanary}}}},
		"alert label name": {Alerts: []*AlertEvent{{Origin: AlertOriginWebhook, Source: "am", Event: "alert.firing", Labels: map[string]string{tCanary: "x"}}}},
		"pipeline failure": {Events: []CatalogEvent{{Type: EventIngestionFinished, Pipeline: "shop", Detail: "bad row " + tCanary}}},
		"fact email":       {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Facts: map[string]any{"email": tCanary}}}},
		"fact sentence":    {Alerts: []*AlertEvent{{Origin: AlertOriginRunner, Source: servedSource, Trigger: "x", Facts: map[string]any{"message": "Could not write the row of " + tCanary}}}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.access.perms = append(h.access.perms, "ingestion:view", "ingestion:manage", "tool:use")
			m := h.outsideDefault()
			m.outside.Answer = llmtest.Script(tHands("Seen."))
			task, err := h.svc.Create(t.Context(), h.alice, ordersTask())
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			id, err := insertManualRun(t.Context(), h.svc.store.db, task.ID, "alice", raw)
			if err != nil {
				t.Fatal(err)
			}
			r := h.runOne(t)
			if r.ID != id {
				t.Fatal("another run")
			}
			tKept(t, m, r)
			if len(m.outside.Requests()) > 0 {
				t.Logf("the opening: %.1500s", m.outside.Requests()[0].Turn.Text)
			}
		})
	}
}

// --- knowledge and pipelines ---

func (h *harness) secretEntry() {
	h.catalog.assets[revenueMRN] = &asset.Asset{ID: "e1", MRN: ptr(revenueMRN), Name: ptr("Payouts"), Type: "Fact", Tags: []string{"confidential"}}
	h.svc.know = &fakeKnowledge{entry: &knowledge.Entry{Fields: map[string]any{"text": tCanary}}}
}

func TestLeaksMarkedKnowledgeAndPipelineErrors(t *testing.T) {
	t.Run("knowledge", func(t *testing.T) {
		h := newHarness(t)
		m := h.outsideDefault()
		h.secretEntry()
		m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "read_knowledge", map[string]any{"mrn": revenueMRN})), tHands("Seen."))
		tKept(t, m, h.tRun(t, ordersTask()))
	})
	t.Run("pipeline error", func(t *testing.T) {
		h := newHarness(t)
		m := h.outsideDefault()
		h.access.perms = append(h.access.perms, "ingestion:view", "ingestion:manage")
		h.svc.runs = &fakeRuns{runs: []*plugin.Run{{PipelineName: "shop", Status: plugin.StatusFailed, StartedAt: time.Now().Add(-time.Minute), ErrorMessage: "bad row " + tCanary}}}
		m.outside.Answer = llmtest.Script(tCalls(toolCall("c1", "recent_pipeline_runs", map[string]any{})), tHands("Seen."))
		tKept(t, m, h.tRun(t, ordersTask()))
	})
}

// --- channels ---

// A result written from what the catalog marks sensitive never reaches a channel (decision 50).
func TestLeaksAChannelNeverGetsAResultFromSensitiveData(t *testing.T) {
	for name, tc := range map[string]struct {
		call  *llm.Reply
		setup func(h *harness)
	}{
		"control: rows of a tagged table": {tAsks("SELECT region FROM customers"), func(h *harness) { h.queries.result = tRows([]string{tPII}, "region") }},
		"knowledge marked confidential":   {tCalls(toolCall("c1", "read_knowledge", map[string]any{"mrn": revenueMRN})), func(h *harness) { h.secretEntry() }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			tc.setup(h)
			team, channel := h.addChannel(t, "sales")
			h.join(t, team, h.alice.Principal.ID())
			in := ordersTask()
			in.ModelConnectionID, in.ReportsTo = tInsideID, &ReportsTo{Type: ReportsToChannel, ID: channel}
			m.inside.Answer = llmtest.Script(tc.call, tHands("It says so."))
			r := h.tRun(t, in)
			if r.Status != StatusSucceeded || len(m.inside.Find(tCanary)) == 0 {
				t.Fatalf("this shows nothing: %+v", r)
			}
			got, err := keptBack(t.Context(), h.svc, r.ID)
			if err != nil || !got {
				t.Errorf("LEAK: the channel is given the result of a run that held %+v: sensitive=%v %v", r.Held, got, err)
			}
		})
	}
}

// The last result goes with what its run held, also when nobody recorded that.
func TestLeaksTheLastResultStaysInside(t *testing.T) {
	for _, held := range []string{"clean", "sensitive", "", "nonsense", "unknown", "untraced"} {
		t.Run("held "+held, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			team, channel := h.addChannel(t, "sales")
			h.join(t, team, h.alice.Principal.ID())
			in := ordersTask()
			in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
			task, err := h.svc.Create(t.Context(), h.alice, in)
			if err != nil {
				t.Fatal(err)
			}
			m.outside.Answer = llmtest.Script(tHands("Nothing yet."), tHands("Still nothing."))
			run := func() *Run {
				if _, err := h.svc.RunNow(t.Context(), h.alice, task.ID); err != nil {
					t.Fatal(err)
				}
				return h.runOne(t)
			}
			first := run()
			if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE task_runs SET held_class = $2, result = REPLACE(result::text, 'Nothing yet', $3)::jsonb WHERE id = $1`, first.ID, held, tCanary); err != nil {
				t.Fatal(err)
			}
			second := run()
			if held == "clean" {
				if len(m.outside.Find(tCanary)) == 0 {
					t.Error("a clean one is not shown either, so the others show nothing")
				}
				return
			}
			tKept(t, m, second)
		})
	}
}

// --- drafts ---

func TestLeaksDrafts(t *testing.T) {
	for name, in := range map[string]DraftInput{
		"unlabelled":                {Description: "Tell me of " + tCanary},
		"from a sensitive chat":     {Description: "Tell me of " + tCanary, From: sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read customers.email"}}},
		"from a chat not recorded":  {Description: "Tell me of " + tCanary, From: sensitivity.Origin{Kind: sensitivity.Derived}},
		"guidance":                  {Description: "Count orders", Guidance: "leave out " + tCanary},
		"the current task, unnamed": {Description: "Count orders", Current: &DraftCurrent{Name: tCanary, Prompt: "Count " + tCanary, Trigger: Trigger{Type: TriggerManual}}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			_, err := h.svc.Draft(t.Context(), h.alice, in)
			if at := m.outside.Find(tCanary); len(at) > 0 {
				t.Errorf("LEAK: %v", at)
			}
			if err == nil || strings.Contains(err.Error(), tCanary) {
				t.Errorf("the refusal: %v", err)
			}
			t.Logf("%v", err)
		})
	}
}

// Nobody meets the rule for the first time in a failed run (point 2 of the plan's review), so a draft whose every run would be refused says so.
func TestLeaksADraftSaysThatItsRunsWouldStop(t *testing.T) {
	plugged := Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePlugin, Plugin: "kubernetes", Events: []string{"workload_unhealthy"}}}
	alert := Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceAlert, Plugin: ProviderGeneric, Events: []string{EventWebhookReceived}}}
	failed := Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePipelines, Events: []string{"ingestion.failed"}}}
	for name, tc := range map[string]struct {
		trigger Trigger
		goOn    string
		at      modelconn.Location
		want    bool
	}{
		"control: a webhook, nowhere to go on":        {alert, "", "", true},
		"control: a webhook, going on inside":         {alert, tInsideID, modelconn.LocationLocal, false},
		"control: by hand":                            {Trigger{Type: TriggerManual}, "", "", false},
		"a webhook, going on where it is not allowed": {alert, tInsideID, modelconn.LocationExternal, true},
		"a plugin's event":                            {plugged, "", "", true},
		"a pipeline that failed":                      {failed, "", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			h.models.rule.ContinueOn = tc.goOn
			if tc.goOn != "" {
				h.models.byID[tInsideID] = tResolved(tInsideID, "Inside", tc.at, m.inside)
			}
			d := &Draft{Name: "watch", Prompt: "Say what happened.", Trigger: tc.trigger}
			if err := h.svc.completeDraft(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(d.ModelWarning, "would stop"); got != tc.want {
				t.Errorf("warned: %v, want %v (%q)", got, tc.want, d.ModelWarning)
			}
		})
	}
}

func TestLeaksBudgets(t *testing.T) {
	for name, tc := range map[string]struct {
		price  *float64
		budget float64
		code   string
	}{
		"too little left":        {new(1000.0), 0.01, "budget_reached"},
		"the price went missing": {nil, 5, "budget_reached"},
		"enough":                 {new(0.0), 5, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			c := h.models.byID[tOutsideID]
			c.Connection.InputPricePerMTok, c.Connection.OutputPricePerMTok = new(1.0), new(1.0)
			m.outside.Answer = llmtest.Script(tHands("Seen."))
			in := ordersTask()
			in.MonthlyBudgetUSD = &tc.budget
			task, err := h.svc.Create(t.Context(), h.alice, in)
			if err != nil {
				t.Fatal(err)
			}
			c.Connection.InputPricePerMTok, c.Connection.OutputPricePerMTok = tc.price, tc.price
			if _, err := h.svc.RunNow(t.Context(), h.alice, task.ID); err != nil {
				t.Fatal(err)
			}
			r := h.runOne(t)
			t.Logf("%s %s %q calls=%d", r.Status, r.ErrorCode, r.Error, len(m.outside.Requests()))
			if r.ErrorCode != tc.code {
				t.Errorf("code %q, want %q", r.ErrorCode, tc.code)
			}
		})
	}
}

// A model can ask for rows and hand in a result with them in one reply, so no model is ever sent them. The run holds them all the same, and so does one that is stopped before the next call.
func TestLeaksRowsNoModelWasSent(t *testing.T) {
	ask := toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT region FROM customers"})
	hand := toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Regions: {{table:t}}", "tables": []map[string]any{{"id": "t", "title": "Regions", "query": "q1"}}})
	for name, tc := range map[string]struct {
		mrns []string
		want sensitivity.Class
	}{"tagged PII": {[]string{tPII}, sensitivity.Sensitive}, "untraced": {nil, sensitivity.UntracedText}} {
		t.Run(name+", handed in at once", func(t *testing.T) {
			h := newHarness(t)
			m := h.outsideDefault()
			h.queries.result = tRows(tc.mrns, "region")
			team, channel := h.addChannel(t, "sales")
			h.join(t, team, h.alice.Principal.ID())
			in := ordersTask()
			in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
			m.outside.Answer = llmtest.Script(tCalls(ask, hand))
			r := h.tRun(t, in)
			if r.Status != StatusSucceeded || r.Result == nil || len(r.Result.Tables) != 1 || !strings.Contains(fmt.Sprint(r.Result.Tables[0].Rows), tCanary) {
				t.Fatalf("%s %s, result %+v: without the rows in it this shows nothing", r.Status, r.ErrorCode, r.Result)
			}
			if r.Held.Class != tc.want {
				t.Errorf("held %+v, want %s", r.Held, tc.want)
			}
			m.outside.Answer = llmtest.Script(tHands("Nothing new."))
			if _, err := h.svc.RunNow(t.Context(), h.alice, r.TaskID); err != nil {
				t.Fatal(err)
			}
			next := h.runOne(t)
			tKept(t, m, next)
			if next.Status != StatusSucceeded {
				t.Errorf("the next run ends %s %s", next.Status, next.ErrorCode)
			}
		})
		for stopped, steps := range map[string]int{"stopped by the gate": 5, "out of steps": 1} {
			t.Run(name+", "+stopped, func(t *testing.T) {
				h := newHarness(t)
				m := h.outsideDefault()
				h.queries.result = tRows(tc.mrns, "region")
				in := ordersTask()
				in.Limits.MaxSteps = steps
				m.outside.Answer = llmtest.Script(tCalls(ask), tCalls(hand))
				r := h.tRun(t, in)
				tKept(t, m, r)
				if r.Status != StatusFailed || r.Held.Class != tc.want {
					t.Errorf("%s, held %+v, want %s", r.Status, r.Held, tc.want)
				}
			})
		}
	}
}
