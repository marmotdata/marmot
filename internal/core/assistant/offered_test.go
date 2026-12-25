package assistant

import (
	"context"
	"net/http"
	"regexp"
	"slices"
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

// Someone whose role allows no queries has no tool for them. The model is told so with every message of theirs, in the same words whatever they ask, and why when it calls the tool all the same. What it reads for anyone else is what it reads where nothing is checked, to the byte.
func TestWhyThereIsNoQueryIsSaid(t *testing.T) {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "search", Description: "Search.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcpsdk.CallToolRequest, filteredSearchIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "Nothing in Marmot matches."}}}, nil, nil
		})
	dataTags := regexp.MustCompile(`data-[0-9a-f]{32}`)
	questions := []string{"How much did we bill clients last month?", "how much money did we make", "Who owns the orders table?", "Hello"}
	// heard is what the model read with each question of one conversation, and what its call of the tool heard in the first
	heard := func(t *testing.T, status int) (said []string, result string) {
		h := newHarness(t, PlanLimits{}, calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT sum(amount) FROM bills"})))
		h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
		if status != 0 {
			h.svc.SetAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/query/sources" {
					t.Errorf("asked about %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(status)
			}))
		}
		id := ""
		for _, q := range questions {
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, id, q, nil, e); err != nil {
				t.Fatal(err)
			}
			if id == "" {
				id = conversationID(t, e)
			}
		}
		for _, turn := range h.model.Turns {
			if strings.Contains(turn.Text, `username "alice"`) {
				// Each conversation has a data tag of its own
				said = append(said, dataTags.ReplaceAllString(turn.Text, "data-n"))
			}
		}
		if len(said) != len(questions) {
			t.Fatalf("%d messages reached the model", len(said))
		}
		return said, h.model.Turns[1].Results[0].Content
	}
	plain, unknown := heard(t, 0)
	for name, status := range map[string]int{"may query": http.StatusNoContent, "queries are off": http.StatusNotFound, "session has run out": http.StatusUnauthorized} {
		t.Run(name, func(t *testing.T) {
			if said, result := heard(t, status); !slices.Equal(said, plain) || result != unknown {
				t.Errorf("read %q and %q, not %q and %q", said, result, plain, unknown)
			}
		})
	}
	t.Run("may not query", func(t *testing.T) {
		said, result := heard(t, http.StatusForbidden)
		for i := range said {
			if strings.Count(said[i], readsOnlyCatalogue) != 1 || strings.Replace(said[i], readsOnlyCatalogue, "", 1) != plain[i] {
				t.Errorf("read %q, not %q and the sentence once", said[i], plain[i])
			}
		}
		if result != noQueryAccess {
			t.Errorf("the call heard %q", result)
		}
	})
}
