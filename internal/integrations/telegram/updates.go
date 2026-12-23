package telegram

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

type user struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

func (u user) name() string {
	return chat.Truncate(chat.PlainText(u.FirstName+" "+u.LastName), 100)
}

type room struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

func (r room) id() string   { return strconv.FormatInt(r.ID, 10) }
func (r room) name() string { return chat.Truncate(chat.PlainText(r.Title), 200) }

const private = "private"

type entity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	User   *user  `json:"user"`
}

type origin struct {
	Sender     *user  `json:"sender_user"`
	SenderName string `json:"sender_user_name"`
}

type message struct {
	ID         int64    `json:"message_id"`
	ThreadID   int64    `json:"message_thread_id"`
	InTopic    bool     `json:"is_topic_message"`
	From       *user    `json:"from"`
	SenderChat *room    `json:"sender_chat"`
	ViaBot     *user    `json:"via_bot"`
	Chat       room     `json:"chat"`
	Text       string   `json:"text"`
	Caption    string   `json:"caption"`
	Entities   []entity `json:"entities"`
	// CaptionEntities are the entities of a caption.
	CaptionEntities []entity `json:"caption_entities"`
	ReplyTo         *message `json:"reply_to_message"`
	Quote           *struct {
		Text string `json:"text"`
	} `json:"quote"`
	External *struct {
		Origin origin `json:"origin"`
	} `json:"external_reply"`
	Forward   *origin         `json:"forward_origin"`
	MigrateTo int64           `json:"migrate_to_chat_id"`
	NewTopic  json.RawMessage `json:"forum_topic_created"`
	Photo     json.RawMessage `json:"photo"`
	Document  json.RawMessage `json:"document"`
	Voice     json.RawMessage `json:"voice"`
	Audio     json.RawMessage `json:"audio"`
	Video     json.RawMessage `json:"video"`
	VideoNote json.RawMessage `json:"video_note"`
}

// words is what the message says, with what is marked in it.
func (m *message) words() (string, []entity) {
	if m.Text != "" {
		return m.Text, m.Entities
	}
	return m.Caption, m.CaptionEntities
}

func (m *message) hasMedia() bool {
	for _, r := range []json.RawMessage{m.Photo, m.Document, m.Voice, m.Audio, m.Video, m.VideoNote} {
		if len(r) > 0 {
			return true
		}
	}
	return false
}

func actor(me *botInfo, u user) chat.Actor {
	return chat.Actor{Provider: chat.ProviderTelegram, WorkspaceID: me.id(), WorkspaceName: "@" + me.Username, UserID: strconv.FormatInt(u.ID, 10), Name: u.name()}
}

// author is who wrote something quoted. A bot, a channel or someone who hides their account has no id here, so nothing takes them for a person with a link.
func author(me *botInfo, u *user, as *room, name string) chat.Actor {
	if u == nil || u.IsBot || as != nil {
		if u != nil && name == "" {
			name = u.name()
		}
		return chat.Actor{Provider: chat.ProviderTelegram, WorkspaceID: me.id(), WorkspaceName: "@" + me.Username, Name: chat.Truncate(chat.PlainText(name), 100)}
	}
	return actor(me, *u)
}

// strip removes the mentions of the bot from text and says whether there were any.
func strip(me *botInfo, text string, entities []entity) (string, bool) {
	units := utf16.Encode([]rune(text))
	found := false
	for i := len(entities) - 1; i >= 0; i-- {
		e := entities[i]
		if e.Offset < 0 || e.Length <= 0 || e.Length > len(units) || e.Offset > len(units)-e.Length {
			continue
		}
		at := string(utf16.Decode(units[e.Offset : e.Offset+e.Length]))
		if e.Type == "mention" && strings.EqualFold(at, "@"+me.Username) || e.Type == "text_mention" && e.User != nil && e.User.ID == me.ID {
			found = true
			units = append(append([]uint16{}, units[:e.Offset]...), units[e.Offset+e.Length:]...)
		}
	}
	if !found {
		return strings.TrimSpace(text), false
	}
	out := strings.TrimSpace(strings.ReplaceAll(string(utf16.Decode(units)), "  ", " "))
	return strings.TrimSpace(strings.TrimLeft(out, ",:")), true
}

