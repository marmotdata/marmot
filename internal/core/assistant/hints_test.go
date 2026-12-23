package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestTheHintsNameWhatFits(t *testing.T) {
	cases := []struct {
		text, kind string
		want       string
	}{
		{"What needs my attention today?", "", "get_my_attention"},
		{"Who owns the orders table?", "", "search"},
		{"What feeds the customers table?", "", "get_lineage"},
		{"What's our data retention policy?", "", "search_knowledge"},
		{"Which assets are stale?", "", "getAssetsStale"},
		{"Did any pipelines fail this week?", "", "getRuns"},
		{"What did I look at recently?", "", "listRecentItems"},
		{"Show my saved queries", "", "listSavedQueries"},
		{"How many orders were placed last month?", "", "query_data"},
		// Seen in use: a figure about the company's own product went to the docs, though a table held it
		{"How many daily users do I have on Marmot Cloud?", "", "query_data"},
		{"How many users in Clickhouse AWS?", "", "query_data"},
		{"How much did we spend on AWS last month?", "", "query_data"},
		{"How do I add Kafka?", "", "search_docs"},
		{"How can I connect Snowflake to Marmot?", "", "search_docs"},
		{"Tag this pii", "asset", "postAssetsTagsID"},
		{"Mark the email column as personal data", "asset", "putAssetsFieldAnnotationsID"},
		{"Switch me to dark mode", "", "putUsersPreferences"},
		{"Connect Kafka", "", "navigate"},
		{"What have my agents found this week?", "", "listTaskResults"},
		{"Show me my agents", "", "listTasks"},
		{"Why did this run fail?", "agent run", "getTaskRun"},
		{"write down what we decided here", "", "postKnowledgeEntry"},
		{"Record this decision", "", "postKnowledgeEntry"},
		{"Create a runbook for restarting the loader", "", "postKnowledgeEntry"},
		{"Make an agent that checks for failed pipelines every morning", "", "draft_agent"},
	}
	for _, c := range cases {
		var page *PageContext
		if c.kind != "" {
			page = &PageContext{Kind: c.kind, ID: "table/postgres/orders"}
		}
		got, lexical := match(c.text, page, nil)
		names := make([]string, 0, len(got))
		for _, m := range got {
			names = append(names, m.Name)
		}
		if !lexical || len(names) == 0 || !slices.Contains(names[:min(3, len(names))], c.want) {
			t.Errorf("%q: %v, want %s in the first three", c.text, names, c.want)
		}
	}
}

func TestSmallTalkIsNotChecked(t *testing.T) {
	for _, text := range []string{"thanks!", "Thank you so much", "ok", "hi Marmot", "What can you do?"} {
		m, lexical := match(text, &PageContext{Kind: "asset"}, nil)
		if newSelfCheck(text, m, lexical).about {
			t.Errorf("%q counted as a question about Marmot", text)
		}
	}
	if m, lexical := match("Thanks, now show me stale assets", nil, nil); !newSelfCheck("Thanks, now show me stale assets", m, lexical).about {
		t.Error("a question that starts with thanks was taken for small talk")
	}
}

func TestTheIndexLeavesOutCoveredReads(t *testing.T) {
	_, ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	prompt := systemPrompt(ops, nil, "", "")
	for _, op := range ops {
		listed := strings.Contains(prompt, "- "+op.Name+" ") || strings.Contains(prompt, "- "+op.Name+":")
		if op.Covered != "" && listed {
			t.Errorf("%s is covered by %s but listed", op.Name, op.Covered)
		}
		if op.Covered == "" && !listed {
			t.Errorf("%s is not listed", op.Name)
		}
	}
	for _, g := range groupOrder {
		if !strings.Contains(prompt, "\n"+string(g)+"\n") {
			t.Errorf("group %q is missing", g)
		}
	}
	for _, def := range ownTools(ops) {
		if def.Name != toolCallAPI {
			continue
		}
		enum, _ := def.Schema["operation"].(map[string]any)["enum"].([]string)
		if len(enum) != len(ops) {
			t.Errorf("call_api's enum has %d names for %d operations", len(enum), len(ops))
		}
	}
}

