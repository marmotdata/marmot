package converse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// A change in Marmot itself that someone asks for in a channel is sent to them alone, in a direct message that shows all of it, and is approved there. The message belongs to the channel's conversation, so what is decided on either of the two shows on both.

const (
	toApproveOpen = "To approve it, open it in Marmot."
	sentToYou     = "I sent it to you in a direct message, where you can approve it."
	sentTooLong   = "I sent it to you in a direct message. It is too long to approve there, so open it in Marmot."
)

// shownAs stands for exactly what a change through Marmot's own API would send, so that an approval holds for what its message showed.
func shownAs(a *assistant.Action) string {
	sum := sha256.Sum256([]byte(a.Method + "\n" + a.Path + "\n" + string(a.Body)))
	return hex.EncodeToString(sum[:])
}

// isApart reports whether a message about a change of this conversation is the one its person was sent alone.
func (t *turn) isApart(p post) bool { return !t.at.direct && p.channelID != t.at.target.ChannelID }

// changeRecord is what to record about a message that shows a change in Marmot itself. It is open while the change runs, so that how it ended is shown even when the process that ran it is gone.
func changeRecord(a *assistant.Action) post {
	rec := post{kind: kindAnswer, refersTo: a.ID, state: stateDone}
	if a.Status == assistant.ActionRunning {
		rec.state = stateOpen
	}
	return rec
}

func (t *turn) apartView(a *assistant.Action, problem string) changeView {
	v := changeView{url: t.conversationURL(t.thread.conversationID), note: stands(a), stopLabel: "Cancel"}
	v.title, v.brief, v.full = apiChange(a)
	if a.Status == assistant.ActionPending {
		version := shownAs(a)
		v.approve, v.stop, v.note = t.button(pressApprove, a, version), t.button(pressStop, a, version), "You asked for this in a channel. Nothing has changed yet. Approve it to go ahead."
	}
	v.note = join(problem, v.note)
	return v
}

// apartMessage is the change as its person alone is shown it.
func (t *turn) apartMessage(ctx context.Context, a *assistant.Action, problem string) chat.Outgoing {
	return t.s.withButtons(ctx, t.platform.Limits(), t.linkBase, t.apartView(a, problem))
}

// sendApart sends whoever asked for a change in a channel the change in a direct message, once, and says so.
func (t *turn) sendApart(ctx context.Context, a *assistant.Action) string {
	// Said from the change alone, so that it reads the same when the message was sent before
	said := sentToYou
	if _, buttons := t.apartView(a, "").message(t.platform.Limits(), t.linkBase); !slices.ContainsFunc(buttons, func(b *button) bool { return b.kind == pressApprove }) {
		said = sentTooLong
	}
	posts, err := t.s.store.changePosts(ctx, t.thread, a.ID)
	if err == nil && slices.ContainsFunc(posts, t.isApart) {
		return said
	}
	if err == nil && t.at.actor.UserID == "" {
		return toApproveOpen
	}
	if err == nil {
		err = t.sendDirect(ctx, a)
	}
	if err != nil {
		log.Warn().Err(err).Str("connection_id", t.at.connectionID).Msg("Sending someone their own change in a direct message failed")
		// It may have arrived all the same
		if err := t.s.store.drop(ctx, t.thread, a.ID); err != nil {
			log.Warn().Err(err).Msg("The buttons of a change in chat could not be taken back")
		}
		return toApproveOpen
	}
	return said
}

func (t *turn) sendDirect(ctx context.Context, a *assistant.Action) error {
	out := t.apartMessage(ctx, a, "")
	var ref chat.Ref
	err := chat.Retry(ctx, replyWait, func(ctx context.Context) error {
		channel, err := t.platform.DirectChannel(ctx, t.creds, t.at.actor.UserID)
		if err == nil {
			ref, err = t.platform.Send(ctx, t.creds, chat.Target{ChannelID: channel}, out)
		}
		return err
	})
	if err != nil {
		return chatops.Clean(t.creds, err)
	}
	// A message there is no record of approves nothing
	return t.s.store.posted(context.WithoutCancel(ctx), t.at.connectionID, ref, t.thread.id, changeRecord(a), t.s.now())
}

// catchUp edits the messages of changes that were decided in Marmot, that nobody decided in time or whose press came to nothing.
func (s *Service) catchUp(ctx context.Context) {
	list, err := s.store.behind(ctx, s.now())
	if err != nil {
		if ctx.Err() == nil {
			log.Warn().Err(err).Msg("Looking for changes that ended outside chat failed")
		}
		return
	}
	for _, b := range list {
		if ctx.Err() != nil {
			return
		}
		if err := s.showEnded(ctx, b); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Str("connection_id", b.connectionID).Msg("The messages of a change that ended outside chat could not be edited")
		}
	}
}

func (s *Service) showEnded(ctx context.Context, b behind) error {
	parts := strings.SplitN(b.ref, " ", 4)
	if len(parts) != 4 {
		return nil
	}
	t := &turn{s: s, thread: &thread{id: parts[0], conversationID: parts[1]}, at: place{connectionID: b.connectionID, target: chat.Target{ChannelID: b.channelID, ThreadID: parts[3]}, direct: !b.shared}}
	var err error
	if t.creds, t.platform, err = s.deps.Bots.Credentials(ctx, b.connectionID); err != nil {
		return err
	}
	t.at.actor.Provider = t.platform.Provider()
	t.linkBase = s.deps.Bots.URL(ctx, b.connectionID, "")
	t.user, err = s.deps.Users.Get(ctx, b.userID)
	if errors.Is(err, user.ErrUserNotFound) || err == nil && !t.user.Active {
		return s.store.drop(ctx, t.thread, parts[2])
	}
	if err != nil {
		return err
	}
	if b.shared {
		// Whoever reads the channel now may not be who it was written for
		_, unknown := s.audience(ctx, b.connectionID, b.channelID)
		t.bare = unknown != nil
		if t.bare && b.waits {
			// A new button would do no more than the old one, until somebody is answered there again
			return nil
		}
	}
	// Only how their own change stands is read, and nothing is asked of a model
	t.caller = assistant.Caller{UserID: t.user.ID, Principal: auth.NewUserPrincipal(t.user), Via: assistant.Via{Surface: t.at.actor.Provider}}
	a, err := t.action(ctx, parts[2])
	if err != nil {
		return err
	}
	t.redraw(ctx, a, "")
	return nil
}
