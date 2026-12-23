package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestShowItemsShowsOnlyWhatThePersonMaySee(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolShowItems, map[string]any{"items": []map[string]string{
			{"kind": "asset", "id": "a1", "status": "stale"},
			{"kind": "team", "id": "t1"},
			{"kind": "pipeline", "id": "p1"},
			{"kind": "asset", "id": "a1"},
		}})),
		answer("Done."),
	)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Which assets are stale?", nil, e); err != nil {
		t.Fatal(err)
	}
	var items []Item
	for i, name := range e.list {
		if m, ok := e.data[i].(*Message); ok && name == "message" && m.Role == "items" {
			var body struct {
				Items []Item `json:"items"`
			}
			if err := json.Unmarshal(m.Body, &body); err != nil {
				t.Fatal(err)
			}
			items = body.Items
		}
	}
	// The team is refused to Alice, the pipeline is not there and the asset is named twice
	if len(items) != 1 || items[0].Name != "orders" || items[0].Kind != "asset" || items[0].State != "stale" {
		t.Fatalf("items = %+v", items)
	}
	for _, r := range h.api.reads() {
		if r.auth != "Bearer "+h.alice.Token {
			t.Errorf("%s read as %q", r.path, r.auth)
		}
	}
	if got := h.model.Turns[1].Results[0].Content; got == "" || got[0] != '1' {
		t.Errorf("result = %q", got)
	}
}

// Claude writes its answer beside show_items and then ends the turn with nothing to add: the answer is finished, so it is not asked for again and nothing says it failed.
func TestAnAnswerBesideItsRowsIsFinished(t *testing.T) {
	rows := calls(call("c1", toolShowItems, map[string]any{"items": []map[string]string{{"kind": "asset", "id": "a1"}}}))
	rows.Text = "**One** asset is stale."
	h := newHarness(t, PlanLimits{}, rows, &llm.Reply{Stop: llm.StopEnd, Usage: llm.TokenUsage{Input: 50, Output: 3}})
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Which assets are stale?", nil, e); err != nil {
		t.Fatal(err)
	}
	if len(h.model.Turns) != 2 {
		t.Errorf("the model was asked %d times, want 2", len(h.model.Turns))
	}
	if codes := errorCodes(e); len(codes) != 0 {
		t.Errorf("errors shown = %q", codes)
	}
}

