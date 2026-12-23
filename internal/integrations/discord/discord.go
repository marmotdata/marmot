// Package discord is Marmot's Discord bot. It sends and edits messages through Discord's REST API and hears messages, commands and buttons over the Gateway, a websocket Marmot opens, so Discord never has to reach Marmot. It asks for no privileged intent: Discord shows a bot what is written to it in a direct message or with a mention without one, and nothing else.
package discord

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const defaultAPI = "https://discord.com/api/v10"

// Client talks to Discord. The zero value is not usable; use New.
type Client struct {
	// API is Discord's address, and what it answers names the Gateway's. Tests point it at a fake.
	API  string
	HTTP *http.Client
	Dial chat.Dialer

	// sleep waits between tries, steady is how long a connection stays up before earlier failures are forgotten, and missedWait how long reading what one server, or the direct messages, missed may keep live messages waiting. Tests replace them.
	sleep      func(context.Context, time.Duration) error
	steady     time.Duration
	missedWait time.Duration
}

var _ chat.Platform = (*Client)(nil)

// New returns a client for discord.com.
func New() *Client {
	return &Client{API: defaultAPI, HTTP: chat.HTTPClient(20 * time.Second), Dial: chat.DialWebsocket, sleep: chat.Sleep, steady: time.Minute, missedWait: time.Minute}
}

// Provider implements chat.Platform.
func (c *Client) Provider() string { return chat.ProviderDiscord }

// ListenKey implements chat.Platform: one gateway session per bot token reaches every server the bot is in.
func (c *Client) ListenKey(creds *chat.Credentials) string {
	if creds.BotToken == "" {
		return ""
	}
	return chat.TokenKey(chat.ProviderDiscord, creds.BotToken)
}

// Discord's own numbers for a refusal.
const (
	codeUnknownChannel  = 10003
	codeUnknownMessage  = 10008
	codeAlreadyAnswered = 40060
	codeMissingAccess   = 50001
	codeNoDirect        = 50007
	codeNoPermission    = 50013
	codeInvalidForm     = 50035
	codeNoHistory       = 160002
)

// words say what an admin can do about a refusal, where Discord's own words do not.
var words = map[int]string{
	codeMissingAccess: "the bot cannot see that channel",
	codeNoDirect:      "this person does not take direct messages from the bot",
	codeNoPermission:  "the bot's role does not have the permission for that",
	codeNoHistory:     "the bot's role needs the Read Message History permission to reply",
}

// refusal is a chat.APIError with Discord's number for it.
type refusal struct {
	api  *chat.APIError
	code int
	// badURL is set when an address in a button is what Discord did not accept.
	badURL bool
}

func (r *refusal) Error() string { return r.api.Error() }

func (r *refusal) Unwrap() error { return r.api }

// Is makes a message or channel that is no longer there match chat.ErrGone.
func (r *refusal) Is(target error) bool {
	return target == chat.ErrGone && (r.code == codeUnknownChannel || r.code == codeUnknownMessage)
}

func hasCode(err error, code int) bool {
	var r *refusal
	return errors.As(err, &r) && r.code == code
}

var (
	tokenPattern     = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	snowflakePattern = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// errToken is for a token that cannot be one, which would not survive being put in a header.
var errToken = fmt.Errorf("%w: that is not a Discord bot token", chat.ErrFatal)

// call sends a JSON request to the REST API. token is empty for answers to an interaction, which the address authorises.
func (c *Client) call(ctx context.Context, method, path, token string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("encoding the request: %w", err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.API+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("the request to Discord has a bad address") // the address can hold an interaction's token
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		if !tokenPattern.MatchString(token) {
			return errToken
		}
		req.Header.Set("Authorization", "Bot "+token)
	}
	req.Header.Set("User-Agent", "DiscordBot (https://marmotdata.io, 1)")
	status, resp, err := chat.Do(ctx, c.HTTP, req)
	if err != nil {
		return err
	}
	if status >= 300 {
		var e struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Errors  json.RawMessage `json:"errors"`
		}
		_ = json.Unmarshal(resp, &e) // an unreadable body leaves the status to speak
		text := words[e.Code]
		if text == "" {
			text = chat.Truncate(e.Message, 200)
		}
		return &refusal{
			api:    &chat.APIError{Provider: "Discord", Status: status, Code: text},
			code:   e.Code,
			badURL: e.Code == codeInvalidForm && bytes.Contains(e.Errors, []byte(`"url"`)),
		}
	}
	if out != nil {
		if err := json.Unmarshal(resp, out); err != nil {
			return errors.New("the answer from Discord does not read as JSON")
		}
	}
	return nil
}

