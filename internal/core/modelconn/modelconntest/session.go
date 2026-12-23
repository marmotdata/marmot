// Package modelconntest has a modelconn.Session with no rule, for testing what goes through the gate with any llm.ChatModel. It classifies nothing, so what the rule does is tested with the real gate.
package modelconntest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Session sends everything to one model and keeps what it was given.
type Session struct {
	// Opening is what it was opened with, and Said every turn with its labels, the refused and failed ones included.
	Opening modelconn.Opening
	Said    []modelconn.Turn

	conn modelconn.Connection
	chat llm.Chat
}

// Open opens a session on res, whatever connection o asks for.
func Open(res *modelconn.Resolved, o modelconn.Opening) (*Session, error) {
	var system strings.Builder
	for _, p := range o.System {
		system.WriteString(p.Text)
	}
	chat, err := res.Model.Chat(o.Scope, system.String(), o.Tools, o.History)
	if err != nil {
		return nil, fmt.Errorf("opening the test's model: %w", err)
	}
	return &Session{Opening: o, conn: res.Connection, chat: chat}, nil
}

func (s *Session) Send(ctx context.Context, t modelconn.Turn, onText func(string)) (*llm.Reply, error) {
	s.Said = append(s.Said, t)
	turn := llm.Turn{}
	for _, p := range t.Text {
		turn.Text += p.Text
	}
	for _, r := range t.Results {
		turn.Results = append(turn.Results, r.ToolResult)
	}
	if onText == nil {
		return s.chat.Send(ctx, turn)
	}
	return s.chat.SendStream(ctx, turn, onText)
}

func (s *Session) Planning(context.Context) (bool, error) { return false, nil }

func (s *Session) Connection() modelconn.Connection { return s.conn }

func (s *Session) Holds() sensitivity.Held {
	return sensitivity.Held{Class: cmp.Or(s.Opening.Holds.Class, sensitivity.Clean), Why: s.Opening.Holds.Why}
}

// Classify tells only untraced text apart, since a test has no catalog to look anything else up in.
func (s *Session) Classify(_ context.Context, o sensitivity.Origin) sensitivity.Held {
	if o.Kind == sensitivity.Untraced {
		return sensitivity.Held{Class: sensitivity.UntracedText}
	}
	return sensitivity.Held{Class: sensitivity.Clean}
}

func (s *Session) History() (json.RawMessage, error) { return s.chat.History() }

func (s *Session) TrimResults(trim func(llm.PastResult) (string, bool)) { s.chat.TrimResults(trim) }

func (s *Session) Close(context.Context) {}

var _ modelconn.Session = (*Session)(nil)