func TestAnOperationIsFoundByAnotherSpelling(t *testing.T) {
	ops, list, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{"get_assets_stale": "getAssetsStale", "stale_assets": "getAssetsStale", "GETASSETSSTALE": "getAssetsStale"} {
		if op := lookupOperation(ops, list, in); op == nil || op.Name != want {
			t.Errorf("%s found %v", in, op)
		}
	}
	if _, err := prepare(apiCall{Operation: "listFailedPipelines"}); err == nil || !strings.Contains(err.Error(), "getRuns") {
		t.Errorf("an unknown name does not suggest the near ones: %v", err)
	}
}

func TestFindOperationGivesParametersAndAnExample(t *testing.T) {
	var out []struct {
		Name    string         `json:"name"`
		Body    map[string]any `json:"body"`
		Example map[string]any `json:"example_call"`
	}
	if err := json.Unmarshal([]byte(findOperations("postAssetsTagsID")), &out); err != nil || len(out) == 0 {
		t.Fatalf("%v %v", out, err)
	}
	if out[0].Name != "postAssetsTagsID" || out[0].Body == nil || out[0].Example["path_params"] == nil || out[0].Example["reason"] == nil {
		t.Errorf("exact name = %+v", out[0])
	}
	if err := json.Unmarshal([]byte(findOperations("failed pipeline runs")), &out); err != nil || len(out) == 0 || len(out) > maxHints {
		t.Fatalf("%v %v", out, err)
	}
	if out[0].Name != "getRuns" && out[0].Name != "getIngestionRuns" {
		t.Errorf("failed pipeline runs found %s first", out[0].Name)
	}
}

func TestLeakedToolCalls(t *testing.T) {
	for text, want := range map[string]bool{
		"<|channel|>commentary to=functions.call_api json{\"operation\":\"getAssetsMyAssets\"}": true,
		`call_api {"operation": "getAssetsMyAssets"}`:                                           true,
		"You have **3** entries waiting.":                                                       false,
		"Search for it on /discover.":                                                           false,
		leakedAnswer:                                                                            true,
		"Done.\n<|start|>assistant":                                                             true,
		"<tool_call>{\"name\":\"search\"}</tool_call>":                                          true,
		"Read <navigate path=\"/runs\"/>":                                                       true,
		"Use a <table> or a <b>bold</b> word.":                                                  false,
		"a < b and c > d":                                                                       false,
		"<｜DSML｜function_calls>":                                                                true,
		"[TOOL_CALLS] search":                                                                   true,
		`Looking. {"name": "search", "arguments": {"query": "x"}}`:                              true,
		`Use {"name": "Alice"} as the body.`:                                                    false,
	} {
		if leakedToolCall(text) != want {
			t.Errorf("%q: %v", text, !want)
		}
	}
}

