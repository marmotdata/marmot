package chatops

import (
	"context"
	"errors"
	"slices"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// handler takes what a platform hands over on one listener, which may serve several connections.
type handler struct {
	svc      *Service
	provider string
	// connections are those this listener serves. An event for any other is another listener's to handle.
	connections []string
	onConnected func(bool)
}

var (
	_ chat.Handler        = (*handler)(nil)
	_ chat.ChannelWatcher = (*handler)(nil)
	_ chat.DirectChannels = (*handler)(nil)
)

func (h *handler) about() fault.About { return fault.About{"provider": h.provider} }

// Connected implements chat.Handler.
func (h *handler) Connected(on bool) { h.onConnected(on) }

// Message implements chat.Handler. A mention in a workspace nobody connected is answered with that and nothing else, and one that could not be recorded and queued is left for the platform to deliver again.
func (h *handler) Message(ctx context.Context, in chat.Inbound) (err error) {
	defer fault.Caught(h.about(), "Taking in a chat message failed", func() { err = fault.Err })
	id, err := h.connectionFor(ctx, &in.Actor, in.Direct)
	if err == nil && h.svc.talk == nil {
		return nil
	}
	if errors.Is(err, ErrConnection) {
		if h.svc.talk != nil && !in.Direct && len(h.connections) > 0 {
			h.svc.talk.NotConnected(h.connections[0], in)
		}
		return nil
	}
	if err != nil {
		return err
	}
	// Looked up before the limit, since a message that comes again after a restart is not a person writing too fast
	if again, err := h.svc.store.seen(ctx, id, in.EventID); err != nil || again {
		return err
	}
	if !h.allow(id, in.Actor, in.Target.ChannelID, in.Direct) {
		h.svc.talk.TooFast(id, in)
		return nil
	}
	first, err := h.svc.store.firstTime(ctx, id, in.EventID, h.svc.now())
	if err != nil || !first {
		return err
	}
	if in.External {
		h.svc.learnExternal(ctx, id, in.Target.ChannelID, true)
	}
	if err := h.svc.talk.Message(ctx, id, in); err != nil {
		// Not taken in after all. If this fails as well, the message is lost rather than answered twice
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbTimeout)
		defer cancel()
		return errors.Join(err, h.svc.store.notSeen(cctx, id, in.EventID))
	}
	return nil
}

func (h *handler) allow(id string, from chat.Actor, channelID string, direct bool) bool {
	if direct {
		channelID = ""
	}
	return h.svc.talk == nil || h.svc.talk.Allow(id, from, channelID)
}

// Command implements chat.Handler.
func (h *handler) Command(ctx context.Context, cmd chat.Command) (out chat.Outgoing) {
	private := func(out chat.Outgoing) chat.Outgoing {
		if !cmd.Direct {
			out.OnlyTo = cmd.Actor.UserID
		}
		return out
	}
	reply := func(text string) chat.Outgoing { return private(chat.Outgoing{Text: text}) }
	defer fault.Caught(h.about(), "Answering a chat command failed", func() { out = reply(replyTryLater) })
	accounts, err := h.accounts(ctx, cmd.Actor, cmd.Direct)
	id := ""
	if err == nil {
		id, err = h.connectionFor(ctx, &cmd.Actor, cmd.Direct)
	}
	if errors.Is(err, ErrConnection) {
		return reply(replyNotConnected)
	}
	if err != nil {
		log.Error().Err(err).Str("provider", h.provider).Msg("Finding the connection of a chat command failed")
		return reply(replyTryLater)
	}
	if !h.allow(id, cmd.Actor, cmd.Target.ChannelID, cmd.Direct) {
		return reply(replyTooFast)
	}
	// A link code works once, so its command delivered again would read as a wrong one
	first, err := h.svc.store.firstTime(ctx, id, cmd.EventID, h.svc.now())
	if err != nil {
		log.Error().Err(err).Str("provider", h.provider).Msg("Recording a chat command failed")
		return reply(replyTryLater)
	}
	if !first {
		return chat.Outgoing{}
	}
	switch cmd.Name {
	case chat.CommandLink:
		return private(h.svc.link(ctx, id, accounts, cmd.Arg))
	case chat.CommandUnlink:
		return reply(h.svc.unlink(ctx, accounts))
	}
	if h.svc.talk == nil {
		return private(h.svc.howToLink(ctx, id, cmd.Actor.Provider))
	}
	return h.svc.talk.Command(ctx, id, cmd)
}

