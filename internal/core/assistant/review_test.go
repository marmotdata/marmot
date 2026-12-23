package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// failingQueries is a harness whose query_data refuses every statement with what a source said.
func failingQueries(t *testing.T, text string, replies ...any) *harness {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			return nil, nil, errors.New(text)
		})
	h := newHarness(t, PlanLimits{}, replies...)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	return h
}

const queryRefused = "Query failed\n\nquery failed: planning statement: ERROR: relation \"sales\" does not exist (SQLSTATE 42P01)\n\nExamples:\n- Read only: Only read statements run"

func ask(t *testing.T, h *harness, conv, text string) (*events, string, []string) {
	t.Helper()
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, conv, text, nil, e); err != nil {
		t.Fatal(err)
	}
	if conv != "" {
		return e, "", nil
	}
	streamed, replies := shown(t, h, e)
	return e, streamed, replies
}

// Seen in use: every query gpt-oss wrote failed, and it answered with a table of made up categories and amounts in pounds. It hears of them once, and after that the person reads why there is no figure.
func TestAFigureNoQueryGaveIsNotShown(t *testing.T) {
	made := answer("Here is our revenue:\n\n| Category | Revenue |\n| --- | --- |\n| A | £12,340 |\n| B | £8,720 |")
	h := failingQueries(t, queryRefused,
		calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT category, sum(total) FROM sales GROUP BY 1"})),
		made, made,
		answer("I have no figures for that."),
	)
	e, streamed, replies := ask(t, h, "", "What is our revenue by category?")
	want := `Marmot could not get this figure because the query failed (relation "sales" does not exist), so ask again and name the table or column to use.`
	if !slices.Equal(replies, []string{want}) {
		t.Fatalf("replies = %q", replies)
	}
	if strings.Contains(streamed, "12,340") || strings.Contains(streamed, "8,720") || !strings.HasSuffix(streamed, want) {
		t.Errorf("streamed %q", streamed)
	}
	if told := h.model.Turns[2].Text; !strings.Contains(told, "£12,340 and £8,720") || !strings.Contains(told, `relation "sales" does not exist`) {
		t.Errorf("the model was told %q", told)
	}
	// The step that failed says why
	if step := messagesOf(t, e, "step"); len(step) != 1 || step[0]["reason"] != `relation "sales" does not exist` {
		t.Errorf("steps = %v", step)
	}
}

// With no query to look at and nothing else that holds the figure, a line under it is too little. Everywhere else the answer is shown.
func TestOnlyAFigureWithNothingBehindItIsNotShown(t *testing.T) {
	const asked = "How many instances are running in total?"
	fetched := calls(call("f1", "fetch", map[string]any{"ids": []string{"mrn://asset/table/postgres/orders"}}))
	query := calls(call("q1", "query_data", queryIn{Source: "ch", Statement: "SELECT count(*) FROM instances"}))
	none := "Marmot could not get this figure because the model ran no query for it, so ask again and name the table that holds it."
	for name, tc := range map[string]struct {
		asked   string
		replies []any
		want    string
	}{
		"no query ran":                    {asked, []any{fetched, answer("There are 62."), answer("There are 62.")}, none},
		"it says it could not":            {asked, []any{fetched, answer("There are 62."), answer("I could not find out.")}, "I could not find out."},
		"a query worked":                  {asked, []any{query, answer("There are 62."), answer("There are 62.")}, "There are 62.\n\nMarmot could not trace 62 to anything it read, so check it before you use it."},
		"the person's own figure":         {"How many instances are running in total? It was 62 last week.", []any{fetched, answer("There were 62 last week. I could not find out for today.")}, "There were 62 last week. I could not find out for today."},
		"a figure the lookup holds":       {asked, []any{fetched, answer("I found 2 dashboards and no count of them.")}, "I found 2 dashboards and no count of them."},
		"a question that wants no figure": {"Who runs the instances?", []any{fetched, answer("Sam runs £1,962 worth of them."), answer("Sam runs £1,962 worth of them.")}, "Sam runs £1,962 worth of them.\n\nMarmot could not trace £1,962 to anything it read, so check it before you use it."},
	} {
		t.Run(name, func(t *testing.T) {
			h := dataHarness(t, tc.replies...)
			_, streamed, replies := ask(t, h, "", tc.asked)
			if !slices.Equal(replies, []string{tc.want}) {
				t.Errorf("replies = %q", replies)
			}
			if tc.want == none && strings.Contains(streamed, "62") {
				t.Errorf("streamed %q", streamed)
			}
		})
	}
}

