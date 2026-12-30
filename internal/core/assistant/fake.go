package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// fakeModel stands in for a model in local development, so the panel can be worked on without one. It answers in a fixed way and asks for one of two harmless changes when asked: a "reviewed" tag on the asset whose page is open ("tag this"), or the dark theme ("dark mode"). It is connected only when the development-only variable MARMOT_DEV_FAKE_MODEL asks for it.
type fakeModel struct{}

// NewFakeModel returns the stand-in model for local development.
func NewFakeModel() llm.ChatModel { return fakeModel{} }

func (fakeModel) Name() string { return "stand-in" }

func (m fakeModel) Start(system string, tools []llm.ToolDef) llm.Conversation {
	c, _ := m.Chat("fake", system, tools, nil) //nolint:errcheck // never fails
	return c
}

func (fakeModel) Chat(_, _ string, _ []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	c := &fakeChat{}
	if len(history) > 0 {
		_ = json.Unmarshal(history, &c.turns) //nolint:errcheck // a stand-in starts over on history it cannot read
	}
	return c, nil
}

type fakeChat struct {
	turns []llm.Turn
	calls int
}

var pageID = regexp.MustCompile(`\(kind: asset\), id ([^\s,]+)`)

func (c *fakeChat) Send(ctx context.Context, turn llm.Turn) (*llm.Reply, error) {
	return c.SendStream(ctx, turn, nil)
}

func (c *fakeChat) SendStream(_ context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	c.turns = append(c.turns, turn)
	say := func(text string, calls ...llm.ToolCall) *llm.Reply {
		if onText != nil {
			for _, w := range strings.SplitAfter(text, " ") {
				onText(w)
			}
		}
		stop := llm.StopEnd
		if len(calls) > 0 {
			stop = llm.StopToolUse
		}
		return &llm.Reply{Text: text, Calls: calls, Stop: stop, Usage: llm.TokenUsage{Input: 200, Output: 40}}
	}
	call := func(name string, input any) llm.ToolCall {
		c.calls++
		raw, _ := json.Marshal(input) //nolint:errcheck // fixed inputs
		return llm.ToolCall{ID: fmt.Sprintf("fake_%d_%d", len(c.turns), c.calls), Name: name, Input: raw}
	}
	if turn.Text == "" {
		var b strings.Builder
		for _, r := range turn.Results {
			if r.IsError {
				fmt.Fprintf(&b, "That didn't happen: %s ", firstLine(r.Content))
			}
		}
		if b.Len() == 0 {
			b.WriteString("Done. ")
		}
		b.WriteString("(This is the stand-in model for local development.)")
		return say(strings.TrimSpace(b.String())), nil
	}
	lower := strings.ToLower(turn.Text)
	switch {
	case strings.Contains(lower, "tag"):
		if m := pageID.FindStringSubmatch(turn.Text); m != nil {
			return say("I'll tag this asset as reviewed.", call(toolCallAPI, map[string]any{
				"operation": "postAssetsTagsID", "path_params": map[string]string{"id": m[1]},
				"body": map[string]string{"tag": "reviewed"}, "reason": "Mark the asset as reviewed.",
			})), nil
		}
		return say("Open an asset and ask again, and I'll tag it."), nil
	case strings.Contains(lower, "dark"):
		return say("I'll switch you to the dark theme.", call(toolCallAPI, map[string]any{
			"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]string{"theme": "dark"}},
			"reason": "Use the dark theme.",
		})), nil
	}
	return say("I'm Marmot, running on a **stand-in model** for local development. Ask me to *tag this* on an asset page, or to switch to *dark mode*, to see a change waiting for approval.",
		call(toolNavigate, map[string]string{"path": "/discover", "label": "Discover data"})), nil
}

func (c *fakeChat) History() (json.RawMessage, error) {
	raw, err := json.Marshal(c.turns)
	if err != nil {
		return nil, fmt.Errorf("writing turns: %w", err)
	}
	return raw, nil
}

// TrimResults implements llm.Chat over the stand-in's turns, which do not say which tool each result is for.
func (c *fakeChat) TrimResults(trim func(llm.PastResult) (string, bool)) {
	age := 0
	for i := len(c.turns) - 1; i >= 0; i-- {
		results := c.turns[i].Results
		for j, r := range results {
			if content, change := trim(llm.PastResult{CallID: r.CallID, Content: r.Content, IsError: r.IsError, Age: age}); change {
				results[j].Content = content
			}
		}
		if len(results) > 0 {
			age++
		}
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return truncate(s, 200)
}
