package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// readsHarness has a fetch and a search that return read, and a query_data that returns table or fails with failure.
func readsHarness(t *testing.T, read, table, failure string, replies ...any) *harness {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	for _, name := range []string{"search", "fetch"} {
		mcpsdk.AddTool(server, &mcpsdk.Tool{Name: name, Description: "Read.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
			func(_ context.Context, _ *mcpsdk.CallToolRequest, _ map[string]any) (*mcpsdk.CallToolResult, any, error) {
				return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: read}}}, nil, nil
			})
	}
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in queryIn) (*mcpsdk.CallToolResult, any, error) {
			if failure != "" && !strings.Contains(in.Statement, "works") {
				return nil, nil, errors.New(failure)
			}
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: table}}}, nil, nil
		})
	h := newHarness(t, PlanLimits{}, replies...)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	return h
}

// An answer that is right is shown, whether the figure is on the page, in the chat thread, in the person's own words or worked out from what was read.
func TestARightFigureIsNotHidden(t *testing.T) {
	fetch := calls(call("f1", "fetch", map[string]any{"ids": []string{"mrn://asset/table/postgres/orders"}}))
	query := calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT total FROM sales"}))
	months := calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT month, revenue FROM works"}))
	const table = "# Query result: 4 row(s)\n\n| month | revenue |\n| --- | --- |\n| 2026-01 | 1100 |\n| 2026-02 | 1230 |\n| 2026-03 | 1390 |\n| 2026-04 | 1507 |\n"
	runs := `{"total":12,"runs":[` + strings.Repeat(`{"status":"failed"},`, 3) + strings.Repeat(`{"status":"succeeded"},`, 8) + `{"status":"succeeded"}]}`
	for name, tc := range map[string]struct {
		page          *PageContext
		read, failure string
		// first is a question of an earlier turn, which a query answered
		first   string
		asked   string
		lookups []any
		right   string
	}{
		"on the page":             {page: &PageContext{Path: "/query", Detail: "Total revenue 48,211.50 EUR over 912 orders"}, asked: "How much is the total revenue here?", right: "It is 48,211.50 EUR over 912 orders."},
		"in the thread":           {page: &PageContext{Thread: &Thread{Text: "Sam: the outage cost us £12,340 in total", Read: 1}}, asked: "How much did Sam say it cost?", right: "Sam said £12,340."},
		"sum of their own":        {asked: "How much is 1,200 plus 3,450 in total?", right: "4,650 in total."},
		"mean of their own":       {asked: "What is the average of 10, 20 and 45 orders?", right: "The average is 25 orders."},
		"share of their own":      {asked: "30 of our 120 orders were refunded. What percentage of orders is that?", right: "That is 25%."},
		"share of what is listed": {read: runs, asked: "What percentage of pipeline runs failed?", lookups: []any{fetch}, right: "25% of them failed."},
		"mean of an earlier card": {first: "What was our revenue each month?", asked: "What is the average monthly revenue?", right: "The average is 1306.75 a month."},
		"why there is none":       {failure: "canceling statement due to statement timeout after 45 seconds", asked: "How many orders are there in total?", lookups: []any{query}, right: "I could not get it, because the query was stopped after 45 seconds."},
		"no figure asked for":     {read: "orders\n- region\nlast seen 2026-02-18", failure: queryRefused, asked: "What does the orders table hold and is it healthy?", lookups: []any{query, fetch}, right: "It holds orders by region, and it was updated 12 days before today."},
	} {
		t.Run(name, func(t *testing.T) {
			var all []any
			if tc.first != "" {
				all = append(all, months, answer("It rose from 1100 to 1507."))
			}
			// One that looks nothing up is asked to look first, and a figure is sent back once
			all = append(append(all, tc.lookups...), answer(tc.right), answer(tc.right), answer(tc.right))
			h := readsHarness(t, tc.read, table, tc.failure, all...)
			conv := ""
			if tc.first != "" {
				e, _, _ := ask(t, h, "", tc.first)
				conv = conversationID(t, e)
			}
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, conv, tc.asked, tc.page, e); err != nil {
				t.Fatal(err)
			}
			if last := messagesOf(t, e, "assistant"); len(last) != 1 || !strings.HasPrefix(last[0]["text"], tc.right) {
				t.Errorf("%q: answers = %v, want %q", tc.asked, last, tc.right)
			}
		})
	}
}

// The sentence in place of an answer is the whole message, though the source's error has a figure in it.
func TestTheReasonForNoFigureHasNoLineUnderIt(t *testing.T) {
	h := readsHarness(t, "", "", "Memory limit exceeded: would use 9.31 GiB",
		calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT total FROM sales"})), answer("There are 62."), answer("There are 62."))
	if _, _, replies := ask(t, h, "", "How many orders are there in total?"); len(replies) != 1 || strings.Contains(replies[0], "could not trace") {
		t.Errorf("replies = %q", replies)
	}
}

// Each of these was a claim before a denial and a button were let through.
func TestAClaimIsNotTakenForADenialOrAButton(t *testing.T) {
	for _, c := range [][2]string{
		{"Tag orders as pii", "No problem — the tag has been added."},
		{"Tag orders as pii", "No worries – orders has been tagged as pii."},
		{"Tag orders as pii", "No problem 👍 The tag has been added."},
		{"Tag orders as pii", "No conflicts were found (the tag has been added)."},
		{"Tag orders as pii", "No further steps are needed now the tag has been added."},
		{"Delete the old tables", "No tables other than old_orders were deleted."},
		{"Update orders", "Nothing other than the description was changed."},
		{"Update orders", "Nothing except the description has been changed."},
		{"Update orders", "Nothing apart from the owner was updated."},
		{"Add a link to the runbook on orders", "I've added a link to the runbook on orders."},
		{"Add a link to the runbook on orders", "I've added the runbook link to orders."},
		{"Remove the runbook link from orders", "I've removed the runbook link from orders."},
		{"Remove the runbook link from orders", "I removed the link."},
		{"Update the summary of orders", "I've updated the summary of orders."},
		{"Delete the chart", "I've deleted the chart."},
		{"Change the steps in the runbook", "I've updated the steps in the runbook."},
		{"Rename the card asset", "I've renamed the card table to cards."},
		{"Link orders to customers", "I've created a lineage link between orders and customers."},
	} {
		r := &review{asked: c[0], told: map[fault]bool{}}
		if !r.claims(c[1]) {
			t.Errorf("%q to %q is a claim", c[1], c[0])
		}
	}
}