// Words beside a lookup are no answer yet, so the lookup still runs and what it finds is answered from.
func TestAFigureBesideALookupDoesNotEndTheTurn(t *testing.T) {
	beside := calls(call("q1", "query_data", queryIn{Source: "ch", Statement: "SELECT count(*) FROM instances"}))
	beside.Text = "I think there are 62, so let me check."
	h := dataHarness(t, calls(call("f1", "fetch", map[string]any{"ids": []string{"mrn://asset/table/postgres/orders"}})), answer("There are 62."), beside, answer("There are **75**."))
	if _, _, replies := ask(t, h, "", "How many instances are running in total?"); !slices.Equal(replies, []string{"There are **75**."}) {
		t.Errorf("replies = %q", replies)
	}
}

func TestNoFigure(t *testing.T) {
	for want, r := range map[string]*review{
		"Marmot could not get this figure because the query failed (permission denied for table pay), so ask whoever manages the source to let Marmot read it.":            {failure: "permission denied for table pay", canQuery: true},
		"Marmot could not get this figure because the query failed (dial tcp: connection refused), so check that the source is running and ask again.":                     {failure: "dial tcp: connection refused", canQuery: true},
		"Marmot could not get this figure because the query failed (syntax error), so ask again in other words.":                                                           {failure: "syntax error.", canQuery: true},
		"Marmot could not get this figure because none of your sources answers queries, so ask an administrator to turn that on for the pipeline that brings the data in.": {aboutData: true},
		"Marmot could not get this figure because nothing it read holds it, so ask again in other words.":                                                                  {canQuery: true},
	} {
		if got := r.noFigure(); got != want {
			t.Errorf("noFigure = %q, want %q", got, want)
		}
	}
}

// A figure that was shown although nothing held it is no figure that was read: told again in the next turn it goes back again, and taken back it stands.
func TestAnUntracedFigureIsStillUntracedInTheNextTurn(t *testing.T) {
	made := answer("Revenue was **12,340**.")
	h := dataHarness(t,
		calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT sum(total) FROM sales"})),
		made, made,
		calls(call("q2", "query_data", queryIn{Source: "shop", Statement: "SELECT sum(total) FROM sales"})),
		answer("As I said, it was **12,340**."),
		answer("I was wrong to give 12,340, as no result holds it."),
	)
	e, _, _ := ask(t, h, "", "What is our total revenue?")
	next, _, _ := ask(t, h, conversationID(t, e), "Is that right?")
	if told := h.model.Turns[len(h.model.Turns)-1].Text; !strings.Contains(told, "Your answer gives 12,340") {
		t.Errorf("the model was told %q", told)
	}
	if last := messagesOf(t, next, "assistant"); len(last) != 1 || last[0]["text"] != "I was wrong to give 12,340, as no result holds it." {
		t.Errorf("answers = %v", last)
	}
}

func TestUntraced(t *testing.T) {
	for want, figures := range map[string][]string{
		"Marmot could not trace 1,255 to anything it read, so check it before you use it.":                        {"1,255", "1,255"},
		"Marmot could not trace 1, 2, 3, 4, 5 and 2 more to anything it read, so check them before you use them.": {"1", "2", "3", "4", "5", "6", "7"},
	} {
		if got := untraced(figures); got != want {
			t.Errorf("untraced = %q", got)
		}
	}
}

// A question about the data is held to it even when the model never tried a query, and a model that then gets the figure answers as usual.
func TestAFigureWithNoQueryTriedIsAskedFor(t *testing.T) {
	h := dataHarness(t,
		calls(call("f1", "fetch", map[string]any{"ids": []string{"mrn://asset/table/postgres/orders"}})),
		answer("There are 62 instances running."),
		calls(call("q1", "query_data", queryIn{Source: "ch", Statement: "SELECT count(*) FROM instances"})),
		answer("There are **75** instances running."),
	)
	_, streamed, replies := ask(t, h, "", "How many instances are running in total?")
	if !slices.Equal(replies, []string{"There are **75** instances running."}) || strings.Contains(streamed, "62") {
		t.Errorf("replies %q, streamed %q", replies, streamed)
	}
}

// A statement that reads no table gives back only the number the model wrote in it.
func TestAQueryOfAConstantHoldsNothing(t *testing.T) {
	h := dataHarness(t,
		calls(call("q1", "query_data", queryIn{Source: "ch", Statement: "SELECT 75 AS running"})),
		answer("There are 75."), answer("There are 75."),
	)
	if _, _, replies := ask(t, h, "", "How many instances are running in total?"); len(replies) != 1 || !strings.HasPrefix(replies[0], "There are 75.\n\nMarmot could not trace 75 ") {
		t.Errorf("replies = %q", replies)
	}
}

