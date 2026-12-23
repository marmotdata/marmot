package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// runOn runs cfg on model with no rule about what it may be sent, for tests of everything else.
func runOn(ctx context.Context, model llm.Model, backend Backend, rec Recorder, cfg Config) Outcome {
	return Run(ctx, &openGate{model: model}, modelconn.Opening{}, backend, rec, cfg)
}

// openGate is a gate that lets everything through to one model.
type openGate struct {
	model llm.Model
	turns []modelconn.Turn
}

func (g *openGate) Open(_ context.Context, o modelconn.Opening) (modelconn.Session, error) {
	var system strings.Builder
	for _, p := range o.System {
		system.WriteString(p.Text)
	}
	return &openSession{gate: g, chat: g.model.Start(system.String(), o.Tools)}, nil
}

type openSession struct {
	gate *openGate
	chat llm.Conversation
	// untraced is set once it was sent text that cannot be traced to the catalog, which is all this gate tells apart.
	untraced bool
}

func (s *openSession) Send(ctx context.Context, t modelconn.Turn, _ func(string)) (*llm.Reply, error) {
	s.gate.turns = append(s.gate.turns, t)
	turn := llm.Turn{Text: pieces(t.Text).String()}
	for _, p := range t.Text {
		s.untraced = s.untraced || p.From.Kind == sensitivity.Untraced
	}
	for _, r := range t.Results {
		s.untraced = s.untraced || r.From.Kind == sensitivity.Untraced
		turn.Results = append(turn.Results, r.ToolResult)
	}
	return s.chat.Send(ctx, turn)
}

func (s *openSession) Planning(context.Context) (bool, error) { return false, nil }
func (s *openSession) Connection() modelconn.Connection       { return modelconn.Connection{} }
func (s *openSession) History() (json.RawMessage, error)      { return nil, errors.New("not used") }
func (s *openSession) TrimResults(func(llm.PastResult) (string, bool)) {
}
func (s *openSession) Classify(_ context.Context, o sensitivity.Origin) sensitivity.Held {
	if o.Kind == sensitivity.Untraced {
		return sensitivity.Held{Class: sensitivity.UntracedText}
	}
	return sensitivity.Held{Class: sensitivity.Clean}
}

func (s *openSession) Holds() sensitivity.Held {
	if s.untraced {
		return sensitivity.Held{Class: sensitivity.UntracedText}
	}
	return sensitivity.Held{Class: sensitivity.Clean}
}
func (s *openSession) Close(context.Context) {}
