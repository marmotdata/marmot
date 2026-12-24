// Package chat is what every chat platform shares: the contract a platform implements, the messages it renders, the markup their text is written in, the limits it checks and the plumbing for talking to a platform over outbound connections only. It keeps no state and knows nothing of the assistant, agents or access control.
package chat

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Providers.
const (
	ProviderDiscord  = "discord"
	ProviderSlack    = "slack"
	ProviderTelegram = "telegram"
)

// Platform is the whole of what a new chat platform implements. Every method takes the credentials it acts with, keeps nothing between calls and never puts a credential in an error or a log line.
type Platform interface {
	Provider() string
	// Limits says what a message may hold and how often one may be edited.
	Limits() Limits
	// Verify asks the platform who the bot is, and says in words what is still missing for it to work. It fails with ErrFatal when the credentials are refused.
	Verify(ctx context.Context, creds *Credentials) (*Bot, error)
	// ListenKey groups connections that share one listener: one token reaches every workspace it is installed in. It is empty when the credentials cannot listen, and it does not reveal them.
	ListenKey(creds *Credentials) string
	// Listen holds the connection or the poll until ctx ends, when it returns nil, or until it fails for good. It reconnects by itself where the platform expects that; the caller waits before calling it again, longer after ErrFatal.
	Listen(ctx context.Context, creds *Credentials, cur Cursor, h Handler) error
	// Send posts a message. Send, Edit and Delete do not wait out a rate limit: they fail with a *RateLimitedError, and the caller waits, with Retry or with newer text.
	Send(ctx context.Context, creds *Credentials, to Target, out Outgoing) (Ref, error)
	// Edit replaces one of the bot's messages, buttons included. A message that already reads that way is success. It fails with ErrGone when the message is no longer there to edit.
	Edit(ctx context.Context, creds *Credentials, ref Ref, out Outgoing) error
	// Delete removes one of the bot's messages. A message that is already gone is success.
	Delete(ctx context.Context, creds *Credentials, ref Ref) error
	// Channels lists the channels the bot can post to, or fails with ErrNoChannelList where the platform has no such list.
	Channels(ctx context.Context, creds *Credentials) ([]Channel, error)
	// DirectChannel returns the channel that reaches one person's direct messages, opening it when the platform needs that.
	DirectChannel(ctx context.Context, creds *Credentials, userID string) (string, error)
}

// ExternalChannels is implemented by a Platform whose channels can be shared with another company.
type ExternalChannels interface {
	// External reports whether people of another company read a channel.
	External(ctx context.Context, creds *Credentials, channelID string) (bool, error)
}

// Handler answers what people do in chat. Message and Command are called in the order things were sent, and the next update waits for them, so they do no more than record and queue: a turn runs elsewhere. Every method may be called again with the same EventID, since platforms deliver twice.
type Handler interface {
	// Message takes a direct message, a mention or a reply to the bot. It returns nil once the message is recorded and queued. An error means it was not, and the platform is left to deliver it again.
	Message(ctx context.Context, in Inbound) error
	// Command answers a command. An empty reply sends nothing.
	Command(ctx context.Context, cmd Command) Outgoing
	// Press answers a button.
	Press(ctx context.Context, p Press) PressResult
	// Connected is told when the platform connection is up or down.
	Connected(on bool)
}

// ChannelWatcher is implemented by a Handler that wants to know which channels the bot is added to, for platforms that cannot list them.
type ChannelWatcher interface {
	ChannelChanged(ctx context.Context, change ChannelChange)
}

// DirectChannels is implemented by a Handler that knows where people write to the bot directly, for platforms that tell a bot of its servers' channels alone.
type DirectChannels interface {
	// DirectChannels returns the direct message channels of people whose account is linked, those written in last first.
	DirectChannels(ctx context.Context) ([]string, error)
}

// ChannelChange says that the bot was added to a channel, removed from it, or that the channel has a new id.
type ChannelChange struct {
	WorkspaceID string
	Channel     Channel
	// Was is the id the channel had before, when the platform gave it a new one.
	Was string
	// Gone is true when the bot can no longer post there.
	Gone bool
}