func TestLeakedMarkupIsCut(t *testing.T) {
	for text, want := range map[string]string{
		leakedAnswer: "**1** thing needs your attention today: a failed pipeline, *duckdb‑staging‑search‑logs*.",
		`call_api {"operation": "getAssetsMyAssets"}`:                                                              "",
		"<|channel|>commentary to=functions.search":                                                                "",
		"Two tables match.\n<tool_call>{\"name\":\"show_items\"}</tool_call>":                                      "Two tables match.",
		"Two tables match.</assistant>":                                                                            "Two tables match.",
		"Plain answer with **bold**.":                                                                              "Plain answer with **bold**.",
		"<think>They want the count.</think>\n\nThere are **3** users.":                                            "There are **3** users.",
		"They want the count.\n</think>\n\nThere are **3** users.":                                                 "There are **3** users.",
		"There are **3** users.<reasoning>Check the table.</reasoning>":                                            "There are **3** users.",
		"There are **3** users.\n<analysis>Next I should":                                                          "There are **3** users.",
		"There are **3** users.\n[TOOL_CALLS] [{\"name\": \"search\"}]":                                            "There are **3** users.",
		`There are **3** users. {"name": "search", "arguments": {}}`:                                               "There are **3** users.",
		"There are **3** users.<｜DSML｜function_calls>":                                                             "There are **3** users.",
		"There are **3** users.<show_items kind=\"user\">":                                                         "There are **3** users.",
		"There are **3** users.\n\n**Operations that may fit:**  \n- `query_data` (to run the count)\n- `fetch`":   "There are **3** users.",
		"There are **3** users. Operations that may fit: query_data, getTask\n\nTwo are new.":                      "There are **3** users.\n\nTwo are new.",
		"There are **3** users.  \n\n*Tools used: query_data*":                                                     "There are **3** users.",
		"There are **3** users.\n\n**Tools used**:  \n- `fetch` (to read the table)\n- `call_api`\n\nTwo are new.": "There are **3** users.\n\nTwo are new.",
		"Tools used: query_data":                                                                                   "Tools used: query_data",
		"The van has a jack.\n\nTools used: jack, spanner":                                                         "The van has a jack.\n\nTools used: jack, spanner",
		"I counted them.\n\nQuery used: query_data. The total is 42.":                                              "I counted them.\n\nQuery used: query_data. The total is 42.",
		"Two have stock.\nQuery used: query_data\n- Leeds: 12\n- York: 9":                                          "Two have stock.\n- Leeds: 12\n- York: 9",
		"Steel.\n\n**Operations that may fit:**\n- Laser cutting\n- Deburring":                                     "Steel.\n\n**Operations that may fit:**\n- Laser cutting\n- Deburring",
		"Spend was £40.\n\nTools used: Search, Display and Video":                                                  "Spend was £40.\n\nTools used: Search, Display and Video",
		"Two are open.\n\nTools used: search light, boat hook":                                                     "Two are open.\n\nTools used: search light, boat hook",
		"It is free. Operations that may fit: search (tool): search Marmot, the catalog":                           "It is free.",
		"Paid. Operations that may fit: getInvoice, postRefund":                                                    "Paid. Operations that may fit: getInvoice, postRefund",
		"Two in stock.\n\nTools used: get_stock, query_ledger":                                                     "Two in stock.\n\nTools used: get_stock, query_ledger",
		"I counted.\n\nQuery used: query_data (it found 42 open jobs)":                                             "I counted.\n\nQuery used: query_data (it found 42 open jobs)",
		"The operations that may fit are cutting and welding.":                                                     "The operations that may fit are cutting and welding.",
	} {
		if got := sanitize(text); got != want {
			t.Errorf("%q:\n got %q\nwant %q", text, got, want)
		}
	}
}

func TestAnAnswerWithoutLookingIsCheckedOnce(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		answer("I don't have a way to pull that data directly."),
		func(turn llm.Turn) *llm.Reply {
			if !strings.Contains(turn.Text, "getAssetsStale") || !strings.Contains(turn.Text, "repeat your answer") {
				t.Errorf("nudge = %q", turn.Text)
			}
			return calls(call("c1", toolCallAPI, map[string]any{"operation": "getAssetsStale"}))
		},
		answer("**Nothing** is stale."),
	)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Which assets are stale?", nil, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.model.Turns[0].Text, "Operations that may fit:\n- getAssetsStale") {
		t.Errorf("first turn = %q", h.model.Turns[0].Text)
	}
	for i, name := range e.list {
		if name == "text" && strings.Contains(e.data[i].(map[string]string)["text"], "don't have a way") {
			t.Error("the answer given without looking was streamed")
		}
		if m, ok := e.data[i].(*Message); ok && strings.Contains(string(m.Body), "don't have a way") {
			t.Error("the answer given without looking was kept")
		}
	}
	if len(h.model.Turns) != 3 {
		t.Fatalf("turns = %d", len(h.model.Turns))
	}

	// Small talk is answered as it is, and a second answer without a call is never checked again
	h2 := newHarness(t, PlanLimits{}, answer("You're welcome."))
	if err := h2.svc.Send(t.Context(), h2.alice, "", "thanks!", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	h3 := newHarness(t, PlanLimits{}, answer("I can't."), answer("I still can't see that."))
	e3 := &events{}
	if err := h3.svc.Send(t.Context(), h3.alice, "", "Which assets are stale?", nil, e3); err != nil {
		t.Fatal(err)
	}
	if len(h3.model.Turns) != 2 {
		t.Fatalf("checked %d times", len(h3.model.Turns)-1)
	}
	shown := false
	for i, name := range e3.list {
		if name == "text" && e3.data[i].(map[string]string)["text"] == "I still can't see that." {
			shown = true
		}
	}
	if !shown {
		t.Error("the answer after the check was not shown")
	}
}

