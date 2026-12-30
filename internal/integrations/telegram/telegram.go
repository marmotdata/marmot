// Package telegram is Marmot's Telegram bot. It asks Telegram for updates by long polling and sends messages over the same web API, so it opens connections and never takes one. See package chat for what a platform does.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	defaultAPI = "https://api.telegram.org"
	// pollTimeout is how long Telegram holds a poll open when there is nothing to tell.
	pollTimeout = 50 * time.Second
	// pollGrace is how much longer a poll may take before the connection counts as dead.
	pollGrace = 20 * time.Second
	// editInterval and groupEditInterval keep under what Telegram asks of bots: about one message a second in one chat and 20 a minute in a group. It gives no figure for edits, so they are held to the same.
	editInterval      = 1100 * time.Millisecond
	groupEditInterval = 3100 * time.Millisecond
	// maxText is the most characters of a message, after its markup is read. Telegram counts positions in UTF-16 units, so text is measured in those, which is never less.
	maxText = 4096
	// maxCallback is the most bytes a button carries.
	maxCallback = 64
	// maxNotice is the most characters shown in answer to a press.
	maxNotice = 200
	// maxButtons, maxLabel and maxURL have no documented limit. They are what still reads well on a phone.
	maxButtons = 8
	maxLabel   = 64
	maxURL     = 2048
)

// Client talks to Telegram. The zero value is not usable; use New.
type Client struct {
	// API is Telegram's address. Tests point it at a fake.
	API string
	// HTTP makes every request. Its timeout is left to each request, since a poll is held open.
	HTTP *http.Client
	// poll is how long a poll is held open, grace how much longer it may take, and pause the unit of every wait after a failure.
	poll, grace, pause time.Duration
}

var _ chat.Platform = (*Client)(nil)

// New returns a client for api.telegram.org.
func New() *Client {
	return &Client{API: defaultAPI, HTTP: chat.HTTPClient(0), poll: pollTimeout, grace: pollGrace, pause: time.Second}
}

// Provider implements chat.Platform.
func (c *Client) Provider() string { return chat.ProviderTelegram }

// Limits implements chat.Platform.
func (c *Client) Limits() chat.Limits {
	return chat.Limits{
		Text: maxText, Size: textSize,
		Buttons: maxButtons, ButtonLabel: maxLabel, ButtonBytes: maxCallback, URL: maxURL,
		EditInterval: editInterval, GroupEditInterval: groupEditInterval,
		Check: check,
	}
}

// ListenKey implements chat.Platform. Telegram allows one poll per token.
func (c *Client) ListenKey(creds *chat.Credentials) string {
	if creds.BotToken == "" {
		return ""
	}
	return chat.TokenKey(chat.ProviderTelegram, creds.BotToken)
}