// messageID names a message within a channel. A Discord thread is a channel of its own, so a message in one carries the thread's id before its own, and the channel stays the one the thread is in.
func messageID(thread, id string) string {
	if thread == "" || id == "" {
		return id
	}
	return thread + ":" + id
}

// locate is where Discord keeps a message, the other way round from messageID.
func locate(ref chat.Ref) (channel, id string, err error) {
	channel, id = ref.ChannelID, ref.MessageID
	if thread, rest, ok := strings.Cut(id, ":"); ok {
		channel, id = thread, rest
	}
	if !snowflakePattern.MatchString(channel) || !snowflakePattern.MatchString(id) {
		return "", "", errors.New("that is not a Discord message")
	}
	return channel, id, nil
}

// Send implements chat.Platform.
func (c *Client) Send(ctx context.Context, creds *chat.Credentials, to chat.Target, out chat.Outgoing) (chat.Ref, error) {
	if err := chat.Fit(c.Limits(), out); err != nil {
		return chat.Ref{}, err
	}
	if out.OnlyTo != "" {
		// Only the answer to a command or a button can be shown to one person in a channel, so this goes to them directly.
		dm, err := c.DirectChannel(ctx, creds, out.OnlyTo)
		if err != nil {
			return chat.Ref{}, err
		}
		if dm != to.ChannelID {
			to = chat.Target{ChannelID: dm}
		}
	}
	channel := to.ChannelID
	if to.ThreadID != "" {
		channel = to.ThreadID
	}
	if !snowflakePattern.MatchString(channel) {
		return chat.Ref{}, errors.New("that is not a Discord channel")
	}
	var reply *messageReference
	if to.ReplyTo != "" {
		_, id, err := locate(chat.Ref{ChannelID: channel, MessageID: to.ReplyTo})
		if err != nil {
			return chat.Ref{}, err
		}
		reply = &messageReference{MessageID: id}
	}
	var sent struct {
		ID string `json:"id"`
	}
	err := withAddresses(out, func(b messageBody) error {
		// Discord returns the message it already has for a nonce it has just seen, so asking again after no answer posts nothing twice.
		b.Nonce, b.EnforceNonce, b.Reference = rand.Text()[:24], true, reply
		post := func() error {
			return c.call(ctx, http.MethodPost, "/channels/"+channel+"/messages", creds.BotToken, b, &sent)
		}
		err := post()
		var r *refusal
		if errors.Is(err, chat.ErrUnreachable) || errors.As(err, &r) && r.api.Status >= http.StatusInternalServerError {
			err = post()
		}
		return err
	})
	if err != nil {
		return chat.Ref{}, err
	}
	if sent.ID == "" {
		return chat.Ref{}, errors.New("discord did not say which message it posted")
	}
	return chat.Ref{ChannelID: to.ChannelID, MessageID: messageID(to.ThreadID, sent.ID)}, nil
}

// Edit implements chat.Platform. Everything the message showed is replaced, since what a request leaves out Discord keeps.
func (c *Client) Edit(ctx context.Context, creds *chat.Credentials, ref chat.Ref, out chat.Outgoing) error {
	if err := chat.Fit(c.Limits(), out); err != nil {
		return err
	}
	channel, id, err := locate(ref)
	if err != nil {
		return err
	}
	return withAddresses(out, func(b messageBody) error {
		return c.call(ctx, http.MethodPatch, "/channels/"+channel+"/messages/"+id, creds.BotToken, b, nil)
	})
}

// Delete implements chat.Platform.
func (c *Client) Delete(ctx context.Context, creds *chat.Credentials, ref chat.Ref) error {
	channel, id, err := locate(ref)
	if err != nil {
		return err
	}
	err = c.call(ctx, http.MethodDelete, "/channels/"+channel+"/messages/"+id, creds.BotToken, nil, nil)
	if errors.Is(err, chat.ErrGone) {
		return nil
	}
	return err
}

// DirectChannel implements chat.Platform. Discord returns the same channel each time, and refuses when the person shares no server with the bot.
func (c *Client) DirectChannel(ctx context.Context, creds *chat.Credentials, userID string) (string, error) {
	if !snowflakePattern.MatchString(userID) {
		return "", errors.New("that is not a Discord account")
	}
	var dm struct {
		ID string `json:"id"`
	}
	if err := c.call(ctx, http.MethodPost, "/users/@me/channels", creds.BotToken, map[string]string{"recipient_id": userID}, &dm); err != nil {
		return "", err
	}
	if !snowflakePattern.MatchString(dm.ID) {
		return "", errors.New("discord opened no direct message channel")
	}
	return dm.ID, nil
}