// Press implements chat.Handler.
func (h *handler) Press(ctx context.Context, p chat.Press) (res chat.PressResult) {
	defer fault.Caught(h.about(), "Acting on a chat button failed", func() { res = chat.PressResult{Reply: replyTryLater} })
	accounts, err := h.accounts(ctx, p.Actor, p.Direct)
	id := ""
	if err == nil {
		id, err = h.connectionFor(ctx, &p.Actor, p.Direct)
	}
	if errors.Is(err, ErrConnection) {
		return chat.PressResult{Reply: replyNotConnected}
	}
	if err != nil {
		log.Error().Err(err).Str("provider", h.provider).Msg("Finding the connection of a chat button failed")
		return chat.PressResult{Reply: replyTryLater}
	}
	if !h.allow(id, p.Actor, "", true) {
		return chat.PressResult{Reply: replyTooFast}
	}
	first, err := h.svc.store.firstTime(ctx, id, p.EventID, h.svc.now())
	if err != nil {
		log.Error().Err(err).Str("provider", h.provider).Msg("Recording a chat button failed")
		return chat.PressResult{Reply: replyTryLater}
	}
	if !first {
		return chat.PressResult{}
	}
	ref, err := h.svc.store.linkButton(ctx, h.connections, p.ButtonID)
	if err == nil {
		return h.svc.pressLink(ctx, accounts, ref)
	}
	if !errors.Is(err, ErrNotFound) {
		log.Error().Err(err).Str("provider", h.provider).Msg("Reading what a chat button means failed")
		return chat.PressResult{Reply: replyTryLater}
	}
	if h.svc.talk == nil {
		return chat.PressResult{}
	}
	return h.svc.talk.Press(ctx, id, p)
}

// ChannelChanged implements chat.ChannelWatcher.
func (h *handler) ChannelChanged(ctx context.Context, c chat.ChannelChange) {
	defer fault.Caught(h.about(), "Recording a change of a chat channel failed")
	ws, err := h.workspaces(ctx)
	if err != nil {
		log.Error().Err(err).Str("provider", h.provider).Msg("Finding the connection of a chat channel failed")
		return
	}
	for _, w := range ws {
		if w.WorkspaceID != c.WorkspaceID {
			continue
		}
		if err := h.svc.store.channelChanged(ctx, w.ConnectionID, c, h.svc.now()); err != nil {
			log.Error().Err(err).Str("provider", h.provider).Msg("Recording a channel the bot was added to failed")
		}
	}
}

// DirectChannels implements chat.DirectChannels.
func (h *handler) DirectChannels(ctx context.Context) ([]string, error) {
	ws, err := h.workspaces(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(ws))
	for i, w := range ws {
		ids[i] = w.ConnectionID
	}
	return h.svc.store.directChannels(ctx, h.provider, ids)
}

// sameEverywhere reports whether a provider's user ids name the same person in every workspace. Slack's do not: each workspace gives out its own.
func sameEverywhere(provider string) bool {
	return provider == chat.ProviderDiscord || provider == chat.ProviderTelegram
}

// connectionFor finds the connection an account's workspace belongs to, and names the workspace on actor. A direct message may come from no workspace, and then it belongs to where the account is linked, or to the first of the listener's connections when it is not linked yet. An account linked to different users is left without a workspace, which LinkedUser refuses.
func (h *handler) connectionFor(ctx context.Context, actor *chat.Actor, direct bool) (string, error) {
	accounts, err := h.accounts(ctx, *actor, direct)
	if err != nil {
		return "", err
	}
	if actor.WorkspaceID != "" {
		i := slices.IndexFunc(accounts, func(a account) bool { return a.actor.WorkspaceID == actor.WorkspaceID })
		*actor = accounts[i].actor
		return accounts[i].connectionID, nil
	}
	chosen, linkedTo := accounts[0], ""
	for _, a := range accounts {
		l, err := h.svc.store.linkFor(ctx, a.actor.Provider, a.actor.WorkspaceID, a.actor.UserID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if linkedTo != "" && l.UserID != linkedTo {
			return accounts[0].connectionID, nil
		}
		if linkedTo == "" {
			chosen, linkedTo = a, l.UserID
		}
	}
	*actor = chosen.actor
	return chosen.connectionID, nil
}

// account is a chat account in the workspace of one connection.
type account struct {
	actor        chat.Actor
	connectionID string
}

// accounts returns where an account that wrote to this listener's bot is the same person: its own workspace, and where user ids are the same everywhere the listener's other workspaces too. There is always at least one, or ErrConnection.
func (h *handler) accounts(ctx context.Context, actor chat.Actor, direct bool) ([]account, error) {
	everywhere := sameEverywhere(h.provider)
	if actor.UserID == "" || actor.Provider != h.provider || (actor.WorkspaceID == "" && (!everywhere || !direct)) {
		return nil, ErrConnection
	}
	ws, err := h.workspaces(ctx)
	if err != nil {
		return nil, err
	}
	if actor.WorkspaceID != "" && !slices.ContainsFunc(ws, func(w chat.Workspace) bool { return w.WorkspaceID == actor.WorkspaceID }) {
		return nil, ErrConnection
	}
	var out []account
	for _, w := range ws {
		if everywhere || w.WorkspaceID == actor.WorkspaceID {
			a := actor
			a.WorkspaceID, a.WorkspaceName = w.WorkspaceID, w.Name
			out = append(out, account{actor: a, connectionID: w.ConnectionID})
		}
	}
	if len(out) == 0 {
		return nil, ErrConnection
	}
	return out, nil
}

// workspaces are the working connections this listener serves. A bot can be added to a workspace nobody connected to Marmot, and nothing from there is listened to.
func (h *handler) workspaces(ctx context.Context) ([]chat.Workspace, error) {
	ws, err := h.svc.conns.ChatWorkspaces(ctx, h.provider)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(ws, func(w chat.Workspace) bool {
		return !w.OK || w.WorkspaceID == "" || !slices.Contains(h.connections, w.ConnectionID)
	}), nil
}