// read turns a message into what the handler takes, or neither when it is not for the bot. In a group only a command, a mention or a reply to the bot is: a bot that is an admin there receives everything that is written, and the rest is dropped here unread.
func (m *message) read(me *botInfo) (*chat.Inbound, *chat.Command) {
	if m.From == nil || m.From.IsBot || m.SenderChat != nil {
		// Written by a bot, or in the name of a group or channel, so no person can be told from it.
		return nil, nil
	}
	direct := m.Chat.Type == private
	if !direct && m.Chat.Type != "group" && m.Chat.Type != "supergroup" {
		return nil, nil
	}
	raw, entities := m.words()
	raw = strings.ReplaceAll(raw, "\x00", "")
	text, mentioned := strip(me, raw, entities)
	reply := m.ReplyTo
	if reply != nil && len(reply.NewTopic) > 0 {
		// Every message in a topic replies to the topic's own first message.
		reply = nil
	}
	toBot := reply != nil && reply.From != nil && reply.From.ID == me.ID

	in := chat.Inbound{
		EventID: "m" + m.Chat.id() + ":" + strconv.FormatInt(m.ID, 10),
		Actor:   actor(me, *m.From), Direct: direct,
		MessageID: strconv.FormatInt(m.ID, 10), Text: text,
		Target: chat.Target{ChannelID: m.Chat.id()},
	}
	if m.InTopic && m.ThreadID != 0 {
		in.Target.ThreadID = strconv.FormatInt(m.ThreadID, 10)
		in.ThreadKey = in.Target.ThreadID
	}
	if !direct {
		in.Target.ReplyTo = in.MessageID
	}
	if m.Forward != nil || m.ViaBot != nil {
		// The words are someone else's, so they are never taken for a question or a command of the person who passed them on.
		if !direct || text == "" {
			return nil, nil
		}
		in.Text = ""
		in.Quoted = &chat.Quote{MessageID: in.MessageID, Text: text, Actor: author(me, nil, nil, "")}
		if m.Forward != nil && m.ViaBot == nil {
			in.Quoted.Actor = author(me, m.Forward.Sender, nil, m.Forward.SenderName)
		}
		return &in, nil
	}
	if reply != nil {
		in.ReplyTo = strconv.FormatInt(reply.ID, 10)
	}
	in.Quoted = m.quoted(me, reply, toBot)

	if name, arg, mine, ok := m.command(me, raw, entities, direct || toBot); ok {
		if !mine {
			return nil, nil
		}
		if name == "ask" {
			in.Text = arg
			if arg == "" && in.Quoted == nil {
				name = chat.CommandHelp
			} else {
				return &in, nil
			}
		}
		return nil, &chat.Command{EventID: in.EventID, Actor: in.Actor, Target: in.Target, Direct: direct, ThreadKey: in.ThreadKey, Name: name, Arg: arg}
	}
	if !direct && !mentioned && !toBot {
		return nil, nil
	}
	if text == "" && in.Quoted == nil && !m.hasMedia() && !mentioned {
		// A notice about the chat itself, such as a pinned message.
		return nil, nil
	}
	return &in, nil
}

// quoted is what the message replies to, when someone other than the bot wrote it.
func (m *message) quoted(me *botInfo, reply *message, toBot bool) *chat.Quote {
	part := ""
	if m.Quote != nil {
		part = strings.TrimSpace(m.Quote.Text)
	}
	switch {
	case toBot:
		return nil
	case reply != nil:
		text := part
		if text == "" {
			text, _ = reply.words()
		}
		if strings.TrimSpace(text) == "" {
			return nil
		}
		who := author(me, reply.From, reply.SenderChat, "")
		if reply.ViaBot != nil {
			// The bot wrote it, also when it was forwarded since
			who = author(me, nil, nil, "")
		} else if reply.Forward != nil {
			who = author(me, reply.Forward.Sender, nil, reply.Forward.SenderName)
		}
		return &chat.Quote{MessageID: strconv.FormatInt(reply.ID, 10), Actor: who, Text: strings.ReplaceAll(text, "\x00", "")}
	case m.External != nil && part != "":
		// Telegram does not say here whether an inline bot wrote it
		return &chat.Quote{Actor: author(me, m.External.Origin.Sender, nil, m.External.Origin.SenderName), Text: strings.ReplaceAll(part, "\x00", ""), Passed: true}
	}
	return nil
}

