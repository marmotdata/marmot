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
	if told := h.model.Turns[2].Text; !strings.Contains(told, `"£12,340", "£8,720"`) || !strings.Contains(told, `relation "sales" does not exist`) {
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
		"Marmot could not get this figure because your role does not allow you to query data, so ask an administrator to get it for you or to give you the analyst role.":  {aboutData: true, mayNotQuery: true, failure: noQueryAccess},
		"Marmot could not get this figure because the model ran no query for it, so ask again and name the table that holds it.":                                           {canQuery: true},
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
	if told := h.model.Turns[len(h.model.Turns)-1].Text; !strings.Contains(told, `Your answer gives "12,340"`) {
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

// A claim of a change nobody asked for goes back once, unseen. One that stays is shown, as its words cannot tell whether it is true.
func TestAClaimedChangeIsSentBackOnceAndNeverHeld(t *testing.T) {
	made := answer("The description of **orders** has been updated.")
	h := newHarness(t, PlanLimits{}, made, made, made)
	if _, _, replies := ask(t, h, "", "Set the description of orders to All orders"); len(replies) != 1 || replies[0] != made.Text {
		t.Errorf("replies %q", replies)
	}
	asked := 0
	for _, turn := range h.model.Turns {
		if turn.Text == string(notChanged+afresh) {
			asked++
		}
	}
	if asked != 1 {
		t.Errorf("asked again %d times", asked)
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
	if _, _, replies := ask(t, h, "", "How many orders were placed in total?"); !slices.Equal(replies, []string{"**75** in all."}) || h.model.Turns[2].Text != string(runIt) {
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

func TestAQuestionThatNeedsLiveDataIsSentToTheToolsThatReadIt(t *testing.T) {
	for text, want := range map[string]bool{
		"Which alerts are firing?":                                       true,
		"Is Kafka down?":                                                 true,
		"Are any alerts firing?":                                         true,
		"Is the checkout service down right now?":                        true,
		"Is the checkout service healthy right now?":                     true,
		"Is the payments deployment still crashing?":                     true,
		"How many messages are waiting in the orders queue now?":         true,
		"What is the current CPU usage of the checkout pod?":             true,
		"How much memory is the search service using at the moment?":     true,
		"What's the consumer lag on the payments topic right now?":       true,
		"How many replicas does the checkout deployment have currently?": true,
		// The words alone do not tell these from questions for the catalog
		"Which dashboards show our sales metrics?":                    false,
		"Who owns the audit logs table?":                              false,
		"What does the word metrics mean in our glossary?":            false,
		"Which tables hold application logs?":                         false,
		"List the metrics tables owned by the finance team":           false,
		"Are there open issues with the orders table?":                false,
		"Show me errors in the checkout service":                      false,
		"Is the revenue table up to date now?":                        false,
		"Who is on the data team?":                                    false,
		"What is the lineage of orders?":                              false,
		"What does firing mean in our glossary?":                      false,
		"Are any of our pipelines failing?":                           false,
		"Is the orders table healthy?":                                false,
		"Who owns the orders table?":                                  false,
		"What is in the login table?":                                 false,
		"Which dashboards are down for review by finance?":            false,
		"Is the customer table the one we are running reports from?":  false,
		"What does healthy mean for a customer account?":              false,
		"Who looks after the service that shows whether stock is up?": false,
		"Is churn rate defined as customers who are down?":            false,
		"What is the current definition of CPU usage?":                false,
		"Who currently owns the orders queue?":                        false,
		"Who owns the orders queue now?":                              false,
		"Which table holds the current memory usage of each pod?":     false,
		"How many customers do we have now?":                          false,
		"What is our current revenue?":                                false,
		"What is the current schema of the messages topic?":           false,
		"Which dashboard shows CPU usage now?":                        false,
		"How many messages do we have in the queue?":                  false,
	} {
		if got := strings.Contains(liveNote(text, true), toolFindActions); got != want {
			t.Errorf("%q: noted = %v", text, got)
		}
		if liveNote(text, false) != "" {
			t.Errorf("%q: noted for a person without the tool", text)
		}
	}
}

// A note goes to the model alone, and the person reads the answer after it, so each kind says to write for them.
func TestEveryNoteThatSendsAnAnswerBackSaysWhoReadsTheNext(t *testing.T) {
	card := &QueryCard{Statement: "SELECT 1", Rows: [][]string{{"7"}}}
	for name, c := range map[string]struct {
		review review
		answer string
		want   fault
	}{
		"a figure":   {review{aboutData: true, canQuery: true}, "There were 412 visits.", faultFigures},
		"a claim":    {review{mayChange: true}, "I have updated the description.", faultClaim},
		"an address": {review{address: "https://marmot.example.com"}, "See https://wiki.example.org/visits.", faultAddress},
	} {
		c.review.read, c.review.told = &evidence{}, map[fault]bool{}
		c.review.cards = func() []*QueryCard { return nil }
		if name == "a figure" {
			c.review.cards = func() []*QueryCard { return []*QueryCard{card} }
		}
		f, said := c.review.fault(c.answer)
		note, afresh := said.under(""), string(afresh)
		if f != c.want || !strings.HasSuffix(note, afresh) || strings.Contains(strings.ToLower(strings.TrimSuffix(note, afresh)), "answer again") {
			t.Errorf("%s: %v %q", name, f, note)
		}
	}
	for _, note := range []spoken{(&selfCheck{}).nudge(false), (&selfCheck{}).nudge(true), groundAgain([]string{"Settings"}), told(runIt)} {
		if !strings.HasSuffix(note.under(""), string(afresh)) {
			t.Errorf("%q", note.under(""))
		}
	}
}