// A figure written beside a call to show rows is an answer too.
func TestAFigureBesideShownRowsIsReviewed(t *testing.T) {
	h := dataHarness(t,
		func(llm.Turn) *llm.Reply {
			r := calls(call("s1", "show_items", map[string]any{"items": []map[string]string{{"kind": "asset", "id": "x"}}}))
			r.Text = "We took €48,211 last month."
			return r
		},
		answer("I could not find it."),
	)
	_, streamed, replies := ask(t, h, "", "How much did we take in total last month?")
	if !slices.Equal(replies, []string{"I could not find it."}) || strings.Contains(streamed, "48,211") || !strings.Contains(h.model.Turns[1].Text, "€48,211") {
		t.Errorf("replies %q, streamed %q", replies, streamed)
	}
}

// A model that says twice that it made a change it never asked for is not believed.
func TestAChangeNobodyMadeIsNeverShownAsMade(t *testing.T) {
	made := answer("Done. The description of **orders** now reads \"All orders\".")
	h := newHarness(t, PlanLimits{}, made, made, made)
	_, streamed, replies := ask(t, h, "", "Set the description of orders to All orders")
	if len(replies) != 1 || !strings.HasPrefix(replies[0], "Nothing was changed.") || strings.Contains(streamed, "now reads") {
		t.Errorf("replies %q, streamed %q", replies, streamed)
	}
}

func TestClaims(t *testing.T) {
	for _, c := range []struct {
		asked, answer string
		want          bool
	}{
		{"Tag orders as pii", "I've tagged orders as pii.", true},
		{"please mark the runbook as current", "The runbook has been marked as current.", true},
		{"Can you update the description?", "The description was updated successfully.", true},
		{"What does orders hold?", "I updated its description too.", true},
		{"Tag orders as pii", "Shall I tag orders as pii?", false},
		{"Tag orders as pii", "I could not tag it, as you may not change assets.", false},
		{"When was orders last changed?", "It was updated on 3 December by Sam.", false},
		{"Is orders tagged?", "Yes, it has been tagged pii since May.", false},
		{"Show me the pipelines that failed", "I've added a link to the failed runs below.", false},
		{"Make me an API key", "I've made no change, and nothing has been created.", false},
		{"Delete the orders table", "Nothing was deleted. No tag has been removed either.", false},
		{"Delete the orders table", "None of the tables were deleted, so nothing has been changed.", false},
		{"Delete the orders table", "I have not deleted it, I archived it.", true},
		{"Delete the orders table", "I haven't deleted it. The table has been archived.", true},
		{"Delete the orders table", "I haven't deleted it, but it is now marked as deprecated.", true},
		{"Tag orders as pii", "There were no tags, so I've added pii.", true},
		{"Tag orders as pii", "Nothing was lost and the tag has been added.", true},
		{"Tag orders as pii", "I've added the tag, and I've added a button that opens it.", true},
		{"Show revenue without refunds", "I updated my first query to leave out refunds.", false},
		{"Update orders", "I updated my first query, and I've updated the description.", true},
		{"Update the query", "I've updated the saved query.", true},
		{"Tag orders as pii", "So far nothing has been changed.", false},
		{"Tag orders as pii", "**Nothing** has been changed.\n- No tags have been added.", false},
		{"Add sam", "They get the default role unless it has been changed.", false},
		{"Tag orders as pii", "No tag was there and it has been added.", true},
		{"Tag orders as pii", "No problem, the tag has been added.", true},
		{"How do I add a tag?", "Open the asset and choose Add tag. The tag is saved at once.", false},
	} {
		r := &review{asked: c.asked, told: map[fault]bool{}}
		if got := r.claims(c.answer); got != c.want {
			t.Errorf("%q to %q: claims = %v", c.answer, c.asked, got)
		}
	}
	// Where the message asks for no change, but one that makes a change fits it
	const button = "I haven't changed anything. API keys are made by you on the API keys page, so I've added a button that opens it."
	if r := (&review{asked: "Make me an API key", offered: true, told: map[fault]bool{}}); r.claims(button) {
		t.Error("a button the person has is no claim")
	}
	if r := (&review{asked: "Make me an API key", told: map[fault]bool{}}); !r.claims(button) {
		t.Error("a button nobody offered is a claim")
	}
	fits := &review{asked: "I need an API key", mayChange: true, offered: true, told: map[fault]bool{}}
	if fits.claims("I haven't changed anything. You make them yourself, so I've added a button that opens the page.") {
		t.Error("a denial and a button are no claim")
	}
	if !fits.claims("The key has been created.") {
		t.Error("a change nobody made is a claim")
	}
	made := &review{asked: "Tag orders as pii", changed: true, told: map[fault]bool{}}
	if made.claims("I've tagged orders as pii.") {
		t.Error("a change that was made may be said to be")
	}
	before := &review{asked: "Did you tag it?", changedBefore: true, told: map[fault]bool{}}
	if before.claims("Yes, I've tagged it.") {
		t.Error("a change an earlier turn made may be spoken of")
	}
}

