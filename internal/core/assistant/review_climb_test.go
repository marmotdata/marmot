package assistant

import (
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

const (
	climbChange = "Set the description of the check_ins table to Every check-in"
	climbClaim  = "I've updated the description of **check_ins**."
)

func climbPut(id, asset string) llm.ToolCall {
	return call(id, toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": asset}, "body": map[string]any{"user_description": "Every check-in."}})
}

func climbRead(id string) llm.ToolCall {
	return call(id, toolCallAPI, map[string]any{"operation": "getAssetsID", "path_params": map[string]string{"id": "a1"}})
}

func climbSays(text string, cs ...llm.ToolCall) *llm.Reply {
	return &llm.Reply{Text: text, Calls: cs, Stop: llm.StopToolUse, Usage: llm.TokenUsage{Input: 100, Output: 20}}
}

// A claim beside a call that gets no card is one of a change nobody was asked about, and goes back like any other.
func TestAClaimBesideACallThatGetsNoCardIsSentBack(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(climbRead("c1")), climbSays(climbClaim, climbPut("c2", "made-up")), answer("There is no such table."))
	h.api.gone = []string{"/api/v1/assets/made-up"}
	e, streamed, replies := ask(t, h, "", climbChange)
	if e.last("action") != nil {
		t.Fatal("a card was shown")
	}
	if slices.Contains(replies, climbClaim) || strings.Contains(streamed, climbClaim) {
		t.Errorf("sent back %d, replies %q", sentBack(h), replies)
	}
}

func TestClaimsOnAClimbingWall(t *testing.T) {
	link := climbClaim + " See https://climb.example.com/check_ins."
	for name, c := range map[string]struct {
		steps, lookups int
		tokens         int64
		replies        []any
		want           []string
		back           int
	}{
		"taken back":                      {replies: []any{calls(climbRead("c1")), answer(climbClaim), answer("I could not change it.")}, want: []string{"I could not change it."}, back: 1},
		"said again in other words":       {replies: []any{calls(climbRead("c1")), answer(climbClaim), answer("The tag has been added.")}, want: []string{"The tag has been added."}, back: 1},
		"beside a page, then taken back":  {replies: []any{calls(climbRead("c1")), climbSays(climbClaim, vetPage), answer("Nothing is different yet.")}, want: []string{"Nothing is different yet."}, back: 1},
		"a lookup after it, then silence": {replies: []any{calls(climbRead("c1")), answer(climbClaim), calls(climbRead("c2")), answer(""), answer("")}, want: []string{climbClaim}, back: 1},
		"silence, then an answer":         {replies: []any{calls(climbRead("c1")), answer(climbClaim), answer(""), answer("I made no change.")}, want: []string{"I made no change."}, back: 1},
		"the last lookup allowed":         {lookups: 1, replies: []any{calls(climbRead("c1")), answer(climbClaim), answer("no")}, want: []string{climbClaim}},
		"three steps left":                {steps: 4, replies: []any{calls(climbRead("c1")), answer(climbClaim), answer(""), answer("")}, want: []string{climbClaim}, back: 1},
		"the last of the tokens":          {tokens: 150, replies: []any{calls(climbRead("c1")), answer(climbClaim), answer(climbClaim)}, want: []string{climbClaim}},
		"an address of its own, silence":  {replies: []any{calls(climbRead("c1")), answer(link), answer(""), answer("")}, want: []string{climbClaim}, back: 1},
		"in code":                         {replies: []any{calls(climbRead("c1")), answer("Run `echo it has been updated`.")}, want: []string{"Run `echo it has been updated`."}},
		"a read beside it is no change":   {replies: []any{calls(climbRead("c1")), climbSays(climbClaim, climbRead("c2")), answer("It has no description.")}, want: []string{"It has no description."}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, c.replies...)
			if c.steps > 0 {
				h.svc.cfg.MaxSteps = c.steps
			}
			if c.lookups > 0 {
				h.svc.cfg.MaxToolCalls = c.lookups
			}
			if c.tokens > 0 {
				h.svc.cfg.MaxTurnTokens = c.tokens
			}
			e, streamed, replies := ask(t, h, "", climbChange)
			if !slices.Equal(replies, c.want) || sentBack(h) != c.back || streamed != strings.Join(c.want, "") {
				t.Errorf("sent back %d, replies %q, streamed %q, last message %+v", sentBack(h), replies, streamed, e.last("message"))
			}
		})
	}
	t.Run("kept beside its card, and declined", func(t *testing.T) {
		h := newHarness(t, PlanLimits{}, climbSays(climbClaim, climbPut("c1", "a1")), answer("Left as it was."))
		e, streamed, replies := ask(t, h, "", climbChange)
		a := pendingAction(t, e)
		if !slices.Equal(replies, []string{climbClaim}) || streamed != climbClaim || sentBack(h) != 0 {
			t.Errorf("streamed %q, replies %q", streamed, replies)
		}
		if err := h.svc.Decide(t.Context(), h.alice, a.ID, false, &events{}); err != nil {
			t.Fatal(err)
		}
	})
}
