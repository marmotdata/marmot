package discord

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Permissions, as bits.
const (
	permAdministrator = 1 << 3
	permView          = 1 << 10
	permSend          = 1 << 11
	permEmbed         = 1 << 14
	permHistory       = 1 << 16
	permThreads       = 1 << 38
)

// needed is every permission the bot asks for, by the name Discord's settings show, each with what it is for.
var needed = []struct {
	bit  uint64
	name string
}{
	{permView, "View Channels"},               // hear a mention, and see where to post
	{permSend, "Send Messages"},               // answer
	{permThreads, "Send Messages in Threads"}, // answer in a thread, which the one above does not cover
	{permEmbed, "Embed Links"},                // show a card
	{permHistory, "Read Message History"},     // answer as a reply, and find what was asked during a restart
}

func invite(appID string) string {
	var bits uint64
	for _, p := range needed {
		bits |= p.bit
	}
	q := url.Values{"client_id": {appID}, "scope": {"bot applications.commands"}, "permissions": {strconv.FormatUint(bits, 10)}}
	return "https://discord.com/oauth2/authorize?" + q.Encode()
}

type user struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
	Bot        bool   `json:"bot"`
	System     bool   `json:"system"`
}

func (u user) name() string { return cmp.Or(u.GlobalName, u.Username) }

type guild struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Permissions string `json:"permissions"`
}

// Verify implements chat.Platform. The server is the one the credentials name, or the only one the bot is in.
func (c *Client) Verify(ctx context.Context, creds *chat.Credentials) (*chat.Bot, error) {
	var app struct {
		ID            string `json:"id"`
		Public        bool   `json:"bot_public"`
		CodeGrant     bool   `json:"bot_require_code_grant"`
		InteractionTo string `json:"interactions_endpoint_url"`
	}
	if err := c.call(ctx, http.MethodGet, "/applications/@me", creds.BotToken, nil, &app); err != nil {
		return nil, err
	}
	var me user
	if err := c.call(ctx, http.MethodGet, "/users/@me", creds.BotToken, nil, &me); err != nil {
		return nil, err
	}
	var guilds []guild
	if err := c.call(ctx, http.MethodGet, "/users/@me/guilds", creds.BotToken, nil, &guilds); err != nil {
		return nil, err
	}
	bot := &chat.Bot{UserID: me.ID, Username: me.Username, Name: me.name(), URL: invite(app.ID)}
	if app.CodeGrant {
		bot.Missing = append(bot.Missing, "Turn off Requires OAuth2 Code Grant on the application's Bot page. The bot cannot be added to a server while it is on.")
	}
	if app.InteractionTo != "" {
		bot.Missing = append(bot.Missing, "Clear the Interactions Endpoint URL on the application's General Information page. While it is set, commands and buttons go there and not to Marmot.")
	}
	at := slices.IndexFunc(guilds, func(g guild) bool { return g.ID == creds.WorkspaceID })
	if creds.WorkspaceID == "" && len(guilds) == 1 {
		at = 0
	}
	switch {
	case at >= 0:
		g := guilds[at]
		bot.WorkspaceID, bot.WorkspaceName = g.ID, g.Name
		have, err := strconv.ParseUint(g.Permissions, 10, 64)
		if err != nil {
			return nil, errors.New("discord did not say what the bot may do in the server")
		}
		var lacks []string
		for _, p := range needed {
			if have&(p.bit|permAdministrator) == 0 {
				lacks = append(lacks, p.name)
			}
		}
		if len(lacks) > 0 {
			bot.Missing = append(bot.Missing, fmt.Sprintf("Give the bot's role in %s these permissions: %s.", chat.PlainText(g.Name), strings.Join(lacks, ", ")))
		}
	case creds.WorkspaceID != "":
		bot.Missing = append(bot.Missing, "The bot is no longer in this server. Add it again with the invite link.")
	case len(guilds) == 0:
		bot.Missing = append(bot.Missing, "Add the bot to your server with the invite link.")
	default:
		bot.Missing = append(bot.Missing, fmt.Sprintf("The bot is in %d servers. Remove it from all but the one to connect, or make a bot for this Marmot alone.", len(guilds)))
	}
	if app.Public {
		bot.Notes = append(bot.Notes, "Anyone who has the invite link can add this bot to their own server. To stop that, turn off Public Bot on the application's Bot page.")
	}
	bot.Notes = append(bot.Notes, "In a server the bot reads only messages that mention it. A reply to the bot with the mention switched off reaches it empty.")
	return bot, nil
}