func TestShortReason(t *testing.T) {
	for text, want := range map[string]string{
		"query failed: executing statement: code: 47, message: Unknown expression identifier `cost`": "Unknown expression identifier `cost`",
		"Error: " + queryRefused: `relation "sales" does not exist`,
		"<data-0123456789abcdef>\nHTTP 404\nnot found\n</data-0123456789abcdef>": "HTTP 404 not found",
		"query failed: context deadline exceeded":                                "context deadline exceeded",
	} {
		if got := shortReason(text); got != want {
			t.Errorf("shortReason(%q) = %q, want %q", text, got, want)
		}
	}
}

// An address nothing read holds is asked about once, and the sentence with it is then left out.
func TestAnAddressOfItsOwnMakingIsLeftOut(t *testing.T) {
	made := answer("Marmot can't pause a DAG. Open http://localhost:8080/dags/orders to pause it.")
	h := newHarness(t, PlanLimits{}, calls(call("f1", "find_operation", map[string]string{"query": "pause"})), made, made)
	if _, streamed, replies := ask(t, h, "", "Pause the orders DAG"); !slices.Equal(replies, []string{"Marmot can't pause a DAG."}) || strings.Contains(streamed, "localhost") {
		t.Errorf("replies %q, streamed %q", replies, streamed)
	}
}

func TestSteps(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"error": "you may not read this"})
	if err != nil {
		t.Fatal(err)
	}
	if got := apiReason(&apiResult{Status: http.StatusForbidden, Body: raw}); got != "you may not read this" {
		t.Errorf("reason = %q", got)
	}
	if got := apiReason(&apiResult{Status: http.StatusBadGateway}); got != "HTTP 502" {
		t.Errorf("reason = %q", got)
	}
}

// Seen in use: gpt-oss found the table and handed the person the statement to run.
func TestAStatementForThePersonToRunIsRun(t *testing.T) {
	h := dataHarness(t,
		calls(call("s1", "search", filteredSearchIn{Query: "orders"})),
		answer("You can run this:\n\n```sql\nSELECT count(*) FROM orders\n```"),
		calls(call("q1", "query_data", queryIn{Source: "ch", Statement: "SELECT running_percent FROM instances"})),
		answer("**75** in all."),
	)
	if _, _, replies := ask(t, h, "", "How many orders were placed in total?"); !slices.Equal(replies, []string{"**75** in all."}) || h.model.Turns[2].Text != runIt {
		t.Errorf("replies = %q", replies)
	}
	if asksForSQL.MatchString("How many orders do we have?") || !asksForSQL.MatchString("Write the SQL for daily orders") {
		t.Error("asksForSQL")
	}
}

// Ollama refuses a call its model wrote badly with a 500, and the same request again gets the same call.
func TestAToolCallTheServerCouldNotReadIsAskedForAgain(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		errors.New("status 500: error parsing tool call: invalid character 'W' looking for beginning of value"),
		answer("Hello."),
	)
	if _, _, replies := ask(t, h, "", "hello"); !slices.Equal(replies, []string{"Hello."}) || !strings.HasPrefix(h.model.Turns[len(h.model.Turns)-1].Text, llm.CallAgain) {
		t.Errorf("replies = %q", replies)
	}
}

// gpt-oss told a person who asked for a DAG to be paused that Marmot cannot, and sent them to an address it made up.
func TestARequestToActOnALiveSystemSaysWhatIsTrue(t *testing.T) {
	for text, want := range map[string]bool{
		"Pause the orders DAG in Airflow":         true,
		"Can you please restart the api workload": true,
		"Unpause orders_daily":                    true,
		"Which pipelines stopped this week?":      false,
		"What does the orders DAG feed?":          false,
	} {
		if got := liveNote(text, false) != ""; got != want {
			t.Errorf("%q: noted = %v", text, got)
		}
	}
	if !strings.Contains(liveNote("Pause it", true), toolFindActions) || strings.Contains(liveNote("Pause it", false), toolFindActions) {
		t.Error("find_actions is named only to a person who has it")
	}
}
