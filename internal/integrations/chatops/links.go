package chatops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// linkCodeTTL is how long a link code can be sent: long enough to switch apps, short enough that a code seen over a shoulder is soon useless.
	linkCodeTTL = 10 * time.Minute
	// codeAlphabet leaves out letters and digits people confuse.
	codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	codeLength   = 8
	// maxWrongCodes locks a chat account out of linking for lockoutFor.
	maxWrongCodes = 5
	lockoutFor    = 10 * time.Minute
	// tellFor bounds saying that an account was linked.
	tellFor = 20 * time.Second
)

// reservedUsernames are users nobody signs in to as themselves, so no chat account can be theirs.
var reservedUsernames = []string{"anonymous", "operator", "scheduler", "system"}

func newCode() (string, error) {
	b := make([]byte, codeLength)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("making a link code: %w", err)
	}
	for i, v := range b {
		// 256 is a multiple of the alphabet's 32 letters, so none is likelier than another
		b[i] = codeAlphabet[int(v)%len(codeAlphabet)]
	}
	return string(b), nil
}

// normaliseCode accepts what people type: any case, spaces or a dash.
func normaliseCode(code string) (string, bool) {
	code = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code)))
	if len(code) != codeLength || strings.ContainsFunc(code, func(r rune) bool { return !strings.ContainsRune(codeAlphabet, r) }) {
		return "", false
	}
	return code, true
}

// usable returns what u may do, or ErrNotLinked when u may not use chat: not active, one of Marmot's own, or without permission to link.
func (s *Service) usable(ctx context.Context, u *user.User) (auth.Principal, error) {
	if u == nil || !u.Active || slices.Contains(reservedUsernames, u.Username) {
		return nil, ErrNotLinked
	}
	p, err := s.access.Principal(ctx, u)
	if err != nil {
		return nil, fmt.Errorf("reading what a user may do: %w", err)
	}
	if p == nil || !p.HasPermission("chat", "link") {
		return nil, ErrNotLinked
	}
	return p, nil
}

