package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// cutShort is a model whose person stops it once it has given its scripted replies and then written said. Like the real clients it keeps no history of a turn it did not answer.
type cutShort struct {
	*llmtest.Scripted
	said string
	stop context.CancelFunc
}

func (m *cutShort) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	if _, err := m.Scripted.Chat(scope, system, tools, history); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *cutShort) History() (json.RawMessage, error) {
	return json.RawMessage(`{"messages":[]}`), nil
}

func (m *cutShort) SendStream(ctx context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	if len(m.Turns) < len(m.Replies) {
		return m.Scripted.SendStream(ctx, turn, onText)
	}
	if m.said != "" {
		onText(m.said)
	}
	m.stop()
	return nil, ctx.Err()
}

func TestAStoppedAnswerIsKeptAndIsNoFailure(t *testing.T) {
	for name, said := range map[string]string{"while it was written": "Orders feeds two dash", "before the first word": ""} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{})
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			// Text before the first lookup is held back, so what is cut short here is an answer the person was reading
			var before []any
			if said != "" {
				before = []any{calls(call("c1", "call_api", apiCall{Operation: "getUsersMe"}))}
			}
			h.models.res.Model = &cutShort{Scripted: &llmtest.Scripted{Replies: before}, said: said, stop: stop}
			e := &events{}
			if err := h.svc.Send(ctx, h.alice, "", "What does orders feed?", nil, e); err != nil {
				t.Fatal(err)
			}
			id := conversationID(t, e)
			d, err := h.svc.Conversation(t.Context(), h.alice.UserID, id)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range d.Messages {
				if m.Role == "step" {
					continue
				}
				var b struct{ Text, Code string }
				if err := json.Unmarshal(m.Body, &b); err != nil {
					t.Fatal(err)
				}
				got = append(got, m.Role+" "+b.Text+b.Code)
			}
			want := []string{"user What does orders feed?"}
			if said != "" {
				want = append(want, "assistant "+said)
			}
			want = append(want, "error stopped")
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("kept %q, want %q", got, want)
			}

			// The model hears what it missed with the next message, and only then, and the person is not told of a change of model
			next := &llmtest.Scripted{Replies: []any{answer("Two dashboards."), answer("Any time.")}}
			h.models.res.Model = next
			e = &events{}
			for _, text := range []string{"Try again", "Thanks"} {
				if err := h.svc.Send(t.Context(), h.alice, id, text, nil, e); err != nil {
					t.Fatal(err)
				}
			}
			if first := next.Turns[0].Text; !strings.Contains(first, "The person: What does orders feed?") || !strings.Contains(first, said) || !strings.Contains(first, "Try again") {
				t.Errorf("the next turn = %s", first)
			}
			if second := next.Turns[1].Text; strings.Contains(second, "What does orders feed?") {
				t.Errorf("it was told twice: %s", second)
			}
			if n := messagesOf(t, e, "notice"); len(n) != 0 {
				t.Errorf("notices = %v", n)
			}
		})
	}
}