// tokenPattern is the form of a bot token. The token is part of every address, so anything else is refused before an address is made of it.
var tokenPattern = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{10,128}$`)

// requestTimeout bounds every request but a poll.
const requestTimeout = 20 * time.Second

// answer is the form of everything Telegram answers.
type answer struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int64 `json:"retry_after"`
		MigrateTo  int64 `json:"migrate_to_chat_id"`
	} `json:"parameters"`
}

// movedError means a group became a supergroup, which has a new id.
type movedError struct{ to string }

func (e *movedError) Error() string { return "the group has a new id" }

// call makes one request. No error it returns holds the token, which is part of the address: chat.Do names no address, and the token is taken out of Telegram's own words in case they repeat it.
func (c *Client) call(ctx context.Context, creds *chat.Credentials, method string, in, out any) error {
	if !tokenPattern.MatchString(creds.BotToken) {
		return fmt.Errorf("%w: this does not look like a Telegram bot token", chat.ErrFatal)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return errors.New("encoding the request failed")
	}
	req, err := http.NewRequest(http.MethodPost, c.API+"/bot"+creds.BotToken+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("the address of the Telegram API is not valid")
	}
	req.Header.Set("Content-Type", "application/json")
	status, resp, err := chat.Do(ctx, c.HTTP, req)
	_, limited := chat.RateLimited(err)
	if err != nil && !limited {
		return err
	}
	var a answer
	if json.Unmarshal(resp, &a) != nil {
		// Something between here and Telegram answered, such as a proxy.
		if limited {
			return err
		}
		return fmt.Errorf("%w: %w", chat.ErrUnreachable, &chat.APIError{Provider: "Telegram", Status: status, Code: "not an answer from Telegram"})
	}
	if limited || a.Parameters.RetryAfter > 0 {
		return &chat.RateLimitedError{After: chat.RetryAfter(strconv.FormatInt(a.Parameters.RetryAfter, 10))}
	}
	if a.OK && status < 300 {
		if out == nil {
			return nil
		}
		if json.Unmarshal(a.Result, out) != nil {
			return errors.New("Telegram's answer does not read as expected") //nolint:staticcheck // ST1005: a name
		}
		return nil
	}
	if a.Parameters.MigrateTo != 0 {
		return &movedError{to: strconv.FormatInt(a.Parameters.MigrateTo, 10)}
	}
	return refusal(status, chat.Truncate(chat.PlainText(strings.ReplaceAll(a.Description, creds.BotToken, "[token]")), 200))
}

// gone are the words with which Telegram says that there is nothing there any more. It has no codes for them.
var gone = []string{"message to edit not found", "message can't be edited", "message to delete not found", "message_id_invalid", "chat not found", "message thread not found", "topic_deleted", "topic_closed", "group chat was upgraded", "peer_id_invalid"}

func refusal(status int, words string) error {
	e := &chat.APIError{Provider: "Telegram", Status: status, Code: words}
	low := strings.ToLower(words)
	switch {
	case status == http.StatusNotFound:
		// Telegram knows every method used here, so it is the token that it does not know.
		return fmt.Errorf("%w: %w", chat.ErrFatal, e)
	case status == http.StatusForbidden:
		return fmt.Errorf("%w: %w", chat.ErrGone, e)
	case status == http.StatusBadRequest:
		for _, g := range gone {
			if strings.Contains(low, g) {
				return fmt.Errorf("%w: %w", chat.ErrGone, e)
			}
		}
	}
	return e
}

func refusedWith(err error, status int, words string) bool {
	var e *chat.APIError
	return errors.As(err, &e) && e.Status == status && strings.Contains(strings.ToLower(e.Code), words)
}

// short is call for everything but a poll.
func (c *Client) short(ctx context.Context, creds *chat.Credentials, method string, in, out any) error {
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	err := c.call(rctx, creds, method, in, out)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return chat.ErrUnreachable
	}
	return err
}

// botInfo is the part of getMe that is used.
type botInfo struct {
	ID            int64  `json:"id"`
	FirstName     string `json:"first_name"`
	Username      string `json:"username"`
	CanJoinGroups bool   `json:"can_join_groups"`
	ReadsAll      bool   `json:"can_read_all_group_messages"`
}

func (b botInfo) id() string { return strconv.FormatInt(b.ID, 10) }

// me asks who the bot is, and refuses a token of another bot than the connection was made for: links and channels belong to that one.
func (c *Client) me(ctx context.Context, creds *chat.Credentials) (*botInfo, error) {
	var b botInfo
	if err := c.short(ctx, creds, "getMe", struct{}{}, &b); err != nil {
		return nil, err
	}
	if b.ID == 0 || b.Username == "" {
		return nil, errors.New("Telegram did not say who the bot is") //nolint:staticcheck // ST1005: a name
	}
	if creds.WorkspaceID != "" && creds.WorkspaceID != b.id() {
		return nil, fmt.Errorf("%w: the token belongs to another bot", chat.ErrFatal)
	}
	return &b, nil
}

const webhookSet = "Something else receives this bot's messages through a webhook, so Marmot cannot. Remove the webhook, or make a new bot for Marmot."

// Verify implements chat.Platform. A Telegram bot belongs to no workspace, so it counts as its own.
func (c *Client) Verify(ctx context.Context, creds *chat.Credentials) (*chat.Bot, error) {
	b, err := c.me(ctx, creds)
	if err != nil {
		return nil, err
	}
	var hook struct {
		URL string `json:"url"`
	}
	if err := c.short(ctx, creds, "getWebhookInfo", struct{}{}, &hook); err != nil {
		return nil, err
	}
	out := &chat.Bot{UserID: b.id(), Username: b.Username, Name: b.FirstName, WorkspaceID: b.id(), WorkspaceName: "@" + b.Username, URL: "https://t.me/" + b.Username}
	if hook.URL != "" {
		out.Missing = append(out.Missing, webhookSet)
	}
	if !b.CanJoinGroups {
		out.Notes = append(out.Notes, "The bot cannot be added to groups. BotFather can allow it.")
	}
	if !b.ReadsAll {
		out.Notes = append(out.Notes, "In a group the bot hears commands, such as /ask, and replies to its own messages.")
	}
	return out, nil
}

// Channels implements chat.Platform. Telegram does not tell a bot which groups it is in, only when it is added to one.
func (c *Client) Channels(context.Context, *chat.Credentials) ([]chat.Channel, error) {
	return nil, chat.ErrNoChannelList
}

// DirectChannel implements chat.Platform. A private chat has the id of the person. Telegram delivers there only once they have opened the bot, which linking an account does.
func (c *Client) DirectChannel(_ context.Context, _ *chat.Credentials, userID string) (string, error) {
	if id, err := strconv.ParseInt(userID, 10, 64); err != nil || id <= 0 {
		return "", errors.New("this is not a Telegram user id")
	}
	return userID, nil
}

type linkPreview struct {
	Disabled bool `json:"is_disabled"`
}

type replyTo struct {
	MessageID    int64 `json:"message_id"`
	AllowMissing bool  `json:"allow_sending_without_reply"`
}

type keyboard struct {
	Rows [][]key `json:"inline_keyboard"`
}

type key struct {
	Text  string `json:"text"`
	URL   string `json:"url,omitempty"`
	Data  string `json:"callback_data,omitempty"`
	Style string `json:"style,omitempty"`
}

type messageBody struct {
	ChatID    int64  `json:"chat_id"`
	ThreadID  int64  `json:"message_thread_id,omitempty"`
	MessageID int64  `json:"message_id,omitempty"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode"`
	// Preview is always off: a preview makes Telegram fetch the address, and shows what is behind it to the chat.
	Preview linkPreview `json:"link_preview_options"`
	Reply   *replyTo    `json:"reply_parameters,omitempty"`
	Markup  *keyboard   `json:"reply_markup,omitempty"`
}