// Channel types.
const (
	channelText         = 0
	channelAnnouncement = 5
	threadAnnouncement  = 10
	threadPublic        = 11
	threadPrivate       = 12
)

type overwrite struct {
	ID    string `json:"id"`
	Type  int    `json:"type"` // 0 is a role, 1 a member
	Allow string `json:"allow"`
	Deny  string `json:"deny"`
}

type channel struct {
	ID         string      `json:"id"`
	GuildID    string      `json:"guild_id"`
	Name       string      `json:"name"`
	Type       int         `json:"type"`
	ParentID   string      `json:"parent_id"`
	LastID     string      `json:"last_message_id"`
	Overwrites []overwrite `json:"permission_overwrites"`
}

func (ch channel) postable() bool { return ch.Type == channelText || ch.Type == channelAnnouncement }

func isThread(kind int) bool {
	return kind == threadAnnouncement || kind == threadPublic || kind == threadPrivate
}

type role struct {
	ID          string `json:"id"`
	Permissions string `json:"permissions"`
	Tags        struct {
		BotID string `json:"bot_id"`
	} `json:"tags"`
}

// Channels implements chat.Platform: the text channels the bot can see and post to. Discord lists every channel, those the bot cannot open included, so what the bot may do is worked out here as Discord's documentation says.
func (c *Client) Channels(ctx context.Context, creds *chat.Credentials) ([]chat.Channel, error) {
	if !snowflakePattern.MatchString(creds.WorkspaceID) {
		return nil, errors.New("the connection has no Discord server")
	}
	botID := creds.BotUserID
	if botID == "" {
		var me user
		if err := c.call(ctx, http.MethodGet, "/users/@me", creds.BotToken, nil, &me); err != nil {
			return nil, err
		}
		botID = me.ID
	}
	if !snowflakePattern.MatchString(botID) {
		return nil, errors.New("discord did not say who the bot is")
	}
	base := "/guilds/" + creds.WorkspaceID
	var list []channel
	var roles []role
	var member struct {
		Roles []string `json:"roles"`
	}
	for path, into := range map[string]any{base + "/channels": &list, base + "/roles": &roles, base + "/members/" + botID: &member} {
		if err := c.call(ctx, http.MethodGet, path, creds.BotToken, nil, into); err != nil {
			return nil, err
		}
	}
	mine := map[string]bool{creds.WorkspaceID: true} // everyone's role has the server's id
	for _, r := range member.Roles {
		mine[r] = true
	}
	var granted uint64
	for _, r := range roles {
		if mine[r.ID] {
			granted |= bits(r.Permissions)
		}
	}
	out := []chat.Channel{}
	for _, ch := range list {
		if ch.postable() && within(granted, ch, creds.WorkspaceID, botID, mine)&(permView|permSend) == permView|permSend {
			out = append(out, chat.Channel{ID: ch.ID, Name: ch.Name})
		}
	}
	slices.SortFunc(out, func(a, b chat.Channel) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return out, nil
}

// bits reads a set of permissions. One that does not read grants nothing.
func bits(s string) uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// within is what the bot may do in one channel: everyone's exceptions there first, then its roles' together, then its own.
func within(granted uint64, ch channel, guildID, botID string, mine map[string]bool) uint64 {
	if granted&permAdministrator != 0 {
		return ^uint64(0)
	}
	var allow, deny, ownAllow, ownDeny uint64
	for _, o := range ch.Overwrites {
		switch {
		case o.Type == 0 && o.ID == guildID:
			granted = granted&^bits(o.Deny) | bits(o.Allow)
		case o.Type == 0 && mine[o.ID]:
			allow |= bits(o.Allow)
			deny |= bits(o.Deny)
		case o.Type == 1 && o.ID == botID:
			ownAllow, ownDeny = bits(o.Allow), bits(o.Deny)
		}
	}
	granted = granted&^deny | allow
	return granted&^ownDeny | ownAllow
}