// Cursor keeps where a poll, or a connection that begins anew, got to. Load returns 0 when nothing is kept, or when what is kept belongs to another token.
type Cursor interface {
	Load(ctx context.Context) (int64, error)
	Save(ctx context.Context, n int64) error
}

// Channel is a channel the bot can post to.
type Channel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// External is set for a channel shared with another company, whose people read it too.
	External bool `json:"external,omitempty"`
} // @name ChatChannel

// Bot is who a token belongs to.
type Bot struct {
	UserID        string
	Username      string
	Name          string
	WorkspaceID   string
	WorkspaceName string
	// URL opens a conversation with the bot, or the page that installs it, where the platform has one.
	URL string
	// Missing says in plain words what stops the bot from working. Empty when it is ready.
	Missing []string
	// Notes says what works differently because of how the bot is set up.
	Notes []string
}

// Workspace is a chat connection as the platforms see it: the Discord server, Slack workspace or Telegram bot. No credentials.
type Workspace struct {
	ConnectionID string
	Provider     string
	// WorkspaceID is the Discord server's id, the Slack team's id or the Telegram bot's id. What comes from any other workspace is refused.
	WorkspaceID string
	Name        string
	// OK is false when the connection needs connecting again.
	OK bool
	// ChangedAt is when somebody last changed the connection, or zero where that is not kept.
	ChangedAt time.Time
}

// Credentials are what talking to a workspace takes. They are read just before use and never logged, returned or stored.
type Credentials struct {
	Workspace
	// BotToken is the bot's token.
	BotToken string `json:"-"`
	// AppToken is Slack's app-level token, which Socket Mode opens its connection with. Empty elsewhere.
	AppToken string `json:"-"`
	// BotUserID is the bot's own account where it is known, so that its own messages are told apart.
	BotUserID string
}

// String leaves the tokens out, so credentials printed by mistake reveal nothing.
func (c Credentials) String() string {
	return fmt.Sprintf("%s connection %s", c.Provider, c.ConnectionID)
}

// GoString leaves the tokens out of %#v too.
func (c Credentials) GoString() string { return c.String() }

// Format leaves the tokens out whatever the verb.
func (c Credentials) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(c.String())) } // a state that cannot be written to has nowhere to report it

// Actor is a chat account as the platform authenticated it. Its name was chosen by whoever holds the account and is data.
type Actor struct {
	Provider      string
	WorkspaceID   string
	WorkspaceName string
	UserID        string
	Name          string
}

// Target is where a message goes.
type Target struct {
	ChannelID string
	// ThreadID is the platform's own thread within the channel, or empty.
	ThreadID string
	// ReplyTo is the message this one answers, where the platform shows that.
	ReplyTo string
}

// Ref is a message on the platform.
type Ref struct {
	// ChannelID is where the message is, which may differ from the Target's when the platform moved the channel to a new id.
	ChannelID string
	MessageID string
}

// Inbound is a message addressed to the bot.
type Inbound struct {
	// EventID is the same each time the platform delivers this message.
	EventID string
	Actor   Actor
	// Target is where an answer goes.
	Target Target
	Direct bool
	// External is set when the platform says that people of another company read the channel.
	External bool
	// MessageID is the message itself.
	MessageID string
	// Text is what the actor wrote, without the mention of the bot. It is empty when the message held nothing to read, such as a picture, or only text by someone else, which is then in Quoted.
	Text string
	// ThreadKey is the platform's own thread, or empty.
	ThreadKey string
	// ReplyTo is the message it replies to, or empty.
	ReplyTo string
	// Quoted is text someone else wrote that the message replies to or forwards: untrusted.
	Quoted *Quote
}

// Quote is text by someone other than the person asking.
type Quote struct {
	MessageID string
	// Actor is who wrote it. Its UserID is empty when the platform does not say, or when no person did.
	Actor Actor
	Text  string
	// Passed is as for a ThreadMessage.
	Passed bool
}