// CreateLinkCode makes a code the user sends from their chat account to link it. Only its hash is kept, it works once, and a new one replaces the last. The caller makes sure it is the user's own session that asks.
func (s *Service) CreateLinkCode(ctx context.Context, userID, provider string) (*LinkCode, error) {
	if !s.Enabled() {
		return nil, ErrDisabled
	}
	if _, ok := s.platforms[provider]; !ok {
		return nil, s.platforms.unknown()
	}
	u, err := s.users.Get(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("reading user: %w", err)
	}
	if _, err := s.usable(ctx, u); err != nil {
		return nil, err
	}
	code, err := newCode()
	if err != nil {
		return nil, err
	}
	now := s.now()
	expires := now.Add(linkCodeTTL)
	if err := s.store.saveCode(ctx, userID, provider, code, expires, now); err != nil {
		return nil, err
	}
	shown := code[:4] + "-" + code[4:]
	out := &LinkCode{Provider: provider, Code: shown, Command: "/marmot link " + shown, ExpiresAt: expires.UTC()}
	if provider == chat.ProviderTelegram {
		out.Command = "/start " + shown
		if out.URLs, err = s.startURLs(ctx, shown); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Links returns the chat accounts linked to a user.
func (s *Service) Links(ctx context.Context, userID string) ([]*Link, error) {
	return s.store.links(ctx, userID)
}

// DeleteLink removes one of a user's own links.
func (s *Service) DeleteLink(ctx context.Context, userID, id string) error {
	return s.store.deleteLink(ctx, userID, id)
}

// LinkedUsers returns who linked an account in a connection's workspace, for an administrator.
func (s *Service) LinkedUsers(ctx context.Context, connectionID string) ([]LinkedUser, error) {
	for _, provider := range s.platforms.providers() {
		ws, err := s.conns.ChatWorkspaces(ctx, provider)
		if err != nil {
			return nil, fmt.Errorf("listing %s connections: %w", provider, err)
		}
		for _, w := range ws {
			if w.ConnectionID == connectionID {
				return s.store.linkedUsers(ctx, provider, w.WorkspaceID)
			}
		}
	}
	return nil, ErrNotFound
}

// DeleteLinkAsAdmin removes anyone's link, recorded with who did it.
func (s *Service) DeleteLinkAsAdmin(ctx context.Context, by Editor, id string) error {
	return s.store.deleteAnyLink(ctx, by.UserID, id)
}

// LinkedUser returns the user a chat account is linked to and what they may do, read now, so that a link stops working with its user. It returns ErrNotLinked when there is nobody the account may act for.
func (s *Service) LinkedUser(ctx context.Context, actor chat.Actor) (*user.User, auth.Principal, error) {
	if actor.WorkspaceID == "" {
		return nil, nil, ErrLinkedApart
	}
	l, err := s.store.linkFor(ctx, actor.Provider, actor.WorkspaceID, actor.UserID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, ErrNotLinked
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading a chat link: %w", err)
	}
	u, err := s.users.Get(ctx, l.UserID)
	if errors.Is(err, user.ErrUserNotFound) {
		return nil, nil, ErrNotLinked
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading user: %w", err)
	}
	p, err := s.usable(ctx, u)
	if errors.Is(err, ErrNotLinked) {
		return nil, nil, ErrMayNotChat
	}
	if err != nil {
		return nil, nil, err
	}
	return u, p, nil
}

const (
	replyNotConnected = "This workspace is not connected to Marmot. Ask a Marmot administrator to connect it."
	replyTooFast      = "You are doing that quickly. Wait a minute and try again."
	replyTryLater     = "Something went wrong. Try again in a minute."
)

// LinkCommands are what links a chat account, with a code after it, and what unlinks it.
func LinkCommands(provider string) (link, unlink string) {
	if provider == chat.ProviderTelegram {
		return "/start", "/unlink"
	}
	return "/marmot link", "/marmot unlink"
}

// LinkPath is the page that makes a link code for whoever is signed in there. It names no chat account: an address that did would let whoever sends it to a colleague act as them.
func LinkPath(provider string) string { return "/account/chat?link=" + url.QueryEscape(provider) }

// HowToLink tells someone how to link their account, with a button to page, the address of LinkPath, when it is known.
func HowToLink(provider, page string) chat.Outgoing {
	command, _ := LinkCommands(provider)
	if page == "" {
		return chat.Outgoing{Text: "Link your account so that Marmot knows who you are: get a code in Marmot under Account, Chat accounts, then send it here with " + chat.CodeSpan(command) + "."}
	}
	return chat.Outgoing{
		Text:    "Link your account so that Marmot knows who you are: get a code, then send it here with " + chat.CodeSpan(command) + ".",
		Buttons: []chat.Button{{Label: "Get a code", URL: page}},
	}
}

func (s *Service) howToLink(ctx context.Context, connectionID, provider string) chat.Outgoing {
	out := HowToLink(provider, s.URL(ctx, connectionID, LinkPath(provider)))
	out.LinkBase = s.URL(ctx, connectionID, "")
	return out
}

// buttonLink is the kind of a button that links the account it was shown to.
const buttonLink = "link"

// link redeems a code sent from a chat account, for every workspace where it is the same account, and answers in the markup of package chat, for whoever sent it. Every try is counted before the code is looked at, so that many at once cannot get past the limit.
func (s *Service) link(ctx context.Context, connectionID string, accounts []account, code string) chat.Outgoing {
	say := func(text string) chat.Outgoing { return chat.Outgoing{Text: text} }
	actor := accounts[0].actor
	if strings.TrimSpace(code) == "" {
		return s.howToLink(ctx, connectionID, actor.Provider)
	}
	now := s.now()
	allowed, err := s.store.countAttempt(ctx, actor, now)
	if err != nil {
		log.Error().Err(err).Str("provider", actor.Provider).Msg("Counting a chat link code failed")
		return say(replyTryLater)
	}
	if !allowed {
		return say("Too many codes tried. Wait ten minutes, then make a new code in Marmot.")
	}
	norm, ok := normaliseCode(code)
	if !ok {
		out := s.howToLink(ctx, connectionID, actor.Provider)
		out.Text = "That is not a Marmot link code. " + out.Text
		return out
	}
	hash := s.store.hashCode(norm)
	if actor.Provider != chat.ProviderTelegram {
		return say(s.redeem(ctx, accounts, hash))
	}
	// Telegram sends the code of an address somebody opened as if they had typed it, so they are asked whose account it is
	question, err := s.askToLink(ctx, connectionID, accounts, hash, now)
	if err != nil {
		return say(linkProblem(actor.Provider, err))
	}
	if question == nil {
		return say(s.redeem(ctx, accounts, hash))
	}
	return *question
}

// askToLink asks before an account is linked to somebody for the first time. It returns nil when the account is theirs already.
func (s *Service) askToLink(ctx context.Context, connectionID string, accounts []account, hash []byte, now time.Time) (*chat.Outgoing, error) {
	userID, expires, err := s.store.codeUser(ctx, accounts[0].actor.Provider, hash, now)
	if err != nil {
		return nil, err
	}
	linked, err := s.store.linkedUserIDs(ctx, accounts)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(linked, func(id string) bool { return id != userID }) {
		return nil, errLinkedElsewhere
	}
	if len(linked) > 0 {
		return nil, nil
	}
	u, err := s.users.Get(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("reading user: %w", err)
	}
	id, err := s.store.newButton(ctx, connectionID, buttonLink, hex.EncodeToString(hash)+" "+accounts[0].actor.UserID, expires)
	if err != nil {
		return nil, err
	}
	return &chat.Outgoing{
		Text:    "Link to Marmot user " + chat.Escape(u.Username) + "? What you ask here is then asked as them. If you did not make this link in Marmot yourself, leave it.",
		Buttons: []chat.Button{{ID: id, Label: "Link", Style: chat.StylePrimary}},
	}, nil
}

// pressLink links the account a question was shown to.
func (s *Service) pressLink(ctx context.Context, accounts []account, ref string) chat.PressResult {
	code, who, _ := strings.Cut(ref, " ")
	hash, err := hex.DecodeString(code)
	if err != nil || who != accounts[0].actor.UserID {
		return chat.PressResult{Reply: "Only the person this was shown to can press that."}
	}
	return chat.PressResult{Update: &chat.Outgoing{Text: s.redeem(ctx, accounts, hash)}}
}

func linkProblem(provider string, err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return "That code is wrong or has expired. Make a new one in Marmot."
	case errors.Is(err, errLinkedElsewhere):
		_, command := LinkCommands(provider)
		return "This account is linked to another Marmot user. Unlink it first with " + chat.CodeSpan(command) + ", then send the code again."
	}
	log.Error().Err(err).Str("provider", provider).Msg("Linking a chat account failed")
	return replyTryLater
}

// redeem uses a code and says what came of it.
func (s *Service) redeem(ctx context.Context, accounts []account, hash []byte) string {
	provider := accounts[0].actor.Provider
	l, replaced, err := s.store.redeem(ctx, accounts, hash, s.now())
	if err != nil {
		return linkProblem(provider, err)
	}
	log.Info().Str("provider", provider).Str("user_id", l.UserID).Msg("Chat account linked")
	s.telling.Go(func() {
		defer fault.Caught(fault.About{"user_id": l.UserID}, "Telling someone that a chat account was linked to them failed")
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tellFor)
		defer cancel()
		s.tellLinked(ctx, l, replaced)
	})
	u, err := s.users.Get(ctx, l.UserID)
	if err != nil || u == nil {
		return "Linked to your Marmot user."
	}
	return "Linked to Marmot user " + chat.Escape(u.Username) + "."
}

