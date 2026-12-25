package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Bounds on what a conversation carries over to a model that cannot read its history.
const (
	carriedMessages = 20
	carriedRunes    = 8000
	carriedEach     = 2000
)

// carriedNotice is what the person sees when a conversation carries on without the history the last model kept.
const carriedNotice = "This conversation continues on another model, which starts from what you can see here."

// movedNotice is what the person sees when a conversation carries on on another connection, which may be another provider: what was said so far goes there too, and short says that something was left out of it.
func movedNotice(connection string, carried, short bool) string {
	if carried {
		return "This conversation now continues on " + connection + ", which starts from what you can see here."
	}
	but := ""
	if short {
		but = ", except for what Marmot left out"
	}
	return "This conversation now continues on " + connection + ", which is sent everything in it so far, including what Marmot looked up" + but + "."
}

// hasGaps reports whether something is missing from the results in chat's history, from those the model is still owed or from those the person was shown. No result changes.
func (s *Service) hasGaps(ctx context.Context, convID string, chat modelconn.Session, owed []modelconn.Result) bool {
	missing := func(content string) bool {
		return slices.ContainsFunc([]string{notSent, noAddress, "because this model may not receive it", shortenedStart}, func(note string) bool { return strings.Contains(content, note) })
	}
	found := slices.ContainsFunc(owed, func(r modelconn.Result) bool {
		if missing(r.Content) || !canLeave(r.From) {
			return missing(r.Content)
		}
		h := chat.Classify(ctx, r.From)
		return h.Class != sensitivity.Clean && !s.models.MayHave(ctx, chat.Connection().ID, h)
	})
	chat.TrimResults(func(r llm.PastResult) (string, bool) {
		found = found || missing(r.Content)
		return "", false
	})
	if found {
		return true
	}
	withheld, err := s.store.hasWithheld(ctx, convID)
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not read whether a result was withheld, so the person is told that something was left out")
	}
	return withheld || err != nil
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
func (s *Service) transcript(ctx context.Context, convID string, before int64, holds sensitivity.Held) (said recap, noticed bool, err error) {
	msgs, err := s.store.messages(ctx, convID)
	if err != nil {
		return recap{}, false, err
	}
	actions, err := s.store.actions(ctx, convID)
	if err != nil {
		return recap{}, false, err
	}
	byID := map[string]*Action{}
	for _, a := range actions {
		byID[a.ID] = a
	}
	var lines []recap
	room := carriedRunes
	answered := false
	for _, m := range slices.Backward(msgs) {
		if before > 0 && m.ID >= before {
			continue
		}
		switch m.Role {
		case "assistant":
			answered = true
		case "notice":
			noticed = noticed || !answered
		}
		line := transcriptLine(m, byID, holds)
		if line.text == "" {
			continue
		}
		if room -= len([]rune(line.text)); room < 0 || len(lines) == carriedMessages {
			break
		}
		lines = append(lines, line)
	}
	slices.Reverse(lines)
	return joinRecaps(ctx, lines), noticed, nil
}

// actionOf is the change a message is about, or nil for any other message.
func actionOf(m *Message, actions map[string]*Action) *Action {
	var body struct {
		ActionID string `json:"action_id"`
	}
	if m.Role != "action" || json.Unmarshal(m.Body, &body) != nil {
		return nil
	}
	return actions[body.ActionID]
}

var dataTag = regexp.MustCompile(`data-[0-9a-f]{32}`)

// untagged is a message without the name of any data tag it repeats, so no model is told of one it was not given.
func untagged(s string) string { return dataTag.ReplaceAllString(s, "data") }

// ended is how a change stands, for a model to read.
func (a *Action) ended() string {
	if a.UndoneAt != nil {
		return "done, then undone by the person"
	}
	if a.UndoUnknown {
		return "done, though Marmot stopped while the person was undoing it, so it may or may not hold"
	}
	return a.Status
}

// transcriptLine is one message as a transcript tells it, and empty for one that is not part of what was said.
func transcriptLine(m *Message, actions map[string]*Action, holds sensitivity.Held) recap {
	plain := func(line string) recap { return recap{text: line, from: derived(holds), plain: line} }
	var body struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Body, &body) //nolint:errcheck // a body that cannot be read adds nothing
	switch m.Role {
	case "user":
		return plain("The person: " + truncate(untagged(body.Text), carriedEach))
	case "assistant":
		return plain("You: " + truncate(untagged(body.Text), carriedEach))
	case "action":
		a := actionOf(m, actions)
		if a == nil {
			return recap{}
		}
		title := a.Summary
		if a.Display != nil && a.Display.Title != "" {
			title = a.Display.Title
		}
		status := a.ended()
		line := plain(fmt.Sprintf("You asked for a change: %s (%s)", oneLine(title), status))
		if line.from = titleOrigin(a, holds); line.from.Kind == sensitivity.Untraced {
			line.plain = fmt.Sprintf("You asked for a change %s (%s)", unnamed, status)
		}
		return line
	}
	return recap{}
}