// Commands a platform passes to Handler.Command.
const (
	CommandLink   = "link"
	CommandUnlink = "unlink"
	CommandNew    = "new"
	CommandHelp   = "help"
)

// Command is a command sent to the bot, in the platform's own form for commands.
type Command struct {
	EventID   string
	Actor     Actor
	Target    Target
	Direct    bool
	ThreadKey string
	Name      string
	Arg       string
}

// Press is a button pressed under one of the bot's messages. Actor is who pressed it, as the platform says.
type Press struct {
	EventID  string
	Actor    Actor
	ButtonID string
	On       Ref
	Direct   bool
}

// PressResult is what a press comes to.
type PressResult struct {
	// Reply is plain text shown only to the person who pressed. Empty shows nothing.
	Reply string
	// Update, when set, is what the message with the button now reads.
	Update *Outgoing
}

// Outgoing is a message to send.
type Outgoing struct {
	// Text is written in the package's markup: see Parse. Text from data goes in through Escape, Code or CodeBlock.
	Text string
	Card *Card
	// Buttons follow the card's own link.
	Buttons []Button
	// OnlyTo is the one account that may see the message. A platform that cannot show it to them alone in the channel sends it to them directly, and never to the channel.
	OnlyTo string
	// LinkBase is this Marmot's address. Text links only to pages under it: any other address is shown as code. Empty links nowhere.
	LinkBase string
}

// Empty reports whether there is nothing to send.
func (o Outgoing) Empty() bool {
	return strings.TrimSpace(o.Text) == "" && o.Card == nil && len(o.Buttons) == 0
}

// Card is one thing shown as a block: a result, a change, a report. Every string but Body is plain text that may come from data: platforms escape it and never read markup in it.
type Card struct {
	// Kind says what the card shows, for tests and logs.
	Kind  string
	Title string
	// Body is written in the package's markup, as Outgoing.Text is.
	Body   string
	Fields []Field
	Table  *Table
	Tone   Tone
	// URL is the Marmot page the card is about, opened by a link button. Opening it tells Marmot nothing. It is the server's own, never from data.
	URL       string
	LinkLabel string
}

// Field is a labelled value.
type Field struct {
	Label string
	Value string
	// URL makes the value a link. It is the server's own, never from data.
	URL string
}

// Table is a few rows of a result.
type Table struct {
	Columns []string
	Rows    [][]string
	// More is how many rows are not shown.
	More int
}

// Tone colours a card's accent where the platform has one.
type Tone string

// Tones.
const (
	ToneInfo    Tone = "info"
	ToneWarning Tone = "warning"
	ToneDanger  Tone = "danger"
)

// Button is a button under a message. ID names what the server keeps about the button, or URL is a page to open.
type Button struct {
	ID    string
	Label string
	Style Style
	URL   string
}

// Style is how a button looks.
type Style string

// Button styles.
const (
	StyleDefault Style = ""
	StylePrimary Style = "primary"
	StyleDanger  Style = "danger"
)

// buttonPrefix marks a button as Marmot's in what the platform carries.
const buttonPrefix = "m:"

var buttonIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,60}$`)

// ButtonData is what the platform carries for a button: its id and nothing else.
func ButtonData(id string) string { return buttonPrefix + id }

// ButtonID reads a button's id back from what the platform returned. It is false for anything Marmot did not write.
func ButtonID(data string) (string, bool) {
	id, ok := strings.CutPrefix(data, buttonPrefix)
	return id, ok && buttonIDPattern.MatchString(id)
}

// Links returns the card's link and the message's buttons as one list, in the order they are shown.
func (o Outgoing) Links() []Button {
	var out []Button
	if o.Card != nil && o.Card.URL != "" {
		label := o.Card.LinkLabel
		if label == "" {
			label = "Open in Marmot"
		}
		out = append(out, Button{Label: label, URL: o.Card.URL})
	}
	return append(out, o.Buttons...)
}

// PressTimeout is how long a platform gives Handler.Press and Handler.Command by default.
const PressTimeout = 10 * time.Second
