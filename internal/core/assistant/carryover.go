package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Bounds on what a conversation carries over to a model that cannot read its history.
const (
	carriedMessages = 20
	carriedRunes    = 8000
	carriedEach     = 2000
)

// carriedNotice is what the person sees when a conversation carries on without the history the last model kept.
const carriedNotice = "This conversation continues on another model, which starts from what you can see here."

// movedNotice is what the person sees when a conversation carries on on another connection, which may be another provider: what was said so far goes there too.
func movedNotice(connection string, carried bool) string {
	if carried {
		return "This conversation now continues on " + connection + ", which starts from what you can see here."
	}
	return "This conversation now continues on " + connection + ", which is sent everything in it so far, including what Marmot looked up."
}

// notice stores and shows a line about the conversation itself.
func (s *Service) notice(ctx context.Context, convID, text string, sink Sink) {
	m, err := s.store.addMessage(ctx, convID, "notice", map[string]string{"text": text}, s.now())
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not store a notice")
		return
	}
	sink.Event("message", m)
}

// transcript is the end of a conversation as the person saw it: what each side wrote and what became of each change. The results of tools are not in it, so the model looks things up again. Messages from before on are left out, and noticed reports that the person was already told of the change of model since the last answer.
func (s *Service) transcript(ctx context.Context, convID string, before int64) (text string, noticed bool, err error) {
	msgs, err := s.store.messages(ctx, convID)
	if err != nil {
		return "", false, err
	}
	actions, err := s.store.actions(ctx, convID)
	if err != nil {
		return "", false, err
	}
	byID := map[string]*Action{}
	for _, a := range actions {
		byID[a.ID] = a
	}
	var lines []string
	room := carriedRunes
	answered := false
	for _, m := range slices.Backward(msgs) {
		if before > 0 && m.ID >= before {
			continue
		}
		var body struct {
			Text     string `json:"text"`
			ActionID string `json:"action_id"`
		}
		_ = json.Unmarshal(m.Body, &body) //nolint:errcheck // a body that cannot be read adds nothing
		line := ""
		switch m.Role {
		case "user":
			line = "The person: " + truncate(body.Text, carriedEach)
		case "assistant":
			answered = true
			line = "You: " + truncate(body.Text, carriedEach)
		case "notice":
			noticed = noticed || !answered
		case "action":
			if a := byID[body.ActionID]; a != nil {
				title := a.Summary
				if a.Display != nil && a.Display.Title != "" {
					title = a.Display.Title
				}
				status := a.Status
				if a.UndoneAt != nil {
					status = "done, then undone by the person"
				}
				line = fmt.Sprintf("You asked for a change: %s (%s)", oneLine(title), status)
			}
		}
		if line == "" {
			continue
		}
		if room -= len([]rune(line)); room < 0 || len(lines) == carriedMessages {
			break
		}
		lines = append(lines, line)
	}
	slices.Reverse(lines)
	return strings.Join(lines, "\n\n"), noticed, nil
}

// carryOver opens the conversation anew on a model that cannot read the history kept so far, telling it what the person can see of the conversation and telling the person that it did unless they were already told of the move. It returns the chat, the turn to send it and what that turn says of before.
func (s *Service) carryOver(ctx context.Context, convID string, state *claimed, sess *session, turn llm.Turn, q *question, told bool, sink Sink) (llm.Chat, llm.Turn, string, error) {
	var before int64
	if q != nil {
		before = q.messageID
	}
	said, noticed, err := s.transcript(ctx, convID, before)
	if err != nil {
		return nil, turn, "", err
	}
	chat, err := sess.res.Model.Chat(cacheScope(state.nonce), sess.system, sess.tools, nil)
	if err != nil {
		return nil, turn, "", fmt.Errorf("opening a conversation: %w", err)
	}
	out := llm.Turn{Text: turn.Text}
	if q == nil {
		// Nothing asks for these results in the new history, so they are told in words
		var b strings.Builder
		b.WriteString("The person has just decided on the changes you asked for last. What came of them:\n")
		for _, r := range turn.Results {
			b.WriteString(r.Content)
			b.WriteString("\n")
		}
		b.WriteString("\nSay briefly how it went.")
		out.Text = b.String()
	}
	if said == "" {
		return chat, out, "", nil
	}
	said = llm.WrapData(state.nonce, said)
	out.Text = "(This conversation began on another model. This is how it went so far, for you to carry on from:)\n" + said + "\n\n" + out.Text
	if !noticed && !told {
		s.notice(ctx, convID, carriedNotice, sink)
	}
	return chat, out, said, nil
}
