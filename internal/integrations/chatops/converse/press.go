package converse

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// pressClaim is the button of a notice in a channel, which package chatops makes. Anyone may press it, and Claim says who may claim.
const pressClaim = "claim"

// pressAgain is how long a press waits before it looks again whether its conversation is free.
const pressAgain = 200 * time.Millisecond

const (
	pressedLate  = "That button no longer does anything. Open Marmot to see how it stands."
	notYours     = "Only the person this was shown to can press that."
	pressElapsed = "It waited too long, so that button no longer works. Open Marmot to decide it."
)

// Press implements chatops.Conversation. It answers at once: what comes of the press shows on the message, and what the assistant has to add follows in the conversation.
func (s *Service) Press(ctx context.Context, connectionID string, p chat.Press) chat.PressResult {
	failed := func(err error, what string) chat.PressResult {
		log.Error().Err(err).Str("connection_id", connectionID).Msg(what)
		return chat.PressResult{Reply: tryLater}
	}
	at := place{connectionID: connectionID, target: chat.Target{ChannelID: p.On.ChannelID}, direct: p.Direct, actor: p.Actor}
	if !s.accounts.Allow(at.account(), s.now()) {
		return chat.PressResult{Reply: "You are pressing buttons quickly. Wait a minute and try again."}
	}
	u, _, err := s.deps.Bots.LinkedUser(ctx, p.Actor)
	if errors.Is(err, chatops.ErrNotLinked) {
		// A reply to a press is plain text
		return chat.PressResult{Reply: strings.ReplaceAll(howToStart(p.Actor.Provider), "`", "")}
	}
	if err != nil {
		return failed(err, "Reading who pressed a chat button failed")
	}
	b, err := s.store.button(ctx, connectionID, p.ButtonID)
	if err != nil {
		return failed(err, "Reading what a chat button means failed")
	}
	switch {
	case b == nil:
		return chat.PressResult{Reply: pressedLate}
	case b.userID != "" && b.userID != u.ID:
		return chat.PressResult{Reply: notYours}
	case b.used:
		return chat.PressResult{Reply: pressedLate}
	case !b.expiresAt.After(s.now()):
		return chat.PressResult{Reply: pressElapsed}
	}
	switch b.kind {
	case pressApprove, pressStop:
		return s.pressChange(ctx, at, u, b, p.On)
	case pressProposal, pressTurnDown:
		return s.pressOwn(ctx, at, u, b, p.On)
	case pressClaim:
		if s.deps.Claim == nil {
			break
		}
		reply, update, err := s.deps.Claim(ctx, connectionID, u.ID, b.ref, p.On)
		if err != nil {
			log.Warn().Err(err).Str("connection_id", connectionID).Msg("Claiming a change in chat failed")
		}
		return chat.PressResult{Reply: reply, Update: update}
	}
	return chat.PressResult{Reply: pressedLate}
}

// pressChange decides on a change of a conversation, where that conversation is held.
func (s *Service) pressChange(ctx context.Context, at place, u *user.User, b *button, on chat.Ref) chat.PressResult {
	failed := func(err error) chat.PressResult {
		log.Error().Err(err).Str("connection_id", at.connectionID).Msg("Acting on a chat button failed")
		return chat.PressResult{Reply: tryLater}
	}
	parts := strings.SplitN(b.ref, " ", 4)
	if len(parts) != 4 {
		return chat.PressResult{Reply: pressedLate}
	}
	at.target.ThreadID = parts[3]
	approve := b.kind == pressApprove
	if approve && !at.direct {
		return chat.PressResult{Reply: "Changes are only approved in a direct message."}
	}
	who := audience{}
	// apart is where they were sent a change of a channel's conversation to decide, which goes on in the channel
	var apart *place
	channel, shared, err := s.store.home(ctx, parts[0])
	if err != nil {
		return failed(err)
	}
	if at.direct && shared {
		shown, err := s.store.post(ctx, at.connectionID, on.ChannelID, on.MessageID)
		if err != nil {
			return failed(err)
		}
		if shown == nil || shown.refersTo != parts[2] {
			return chat.PressResult{Reply: pressedLate}
		}
		from := at
		apart, at.direct, at.target.ChannelID = &from, false, channel
	}
	if !at.direct {
		if who, err = s.audience(ctx, at.connectionID, at.target.ChannelID); errors.Is(err, errNoAnswers) {
			return chat.PressResult{Reply: pressedLate}
		}
		if err != nil {
			return failed(err)
		}
	}
	t, err := s.store.hold(ctx, parts[0], parts[1], u.ID, who, s.now())
	// The card is there a moment before its turn is over, and somebody quick should not have to press twice
	for wait := s.pressWait; errors.Is(err, errThreadBusy) && wait > 0 && chat.Sleep(ctx, pressAgain) == nil; wait -= pressAgain {
		t, err = s.store.hold(ctx, parts[0], parts[1], u.ID, who, s.now())
	}
	switch {
	case errors.Is(err, errThreadBusy):
		return chat.PressResult{Reply: "I am still working on your last message here. Press it again when I am done."}
	case errors.Is(err, errThreadGone):
		return chat.PressResult{Reply: pressedLate}
	case err != nil:
		return failed(err)
	}
	letGo := func() { s.store.release(context.WithoutCancel(ctx), t, s.now()) }
	spent, err := s.store.use(ctx, b, s.now())
	if err != nil || !spent {
		letGo()
		if err != nil {
			return failed(err)
		}
		return chat.PressResult{Reply: pressedLate}
	}
	turn := &turn{s: s, at: at, user: u, audience: who, thread: t, quiet: true}
	if !s.start(func(ctx context.Context) {
		turn.run(ctx, func(ctx context.Context, c assistant.Caller, sink assistant.Sink) error {
			// Only a message that showed all of a change has the button that approves it
			d := assistant.Decision{Approve: approve, Version: b.version, ShownInFull: approve}
			if approve && apart != nil {
				own, err := s.caller(ctx, u, *apart, audience{})
				if err != nil {
					return err
				}
				d.By = &own
			}
			return turn.decide(ctx, c, parts[2], d, sink)
		})
	}) {
		letGo()
		return chat.PressResult{Reply: tryLater}
	}
	return chat.PressResult{}
}
