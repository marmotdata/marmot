package assistant

import (
	"slices"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// withButton is a reply with a button to a page, whose address navigate may refuse.
func withButton(text, id, path string) *llm.Reply {
	return &llm.Reply{Text: text, Calls: []llm.ToolCall{call(id, toolNavigate, map[string]any{"path": path, "label": "Read more"})}, Stop: llm.StopToolUse}
}

// A model that hears of its button after it answered writes its answer again, with the address the button did not take.
func TestAnAnswerIsNotSaidTwice(t *testing.T) {
	const docs = "https://marmotdata.io/docs/lineage"
	for name, c := range map[string]struct {
		first, then string
		want        []string
	}{
		"with more":       {"Yes. It has two parts.", "Yes. It has two parts. The page is " + docs + ".", []string{"Yes. It has two parts.", "The page is " + docs + "."}},
		"its end changed": {"Yes. It has two parts. See \"Lineage\".", "Yes. It has two parts. See \"Lineage\", at " + docs + ".", []string{"Yes. It has two parts. See \"Lineage\".", "See \"Lineage\", at " + docs + "."}},
		"as it was":       {"Yes. It has two parts.", "Yes. It has two parts.", []string{"Yes. It has two parts."}},
		"in paragraphs":   {"Yes.\n\n- one\n- two", "Yes.\n\n- one\n- two\n\nThe page is " + docs + ".", []string{"Yes.\n\n- one\n- two", "The page is " + docs + "."}},
		"another answer":  {"Yes. It has two parts. Both are on.", "Yes. It has three parts. One is off.", []string{"Yes. It has two parts. Both are on.", "Yes. It has three parts. One is off."}},
		"a word alike":    {"Yes", "Yesterday it ran.", []string{"Yes", "Yesterday it ran."}},
		"half of code":    {"Run this:\n```\na\nb", "Run this:\n```\na\nb\nc\n```", []string{"Run this:\n```\na\nb", "Run this:\n```\na\nb\nc\n```"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, withButton(c.first, "n", docs), answer(c.then))
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, "", "Is there lineage?", nil, e); err != nil {
				t.Fatal(err)
			}
			if got := replies(t, h, e); !slices.Equal(got, c.want) {
				t.Errorf("the conversation keeps %q, want %q", got, c.want)
			}
			if got := streamed(e); !slices.Equal(got, c.want) {
				t.Errorf("the panel shows %q, want %q", got, c.want)
			}
			if codes := errorCodes(e); len(codes) != 0 {
				t.Errorf("errors shown = %q", codes)
			}
		})
	}
}

// streamed is each text as it stood in the panel when its message replaced it.
func streamed(e *events) (out []string) {
	now := ""
	for i, name := range e.list {
		switch d := e.data[i].(type) {
		case map[string]string:
			switch name {
			case "text":
				now += d["text"]
			case "retract":
				now = ""
			}
		case *Message:
			if d.Role == "assistant" {
				out, now = append(out, now), ""
			}
		}
	}
	if now != "" {
		out = append(out, "left: "+now)
	}
	return out
}

func TestNoTurnEndsInSilence(t *testing.T) {
	for name, end := range map[string]llm.StopReason{"another reason": llm.StopOther, "calls that are not there": llm.StopToolUse} {
		h := newHarness(t, PlanLimits{}, &llm.Reply{Stop: end})
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, "", "Who am I?", nil, e); err != nil {
			t.Fatal(err)
		}
		if codes := errorCodes(e); len(codes) != 1 {
			t.Errorf("%s: the person reads nothing: %q, %q", name, codes, e.list)
		}
	}
}