// command reads a command at the start of the message. ok is false when there is none, and mine is false when it is for another bot, or may be: a command in a group that names no bot is taken only when it is one of Marmot's own names or a reply to the bot.
func (m *message) command(me *botInfo, raw string, entities []entity, near bool) (name, arg string, mine, ok bool) {
	if len(entities) == 0 || entities[0].Type != "bot_command" || entities[0].Offset != 0 || entities[0].Length < 2 || entities[0].Length > len(raw) {
		return "", "", false, false
	}
	// A command is ASCII, so its length in UTF-16 units is its length in bytes.
	word := raw[1:entities[0].Length]
	rest := make([]entity, 0, len(entities))
	for _, e := range entities[1:] {
		e.Offset -= entities[0].Length
		rest = append(rest, e)
	}
	arg, _ = strip(me, raw[entities[0].Length:], rest)
	word, bot, named := strings.Cut(strings.ToLower(word), "@")
	if named && !strings.EqualFold(bot, me.Username) {
		return "", "", false, true
	}
	if !named && !near && word != "ask" && word != "marmot" {
		return "", "", false, true
	}
	direct := m.Chat.Type == private
	if word == "marmot" {
		// The form the other platforms use.
		sub, more, _ := strings.Cut(arg, " ")
		switch s := strings.ToLower(sub); s {
		case chat.CommandLink, chat.CommandUnlink, chat.CommandNew, chat.CommandHelp:
			word, arg = s, strings.TrimSpace(more)
		default:
			word = "ask"
		}
	}
	switch word {
	case "ask":
		return word, arg, true, true
	case "start":
		// The link that opens the bot carries the code in this command.
		if direct && arg != "" {
			return chat.CommandLink, chat.Truncate(arg, 64), true, true
		}
		return chat.CommandHelp, "", true, true
	case chat.CommandLink:
		return word, chat.Truncate(arg, 64), true, true
	case chat.CommandNew, chat.CommandUnlink:
		return word, chat.Truncate(arg, 64), true, true
	}
	return chat.CommandHelp, "", true, true
}

// callback is a button that was pressed.
type callback struct {
	ID      string   `json:"id"`
	From    user     `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

// read is false when the press is not on a button of Marmot's. The presser is whom Telegram says, and the message is only where it was pressed: what the button means is kept on the server.
func (cb *callback) read(me *botInfo) (*chat.Press, bool) {
	id, ok := chat.ButtonID(cb.Data)
	if !ok || cb.From.ID == 0 || cb.From.IsBot || cb.Message == nil {
		return nil, false
	}
	return &chat.Press{
		EventID: "p" + cb.ID, Actor: actor(me, cb.From), ButtonID: id,
		On: chat.Ref{ChannelID: cb.Message.Chat.id(), MessageID: strconv.FormatInt(cb.Message.ID, 10)}, Direct: cb.Message.Chat.Type == private,
	}, true
}

// memberChanged is the bot being added to a chat or removed from it.
type memberChanged struct {
	Chat room `json:"chat"`
	New  struct {
		Status   string `json:"status"`
		IsMember bool   `json:"is_member"`
	} `json:"new_chat_member"`
}

func (m *memberChanged) change(me *botInfo) (chat.ChannelChange, bool) {
	if m.Chat.Type == private {
		return chat.ChannelChange{}, false
	}
	ch := chat.ChannelChange{WorkspaceID: me.id(), Channel: chat.Channel{ID: m.Chat.id(), Name: m.Chat.name()}}
	switch m.New.Status {
	case "left", "kicked":
		ch.Gone = true
	case "restricted":
		ch.Gone = !m.New.IsMember
	case "member":
		// Only an admin may post in a channel.
		ch.Gone = m.Chat.Type == "channel"
	}
	return ch, true
}
