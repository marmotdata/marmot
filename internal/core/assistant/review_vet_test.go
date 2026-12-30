package assistant

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/llm"
)

const vetChange = "Set the description of the visits table to Every visit"

var (
	vetClaim  = "The description of **visits** has been updated."
	vetLookup = call("c1", toolCallAPI, map[string]any{"operation": "getAssetsID", "path_params": map[string]string{"id": "a1"}})
	vetPut    = call("c2", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]any{"user_description": "Every visit."}})
	vetPage   = call("c3", toolNavigate, map[string]any{"path": "/assets/a1", "label": "Open visits"})
)

func sentBack(h *harness) int {
	n := 0
	for _, turn := range h.model.Turns {
		if strings.Contains(turn.Text, notChanged) {
			n++
		}
	}
	return n
}

// A claim sent back once is never lost: when the model has no more to say, it is the answer.
func TestAClaimIsNotLostWhenTheModelSaysNoMore(t *testing.T) {
	for name, c := range map[string]struct {
		steps   int
		replies []any
	}{
		"nothing more":  {replies: []any{calls(vetLookup), answer(vetClaim), answer(""), answer("")}},
		"beside a page": {replies: []any{calls(vetLookup), &llm.Reply{Text: vetClaim, Calls: []llm.ToolCall{vetPage}, Stop: llm.StopToolUse}, answer(""), answer("")}},
		"the last step": {steps: 2, replies: []any{calls(vetLookup), answer(vetClaim), answer(vetClaim)}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, c.replies...)
			if c.steps > 0 {
				h.svc.cfg.MaxSteps = c.steps
			}
			e, streamed, replies := ask(t, h, "", vetChange)
			if !slices.Contains(replies, vetClaim) {
				t.Errorf("sent back %d, replies %q, streamed %q, last message %+v", sentBack(h), replies, streamed, e.last("message"))
			}
		})
	}
}

// Words beside the card say that a change is made which waits for the person, so the card speaks for itself and the model is not told off.
func TestAClaimBesideItsOwnCardIsLeftOut(t *testing.T) {
	h := newHarness(t, PlanLimits{}, &llm.Reply{Text: vetClaim, Calls: []llm.ToolCall{vetPut}, Stop: llm.StopToolUse}, answer("Done."))
	e, streamed, replies := ask(t, h, "", vetChange)
	pendingAction(t, e)
	if len(replies) != 0 || streamed != "" || sentBack(h) != 0 {
		t.Errorf("streamed %q, replies %q", streamed, replies)
	}
}

func TestVetClaims(t *testing.T) {
	t.Run("shown as stored", func(t *testing.T) {
		for _, text := range []string{vetClaim, "I've updated it.\n\nThe description of visits is now set to **Every visit**.\n\n- I've tagged it.\n- It has been linked.", "Now `x` has been updated. I have updated 3 tags."} {
			h := newHarness(t, PlanLimits{}, calls(vetLookup), answer(text), answer(text), answer("no"))
			_, streamed, replies := ask(t, h, "", vetChange)
			if len(replies) != 1 || !strings.HasPrefix(replies[0], text) || streamed != replies[0] || sentBack(h) != 1 {
				t.Errorf("sent back %d, streamed %q, replies %q", sentBack(h), streamed, replies)
			}
		}
	})
	t.Run("a change made before", func(t *testing.T) {
		h := newHarness(t, PlanLimits{}, calls(vetPut), answer("I've updated it."), answer(vetClaim), answer("no"))
		e, _, _ := ask(t, h, "", vetChange)
		a := pendingAction(t, e)
		if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
			t.Fatal(err)
		}
		ask(t, h, a.ConversationID, "Update the description of visits again")
		if sentBack(h) != 0 {
			t.Errorf("sent back %d", sentBack(h))
		}
	})
	t.Run("a change declined", func(t *testing.T) {
		h := newHarness(t, PlanLimits{}, calls(vetPut), answer(vetClaim), answer(vetClaim), answer(vetClaim), answer(vetClaim))
		e, _, _ := ask(t, h, "", vetChange)
		a := pendingAction(t, e)
		if err := h.svc.Decide(t.Context(), h.alice, a.ID, false, &events{}); err != nil {
			t.Fatal(err)
		}
		ask(t, h, a.ConversationID, "Update the description of visits again")
		if sentBack(h) > 2 {
			t.Error("more than once a turn")
		}
	})
}

// The note on rows that end early is told beside them, and the answer that follows is never sent back for it.
func TestAStaleNoteNeverSendsAnAnswerBack(t *testing.T) {
	const text = "# Query result: 3 row(s)\n\n| month | visits |\n| --- | --- |\n| 2026-04-01 | 310 |\n| 2026-05-01 | 317 |\n| 2026-06-01 | 324 |\n"
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "query_data", Description: "Query.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ queryIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil, nil
		})
	reply := "The newest month is June, with 324 visits."
	h := newHarness(t, PlanLimits{}, calls(call("q1", "query_data", queryIn{Source: "vet", Statement: "SELECT month, visits FROM visits_by_month ORDER BY month"})), answer(reply), answer("no"))
	h.clock = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	h.api.mcp = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	_, streamed, replies := ask(t, h, "", "How many visits were there in November?")
	if len(h.model.Turns) != 2 || !strings.Contains(h.model.Turns[1].Results[0].Content, "These rows end with June 2026") {
		t.Fatalf("turns %+v", h.model.Turns)
	}
	if !slices.Equal(replies, []string{reply}) || streamed != reply {
		t.Errorf("streamed %q, replies %q", streamed, replies)
	}
}
