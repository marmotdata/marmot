package assistant

import (
	"context"
	"net/http"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A card is left out only where the route's own checks say the person may not. Everything else that keeps the question from being answered is for the change itself to find out, and asking makes no change.
func TestAChangeIsOfferedUnlessTheRouteRefusesThePerson(t *testing.T) {
	for name, c := range map[string]struct {
		status  int
		offered bool
	}{
		"may":             {http.StatusNoContent, true},
		"may not":         {http.StatusForbidden, false},
		"expired session": {http.StatusUnauthorized, true},
		"too many asked":  {http.StatusTooManyRequests, true},
		"check failed":    {http.StatusInternalServerError, true},
		"no such route":   {http.StatusNotFound, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{},
				calls(call("c1", toolCallAPI, map[string]any{"operation": "postAssetsTagsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"tag": "gdpr"}})),
				answer("Your role does not allow that."),
			)
			h.svc.SetAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.WriteHeader(c.status)
				}
			}))
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, "", "put a gdpr tag on hirers pls", nil, e); err != nil {
				t.Fatal(err)
			}
			if got := e.last("action") != nil; got != c.offered {
				t.Errorf("offered: %t", got)
			}
			if w := h.api.writes(); len(w) != 0 {
				t.Errorf("writes = %+v", w)
			}
		})
	}
}

// Someone whose role allows no queries has no tool for them, and the model is told that this is why, where the question takes one and where it calls the tool all the same.
func TestWhyThereIsNoQueryIsSaid(t *testing.T) {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "search", Description: "Search.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcpsdk.CallToolRequest, filteredSearchIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "Nothing in Marmot matches."}}}, nil, nil
		})
	const billed, owner = "How much did we bill clients last month?", "Who owns the orders table?"
	for name, c := range map[string]struct {
		question     string
		status       int
		note, result bool
	}{
		"a figure, may not query":       {billed, http.StatusForbidden, true, true},
		"a figure, queries are off":     {billed, http.StatusNotFound, false, false},
		"a figure, may query":           {billed, http.StatusNoContent, false, false},
		"no figure, may not query":      {owner, http.StatusForbidden, false, true},
		"a figure, session has run out": {billed, http.StatusUnauthorized, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{},
				calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT sum(amount) FROM bills"})),
				answer("Your role does not allow you to query data."),
			)
			h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
			h.svc.SetAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/query/sources" {
					t.Errorf("asked about %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(c.status)
			}))
			if err := h.svc.Send(t.Context(), h.alice, "", c.question, nil, &events{}); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(h.model.Turns[0].Text, noQueryAccess); got != c.note {
				t.Errorf("told with the question: %t", got)
			}
			if c.question == billed && strings.Contains(h.model.Turns[0].Text, "assets:query") {
				t.Error("it names a permission")
			}
			if r := h.model.Turns[1].Results; len(r) != 1 || !r[0].IsError || strings.Contains(r[0].Content, noQueryAccess) != c.result {
				t.Errorf("the call heard %+v", r)
			}
		})
	}
}

func TestTakesQuery(t *testing.T) {
	for question, want := range map[string]bool{
		"How much did we bill clients last month?": true, "What did we bill clients last month?": true, "What was our revenue last month?": true, "Which customer spent the most in November?": true,
		"Who owns the orders table?": false, "Tag this pii": false, "What needs my attention today?": false, "How many assets do we have in the catalogue?": false, "What is the biggest table?": false,
	} {
		if got := takesQuery(question, nil); got != want {
			t.Errorf("%q: %t", question, got)
		}
	}
}
