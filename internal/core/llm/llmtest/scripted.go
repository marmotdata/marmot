// Package llmtest has a stand-in model for testing agents without one.
package llmtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Scripted plays a fixed list of replies and keeps every turn it was sent.
// Each entry of Replies is a *llm.Reply, an error, or a
// func(llm.Turn) *llm.Reply. It serves one conversation at a time: Start
// and Chat both reset nothing but the system prompt and tools.
type Scripted struct {
	Replies []any
	Turns   []llm.Turn
	System  string
	Tools   []llm.ToolDef
	// Scope and Opened are what the last Chat was given.
	Scope  string
	Opened json.RawMessage
	// Trimmed is what TrimResults made of past results, by call id. Turns
	// keep each result as it was first sent.
	Trimmed map[string]string
	// tools names the tool each call the script made was for.
	tools map[string]string
}

// Name implements llm.Model.
func (m *Scripted) Name() string { return "scripted" }

// Start implements llm.Model.
func (m *Scripted) Start(system string, tools []llm.ToolDef) llm.Conversation {
	m.System, m.Tools = system, tools
	return m
}

// Chat implements llm.ChatModel. The history it hands back is the turns
// sent so far, which is enough for a test to see that it was stored.
func (m *Scripted) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	m.System, m.Tools, m.Scope, m.Opened = system, tools, scope, history
	return m, nil
}

// Send implements llm.Conversation.
func (m *Scripted) Send(_ context.Context, turn llm.Turn) (*llm.Reply, error) {
	m.Turns = append(m.Turns, turn)
	if len(m.Turns) > len(m.Replies) {
		return nil, errors.New("script exhausted")
	}
	switch r := m.Replies[len(m.Turns)-1].(type) {
	case *llm.Reply:
		return m.called(answer(r)), nil
	case error:
		return nil, r
	case func(llm.Turn) *llm.Reply:
		return m.called(answer(r(turn))), nil
	}
	panic(fmt.Sprintf("bad script entry %T", m.Replies[len(m.Turns)-1]))
}

func (m *Scripted) called(r *llm.Reply) *llm.Reply {
	if r == nil {
		return nil
	}
	if m.tools == nil {
		m.tools = map[string]string{}
	}
	for _, c := range r.Calls {
		m.tools[c.ID] = c.Name
	}
	return r
}

// TrimResults implements llm.Chat over the turns sent so far, recording
// what it changed in Trimmed.
func (m *Scripted) TrimResults(trim func(llm.PastResult) (string, bool)) {
	if m.Trimmed == nil {
		m.Trimmed = map[string]string{}
	}
	age := 0
	for i := len(m.Turns) - 1; i >= 0; i-- {
		for _, r := range m.Turns[i].Results {
			content, ok := m.Trimmed[r.CallID]
			if !ok {
				content = r.Content
			}
			if c, change := trim(llm.PastResult{CallID: r.CallID, Tool: m.tools[r.CallID], Content: content, IsError: r.IsError, Age: age}); change {
				m.Trimmed[r.CallID] = c
			}
		}
		if len(m.Turns[i].Results) > 0 {
			age++
		}
	}
}

// answer is r as the real client returns it, its text without the
// model's reasoning, so a script can be written as a model replies.
func answer(r *llm.Reply) *llm.Reply {
	if r == nil {
		return nil
	}
	text, _ := llm.StripReasoning(r.Text)
	if text == r.Text {
		return r
	}
	out := *r
	out.Text = text
	return &out
}

// SendStream implements llm.Chat, streaming the reply's text in one piece.
func (m *Scripted) SendStream(ctx context.Context, turn llm.Turn, onText func(string)) (*llm.Reply, error) {
	r, err := m.Send(ctx, turn)
	if err == nil && r.Text != "" && onText != nil {
		onText(r.Text)
	}
	return r, err
}

// History implements llm.Chat.
func (m *Scripted) History() (json.RawMessage, error) {
	raw, err := json.Marshal(m.Turns)
	if err != nil {
		return nil, fmt.Errorf("writing turns: %w", err)
	}
	return raw, nil
}