// joinRecaps is lines as one, a blank line between them.
func joinRecaps(ctx context.Context, lines []recap) recap {
	var text, plain []string
	var from []sensitivity.Origin
	for _, l := range lines {
		text, plain, from = append(text, l.text), append(plain, l.plain), append(from, l.from)
	}
	return recap{text: strings.Join(text, "\n\n"), from: together(ctx, from...), plain: strings.Join(plain, "\n\n")}
}

// wrapped is the recap as data.
func (r recap) wrapped(nonce string) recap {
	return recap{text: llm.WrapData(nonce, r.text), from: r.from, plain: llm.WrapData(nonce, r.plain)}
}

// unansweredNote comes before what unanswered returns.
const unansweredNote = "(Your answer just before this was cut short, so it may be missing above. This is what was said:)\n"

// unanswered is what was said in the turns just before the message before whose answers were stopped or failed, up to the last that was answered. The model's history keeps a turn only once it is answered, so without this "try again" would mean nothing to it.
func (s *Service) unanswered(ctx context.Context, convID string, before int64, holds sensitivity.Held) (recap, error) {
	msgs, err := s.store.messages(ctx, convID)
	if err != nil {
		return recap{}, err
	}
	var (
		lines, exchange []recap
		byID            map[string]*Action
		cut             bool
	)
	for _, m := range slices.Backward(msgs) {
		if (before > 0 && m.ID >= before) || len(lines)+len(exchange) >= carriedMessages {
			continue
		}
		if m.Role == "error" {
			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(m.Body, &body) //nolint:errcheck // a body that cannot be read is no failed answer
			cut = cut || slices.Contains([]errorCode{errStopped, errModelFailed, errModelBusy, errSensitiveData}, errorCode{body.Code})
			continue
		}
		if m.Role == "action" && byID == nil {
			actions, err := s.store.actions(ctx, convID)
			if err != nil {
				return recap{}, err
			}
			byID = map[string]*Action{}
			for _, a := range actions {
				byID[a.ID] = a
			}
		}
		if line := transcriptLine(m, byID, holds); line.text != "" {
			exchange = append(exchange, line)
		}
		if m.Role == "user" {
			if !cut {
				break
			}
			lines, exchange, cut = append(lines, exchange...), nil, false
		}
	}
	slices.Reverse(lines)
	return joinRecaps(ctx, lines), nil
}

// startAnew opens the conversation on a model that cannot read the history kept so far, with a data tag of its own. What the turn has for it is wrapped again under that tag, so nothing the last model was told of the old one passes for the new one's.
func (s *Service) startAnew(ctx context.Context, o modelconn.Opening, state *claimed, turn modelconn.Turn) (modelconn.Session, modelconn.Turn, error) {
	nonce, err := newSecret()
	if err != nil {
		return nil, turn, err
	}
	o.Scope, o.History, o.Holds = cacheScope(nonce), nil, state.holds
	chat, err := s.models.Open(ctx, o)
	if err != nil {
		return nil, turn, fmt.Errorf("opening a conversation: %w", err)
	}
	again := strings.NewReplacer(llm.DataTag(state.nonce), llm.DataTag(nonce))
	out := modelconn.Turn{}
	for _, p := range turn.Text {
		p.Text = again.Replace(p.Text)
		out.Text = append(out.Text, p)
	}
	for _, r := range turn.Results {
		r.Content = again.Replace(r.Content)
		out.Results = append(out.Results, r)
	}
	state.nonce = nonce
	return chat, out, nil
}

// carryOver is turn for a model that was not told anything of the conversation: with what the person can see of it, which is also returned. The person is told that it carries on elsewhere unless they already were.
func (s *Service) carryOver(ctx context.Context, convID string, state *claimed, turn modelconn.Turn, q *question, told bool, sink Sink) (modelconn.Turn, recap, error) {
	var before int64
	if q != nil {
		before = q.messageID
	}
	said, noticed, err := s.transcript(ctx, convID, before, state.holds)
	if err != nil {
		return turn, recap{}, err
	}
	out := modelconn.Turn{Text: turn.Text}
	if q == nil {
		// Nothing asks for these results in the new history, so they are told in words
		out.Text = note("The person has just decided on the changes you asked for last. What came of them:\n")
		for _, r := range turn.Results {
			out.Text = append(out.Text, modelconn.Piece{Text: r.Content + "\n", From: r.From})
		}
		out.Text = append(out.Text, note("\nSay briefly how it went.")...)
	}
	if said.text == "" {
		return out, recap{}, nil
	}
	said = said.wrapped(state.nonce)
	out.Text = slices.Concat(note("(This conversation began on another model. This is how it went so far, for you to carry on from:)\n"), say(said.text, said.from), note("\n\n"), out.Text)
	if !noticed && !told {
		s.notice(ctx, convID, carriedNotice, sink)
	}
	return out, said, nil
}
