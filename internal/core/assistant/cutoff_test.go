package assistant

import (
	"errors"
	"slices"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestAReplyCutOffIsAskedForAgainOnce(t *testing.T) {
	cut := func(text string, cs ...llm.ToolCall) *llm.Reply {
		return &llm.Reply{Text: text, Calls: cs, Stop: llm.StopMaxTokens}
	}
	h := newHarness(t, PlanLimits{}, cut("", call("q1", "query_data", queryIn{Source: "tools"})), answer("Hello."))
	if _, _, replies := ask(t, h, "", "hello"); !slices.Equal(replies, []string{"Hello."}) {
		t.Errorf("replies = %q", replies)
	}
	if again := h.model.Turns[1]; again.Text != shorter || len(again.Results) != 1 || !again.Results[0].IsError {
		t.Errorf("asked again with %+v", again)
	}
	h = newHarness(t, PlanLimits{}, cut(""), cut(""))
	e, _, _ := ask(t, h, "", "hello")
	if errs := messagesOf(t, e, "error"); len(errs) != 1 || errs[0]["code"] != "cut_off" {
		t.Errorf("errors = %v", errs)
	}
}

func TestAnUnreadableCallNeverShowsTheServersWords(t *testing.T) {
	bad := errors.New("status 500: error parsing tool call: invalid character 'W' looking for beginning of value")
	h := newHarness(t, PlanLimits{}, bad, bad)
	e, _, _ := ask(t, h, "", "hello")
	if errs := messagesOf(t, e, "error"); len(errs) != 1 || errs[0]["code"] != "model_failed" || errs[0]["text"] != unreadableTwice {
		t.Errorf("errors = %v", errs)
	}
}