func TestPillStates(t *testing.T) {
	for in, want := range map[string]string{"failed": "failed", "review_due": "review-due", "succeeded": "", "In_Progress": "running", "nonsense": ""} {
		if got := pillState(in); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

func TestAnAnswerStopsLookingAtTheCapAndIsToldToAnswer(t *testing.T) {
	look := func(id string) llm.ToolCall {
		return call(id, toolCallAPI, map[string]any{"operation": "getAssetsMyAssets"})
	}
	h := newHarness(t, PlanLimits{},
		calls(look("c1"), look("c2"), look("c3"), call("c4", toolShowItems, map[string]any{"items": []map[string]string{{"kind": "asset", "id": "a1"}}})),
		answer("You own **two** assets; I could not check the rest."),
	)
	h.svc.cfg.MaxToolCalls = 2
	if err := h.svc.Send(t.Context(), h.alice, "", "What do I own?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	lookups := 0
	for _, r := range h.api.reads() {
		if r.path == "/api/v1/assets/my-assets" {
			lookups++
		}
	}
	if lookups != 2 {
		t.Errorf("ran %d lookups past a cap of 2", lookups)
	}
	next := h.model.Turns[1]
	if len(next.Results) != 4 || !next.Results[2].IsError || !strings.Contains(next.Results[2].Content, "Answer now") || next.Results[3].IsError {
		t.Errorf("results = %+v", next.Results)
	}
	if !strings.Contains(next.Text, "Answer now with what you found") {
		t.Errorf("the model was not told to answer: %q", next.Text)
	}
}

func TestRowsFollowAnAnswerThatListedThingsInWords(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", "get_my_attention", map[string]any{})),
		answer("**2 things** need you today: the Snowflake nightly pipeline failed and a policy is due a review."),
	)
	h.api.mcp = attentionTool(`3 things need you, most urgent first:
- [Snowflake nightly](https://marmot.example/plugins/s1): pipeline, last run failed
- [Refund policy](https://marmot.example/knowledge/k1): policy, due a review
- GitHub: connection, needs signing in again`)
	h.api.get = map[string]string{
		"/api/v1/ingestion/schedules/s1": `{"id":"s1","name":"Snowflake nightly","plugin_id":"snowflake","last_run_status":"failed","last_run_at":"2026-03-02T03:00:00Z"}`,
		"/api/v1/assets/k1":              `{"id":"k1","name":"Refund policy","type":"Policy","mrn":"mrn://asset/marmot/policy/refund"}`,
	}
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "What needs my attention today?", &PageContext{Path: "/", Kind: "home"}, e); err != nil {
		t.Fatal(err)
	}
	var roles []string
	var items []Item
	for i, name := range e.list {
		m, ok := e.data[i].(*Message)
		if !ok || name != "message" || m.Role == "step" {
			continue
		}
		roles = append(roles, m.Role)
		if m.Role == "items" {
			var body struct {
				Items []Item `json:"items"`
			}
			if err := json.Unmarshal(m.Body, &body); err != nil {
				t.Fatal(err)
			}
			items = body.Items
		}
	}
	// The rows come after the answer, once
	if len(roles) != 3 || roles[1] != "assistant" || roles[2] != "items" {
		t.Fatalf("roles = %v", roles)
	}
	if len(items) != 2 || items[0].Name != "Snowflake nightly" || items[0].State != "failed" || items[0].Href != consolepages.Pipelines+"/s1" ||
		items[1].Name != "Refund policy" || items[1].State != "review-due" || items[1].Href != "/knowledge/k1" {
		t.Fatalf("items = %+v", items)
	}
	for _, r := range h.api.reads() {
		if r.auth != "Bearer "+h.alice.Token {
			t.Errorf("%s read as %q", r.path, r.auth)
		}
	}
}

// The local model's answer to "What needs my attention today?" showed rows above it and ended in a tool call written as a tag.
const leakedAnswer = "**1** thing needs your attention today: a failed pipeline, *duckdb‑staging‑search‑logs*.\n\n<show_items items=...] /></assistant>"

// attentionTool is a catalogue whose get_my_attention answers text.
func attentionTool(text string) http.Handler {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "get_my_attention", Description: "What needs you.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil, nil
		})
	return mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
}

func attentionHarness(t *testing.T, replies ...any) *harness {
	h := newHarness(t, PlanLimits{}, append([]any{calls(call("c1", "get_my_attention", map[string]any{}))}, replies...)...)
	h.api.mcp = attentionTool("1 thing needs you:\n- [duckdb-staging-search-logs](https://marmot.example/plugins/s1): pipeline, last run failed")
	h.api.get = map[string]string{
		"/api/v1/ingestion/schedules/s1": `{"id":"s1","name":"duckdb-staging-search-logs","plugin_id":"duckdb","last_run_status":"failed","last_run_at":"2026-12-05T15:04:05Z"}`,
	}
	return h
}

// shownMessages are the roles of what the person is shown, in order, without steps, and the text of the last reply.
func shownMessages(t *testing.T, e *events) (roles []string, text string) {
	for i, name := range e.list {
		m, ok := e.data[i].(*Message)
		if !ok || name != "message" || m.Role == "step" {
			continue
		}
		roles = append(roles, m.Role)
		if m.Role == "assistant" {
			var body struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(m.Body, &body); err != nil {
				t.Fatal(err)
			}
			text = body.Text
		}
	}
	return roles, text
}