func TestAListQuestionNamesShowItems(t *testing.T) {
	for text, want := range map[string]bool{
		"What needs my attention today?":    true,
		"Did any pipelines fail this week?": true,
		"Which assets do I own?":            true,
		"How many assets are there?":        false,
		"Who owns the orders table?":        false,
	} {
		got, _ := match(text, nil, nil)
		named := slices.ContainsFunc(got, func(c *candidate) bool { return c.Name == toolShowItems })
		if named != want {
			t.Errorf("%q names show_items: %v", text, named)
		}
		if len(got) > maxHints {
			t.Errorf("%q names %d", text, len(got))
		}
	}
}

func TestASizeQuestionReadsMetadataFirst(t *testing.T) {
	for _, text := range []string{"What's our biggest table?", "How many rows are in the orders table?", "Which tables are the largest?"} {
		got, lexical := match(text, nil, nil)
		if !lexical || len(got) < 2 || got[0].Name != "search" || got[1].Name != "fetch" {
			names := []string{}
			for _, c := range got {
				names = append(names, c.Name)
			}
			t.Errorf("%q: %v", text, names)
		}
		if !strings.Contains(sizeNote(text), "metadata") {
			t.Errorf("%q has no note", text)
		}
	}
	if sizeNote("Who owns orders?") != "" {
		t.Error("a question about owners got the size note")
	}
}

// Qwen averaged the rows of a table with a row per day and model in every run: a question for an average per period says how one is taken.
func TestAnAveragePerPeriodSaysHowToTakeIt(t *testing.T) {
	for q, want := range map[string]bool{
		"What was the average daily LLM cost in November 2026?": true,
		"What's the mean spend per day this month?":             true,
		"Daily average of sign-ups?":                            true,
		"What is the average order value?":                      false,
		"How many daily users do I have?":                       false,
	} {
		if got := averageNote(q) != ""; got != want {
			t.Errorf("%q: note = %v, want %v", q, got, want)
		}
	}
}

func TestAFigureQuestionAsksForData(t *testing.T) {
	for q, want := range map[string]bool{
		"What percentage of Marmot Cloud instances were running on 8 December 2026?": true,
		"How many users in Clickhouse AWS?":                                          true,
		"How much did we spend on AWS in November 2026?":                             true,
		"How many rows does orders have?":                                            false,
		"Who owns aws_daily?":                                                        false,
		"How do I add Kafka?":                                                        false,
	} {
		matches, _ := match(q, nil, nil)
		if got := asksForData(q, matches); got != want {
			t.Errorf("%q: asks for data = %v, want %v", q, got, want)
		}
	}
}

// gpt-oss gave a long how-to answer, and menus its page did not name, though the system prompt asks for neither: the question itself carries the rule.
func TestAQuestionThatAsksHowCarriesTheRuleForItsAnswer(t *testing.T) {
	for _, q := range []string{"How do I connect my AI agents over MCP?", "how can we set up SSO", "How to add Kafka"} {
		if note := howToNote(q, ""); !strings.Contains(note, "under 120 words") || !strings.Contains(note, "only the screens") {
			t.Errorf("howToNote(%q) = %q", q, note)
		}
	}
	for _, q := range []string{"How many users signed up?", "Who owns orders?", "What is MCP?"} {
		if note := howToNote(q, ""); note != "" {
			t.Errorf("howToNote(%q) = %q, want none", q, note)
		}
	}
}