func numbers(ids ...string) ([]int64, error) {
	out := make([]int64, len(ids))
	for i, s := range ids {
		if s == "" {
			continue
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, errors.New("a Telegram id is a number")
		}
		out[i] = n
	}
	return out, nil
}

func (c *Client) body(out chat.Outgoing) (messageBody, error) {
	if err := chat.Fit(c.Limits(), out); err != nil {
		return messageBody{}, err
	}
	m := compose(out)
	return messageBody{Text: m.html, ParseMode: "HTML", Preview: linkPreview{Disabled: true}, Markup: m.keys}, nil
}

// isGroup reports whether a chat id is a group's or a channel's: those are below zero.
func isGroup(channelID string) bool { return strings.HasPrefix(channelID, "-") }

// Send implements chat.Platform. What only one person may see goes to their private chat: a bot can whisper in a group for a few seconds after a press only, and Telegram does not promise that it arrives.
func (c *Client) Send(ctx context.Context, creds *chat.Credentials, to chat.Target, out chat.Outgoing) (chat.Ref, error) {
	if out.OnlyTo != "" && to.ChannelID != out.OnlyTo {
		direct, err := c.DirectChannel(ctx, creds, out.OnlyTo)
		if err != nil {
			return chat.Ref{}, err
		}
		to = chat.Target{ChannelID: direct}
	}
	b, err := c.body(out)
	if err != nil {
		return chat.Ref{}, err
	}
	ids, err := numbers(to.ChannelID, to.ThreadID, to.ReplyTo)
	if err != nil {
		return chat.Ref{}, err
	}
	if ids[0] == 0 {
		return chat.Ref{}, errors.New("a message needs a chat to go to")
	}
	b.ChatID, b.ThreadID = ids[0], ids[1]
	if ids[2] != 0 {
		b.Reply = &replyTo{MessageID: ids[2], AllowMissing: true}
	}
	var sent struct {
		MessageID int64 `json:"message_id"`
	}
	err = c.short(ctx, creds, "sendMessage", b, &sent)
	var moved *movedError
	if errors.As(err, &moved) {
		if ids, err = numbers(moved.to); err != nil {
			return chat.Ref{}, err
		}
		// The group is the same one under a new id, where the old message ids mean nothing.
		to.ChannelID = moved.to
		b.ChatID, b.ThreadID, b.Reply = ids[0], 0, nil
		err = c.short(ctx, creds, "sendMessage", b, &sent)
	}
	if err != nil {
		return chat.Ref{}, err
	}
	return chat.Ref{ChannelID: to.ChannelID, MessageID: strconv.FormatInt(sent.MessageID, 10)}, nil
}

// Edit implements chat.Platform.
func (c *Client) Edit(ctx context.Context, creds *chat.Credentials, ref chat.Ref, out chat.Outgoing) error {
	if out.OnlyTo != "" && ref.ChannelID != out.OnlyTo && isGroup(ref.ChannelID) {
		return errors.New("a message in a group cannot be shown to one person")
	}
	b, err := c.body(out)
	if err != nil {
		return err
	}
	ids, err := numbers(ref.ChannelID, ref.MessageID)
	if err != nil {
		return err
	}
	b.ChatID, b.MessageID = ids[0], ids[1]
	if b.Markup == nil {
		// An empty keyboard takes the buttons of the old text away.
		b.Markup = &keyboard{Rows: [][]key{}}
	}
	err = c.short(ctx, creds, "editMessageText", b, nil)
	if refusedWith(err, http.StatusBadRequest, "message is not modified") {
		return nil
	}
	return movedIsGone(err)
}

// Delete implements chat.Platform. Telegram deletes a bot's message for 48 hours after it was sent.
func (c *Client) Delete(ctx context.Context, creds *chat.Credentials, ref chat.Ref) error {
	ids, err := numbers(ref.ChannelID, ref.MessageID)
	if err != nil {
		return err
	}
	err = c.short(ctx, creds, "deleteMessage", map[string]int64{"chat_id": ids[0], "message_id": ids[1]}, nil)
	if refusedWith(err, http.StatusBadRequest, "message to delete not found") {
		return nil
	}
	return movedIsGone(err)
}

// movedIsGone treats a message of a group that has a new id as gone, since it cannot be reached under either.
func movedIsGone(err error) error {
	var moved *movedError
	if errors.As(err, &moved) {
		return fmt.Errorf("%w: %w", chat.ErrGone, err)
	}
	return err
}