func TestLeakedMarkupIsCutAndTheRowsFollowTheAnswer(t *testing.T) {
	for name, replies := range map[string][]any{
		// show_items with names and urls resolves to nothing, so the automatic rows cover the answer
		"rows the model could not show": {
			calls(call("c2", toolShowItems, map[string]any{"items": []map[string]string{{"name": "duckdb-staging-search-logs", "url": consolepages.Pipelines + "/s1"}}})),
			answer(leakedAnswer),
		},
		// Rows the model asks for before it writes its answer still come after it
		"rows shown before the answer": {
			calls(call("c2", toolShowItems, map[string]any{"items": []map[string]string{{"kind": "pipeline", "id": "s1"}}})),
			answer(leakedAnswer),
		},
		"no show_items": {answer(leakedAnswer)},
	} {
		h := attentionHarness(t, replies...)
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, "", "What needs my attention today?", &PageContext{Path: "/", Kind: "home"}, e); err != nil {
			t.Fatal(err)
		}
		roles, text := shownMessages(t, e)
		if strings.Join(roles, ",") != "user,assistant,items" {
			t.Errorf("%s: roles = %v", name, roles)
		}
		if strings.ContainsAny(text, "<>") || !strings.HasSuffix(text, "*duckdb‑staging‑search‑logs*.") {
			t.Errorf("%s: text = %q", name, text)
		}
	}
}

// "What changed in sessions_daily?" on the local model searched, found five tables and answered about one, and all five came back as rows: only the one the answer names is shown, with no button to the rest.
func TestAnAnswerAboutOneSearchHitShowsOneRow(t *testing.T) {
	names := []string{"sessions_daily", "web_sessions_daily", "sessions", "web_sessions", "promotions_daily"}
	var text strings.Builder
	text.WriteString("Results 1 to 5 for \"sessions_daily\", kind asset; there are more.\n")
	get := map[string]string{}
	for i, n := range names {
		m := "mrn://asset/duckdb/table/" + n
		fmt.Fprintf(&text, "- %s (asset, Table)\n  id: %s\n", n, m)
		id := fmt.Sprintf("a%d", i)
		get["/api/v1/mrn/resolve?mrn="+url.QueryEscape(m)] = fmt.Sprintf(`{"kind":"asset","id":%q}`, id)
		get["/api/v1/assets/"+id] = fmt.Sprintf(`{"id":%q,"name":%q,"type":"Table","providers":["DuckDB"],"mrn":%q}`, id, n, m)
	}
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "search", Description: "Search.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ catalogSearchIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text.String()}}}, nil, nil
		})
	h := newHarness(t, PlanLimits{},
		calls(call("c1", "search", catalogSearchIn{Query: "sessions_daily", Kinds: []string{"asset"}})),
		answer("**sessions\\_daily** gained a column, `device`, yesterday."),
	)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	h.api.get = get
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "What changed in sessions_daily?", nil, e); err != nil {
		t.Fatal(err)
	}
	var roles, rows []string
	for i, name := range e.list {
		m, ok := e.data[i].(*Message)
		if !ok || name != "message" || m.Role == "step" {
			continue
		}
		roles = append(roles, m.Role)
		if m.Role == "items" {
			var body struct {
				Items []Item `json:"items"`
			}
			if err := json.Unmarshal(m.Body, &body); err != nil {
				t.Fatal(err)
			}
			for _, it := range body.Items {
				rows = append(rows, it.Name)
			}
		}
	}
	if strings.Join(roles, ",") != "user,assistant,items" || strings.Join(rows, ",") != "sessions_daily" {
		t.Fatalf("roles = %v, rows = %v", roles, rows)
	}
}

func TestARowWithoutANameSaysWhatItIs(t *testing.T) {
	tr := &transport{token: "t", api: readsAPI{
		"/api/v1/task-runs/r1": `{"id":"r1","task_id":"k1","status":"running"}`,
		"/api/v1/glossary/g1":  `{"id":"g1","name":" "}`,
		"/api/v1/assets/a1":    `{"id":"a1","type":"Table"}`,
	}}
	shown, _ := showItems(t.Context(), tr, []itemRef{{Kind: "agent_run", ID: "r1"}, {Kind: "glossary_term", ID: "g1"}, {Kind: "asset", ID: "a1"}})
	var names []string
	for _, it := range shown {
		names = append(names, it.Name)
	}
	if got := strings.Join(names, ", "); got != "Agent run, Glossary term, Asset" {
		t.Errorf("the rows are called %s", got)
	}
}