// tellLinked tells a person in Marmot which account was linked to them, and each account that was replaced that it no longer is, so that nobody is linked or unlinked without hearing of it.
func (s *Service) tellLinked(ctx context.Context, l *Link, replaced []account) {
	where := strings.ToUpper(l.Provider[:1]) + l.Provider[1:]
	if s.notify != nil {
		who := l.ExternalName
		if who == "" {
			who = l.ExternalUserID
		}
		message := "The " + where + " account " + who + " can now ask Marmot and act in it as you."
		if l.WorkspaceName != "" {
			message = "The " + where + " account " + who + " in " + l.WorkspaceName + " can now ask Marmot and act in it as you."
		}
		message += " If this was not you, unlink it under Account, Chat accounts and change your password."
		if err := s.notify(ctx, l.UserID, "A "+where+" account was linked to you", message); err != nil {
			log.Warn().Err(err).Str("user_id", l.UserID).Msg("Telling someone that a chat account was linked to them failed")
		}
	}
	told := map[string]bool{}
	for _, a := range replaced {
		if told[a.actor.UserID] {
			continue
		}
		told[a.actor.UserID] = true
		if err := s.sayDirectly(ctx, a, "This account is no longer linked to Marmot, because another account was linked in its place. If this was not you, change your Marmot password."); err != nil {
			log.Warn().Err(err).Str("connection_id", a.connectionID).Msg("Telling a chat account that it is no longer linked failed")
		}
	}
}

func (s *Service) sayDirectly(ctx context.Context, a account, text string) error {
	creds, p, err := s.Credentials(ctx, a.connectionID)
	if err != nil {
		return err
	}
	channel, err := p.DirectChannel(ctx, creds, a.actor.UserID)
	if err == nil {
		_, err = p.Send(ctx, creds, chat.Target{ChannelID: channel}, chat.Outgoing{Text: text})
	}
	return Clean(creds, err)
}

func (s *Service) unlink(ctx context.Context, accounts []account) string {
	removed, err := s.store.deleteLinksOf(ctx, accounts)
	if err != nil {
		log.Error().Err(err).Str("provider", accounts[0].actor.Provider).Msg("Unlinking a chat account failed")
		return replyTryLater
	}
	if !removed {
		return "This account is not linked to Marmot."
	}
	return "This account is no longer linked to Marmot."
}

// startURLs are the addresses that open each Telegram bot with the code filled in.
func (s *Service) startURLs(ctx context.Context, code string) ([]LinkURL, error) {
	src, ok := s.conns.(interface {
		List(ctx context.Context) ([]Connection, error)
	})
	if !ok {
		return nil, nil
	}
	all, err := src.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []LinkURL
	for _, c := range all {
		if c.Provider == chat.ProviderTelegram && c.BotURL != "" && c.Enabled && !c.GoneFromConfig {
			out = append(out, LinkURL{Name: c.Name, URL: c.BotURL + "?start=" + url.QueryEscape(code)})
		}
	}
	return out, nil
}
