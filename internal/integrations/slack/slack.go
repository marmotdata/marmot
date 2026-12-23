// Package slack is Marmot's Slack app. It posts through Slack's Web API and hears messages, slash commands and button presses over Socket Mode, a websocket Marmot opens with an app-level token, so Slack never has to reach Marmot.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	defaultAPI     = "https://slack.com/api"
	requestTimeout = 20 * time.Second
	// maxChannelPages bounds listing the channels of a bot that is in very many.
	maxChannelPages = 20
)

// Client talks to Slack. Use New.
type Client struct {
	// API is the address of Slack's Web API. Tests point it at a fake.
	API  string
	HTTP *http.Client
	Dial chat.Dialer
	// ResponseOrigins are the origins a payload's response_url may be under. Any other is ignored, so that a payload cannot make Marmot call an address of its choosing.
	ResponseOrigins []string
}

// New returns a client for slack.com.
func New() *Client {
	return &Client{API: defaultAPI, HTTP: chat.HTTPClient(requestTimeout), Dial: chat.DialWebsocket, ResponseOrigins: []string{"https://hooks.slack.com"}}
}

// Provider implements chat.Platform.
func (c *Client) Provider() string { return chat.ProviderSlack }

// ListenKey implements chat.Platform. One app-level token hears every workspace the app is installed in. Without one, Slack can be posted to but not heard.
func (c *Client) ListenKey(creds *chat.Credentials) string {
	if creds.AppToken == "" {
		return ""
	}
	return chat.TokenKey(chat.ProviderSlack, creds.AppToken)
}

// Send implements chat.Platform. A message for one account goes to its direct messages: Slack's own messages for one person in a channel cannot be edited, vanish on reload and may never arrive.
func (c *Client) Send(ctx context.Context, creds *chat.Credentials, to chat.Target, out chat.Outgoing) (chat.Ref, error) {
	if err := chat.Fit(limits, out); err != nil {
		return chat.Ref{}, err
	}
	body := render(out)
	body["channel"] = to.ChannelID
	thread := to.ThreadID
	if thread == "" {
		thread = to.ReplyTo
	}
	if out.OnlyTo != "" && !directID(to.ChannelID) {
		body["channel"], thread = out.OnlyTo, ""
	}
	if thread != "" {
		body["thread_ts"] = thread
	}
	body["parse"] = "none"
	body["unfurl_links"] = false
	body["unfurl_media"] = false
	var res struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	if err := c.call(ctx, "chat.postMessage", creds.BotToken, body, &res); err != nil {
		return chat.Ref{}, gone(err, "channel_not_found", "is_archived", "not_in_channel")
	}
	if res.TS == "" || res.Channel == "" {
		return chat.Ref{}, fmt.Errorf("%w with where the message is", chat.ErrUnreachable)
	}
	return chat.Ref{ChannelID: res.Channel, MessageID: res.TS}, nil
}

// Edit implements chat.Platform.
func (c *Client) Edit(ctx context.Context, creds *chat.Credentials, ref chat.Ref, out chat.Outgoing) error {
	if err := chat.Fit(limits, out); err != nil {
		return err
	}
	body := render(out)
	body["channel"] = ref.ChannelID
	body["ts"] = ref.MessageID
	// An edit turns addresses in the text into links unless told otherwise.
	body["parse"] = "none"
	return gone(c.call(ctx, "chat.update", creds.BotToken, body, nil), "message_not_found", "channel_not_found", "is_inactive", "cant_update_message", "edit_window_closed")
}

// Delete implements chat.Platform.
func (c *Client) Delete(ctx context.Context, creds *chat.Credentials, ref chat.Ref) error {
	err := gone(c.call(ctx, "chat.delete", creds.BotToken, map[string]any{"channel": ref.ChannelID, "ts": ref.MessageID}, nil), "message_not_found", "channel_not_found")
	if errors.Is(err, chat.ErrGone) {
		return nil
	}
	return err
}

// Channels implements chat.Platform: the public and private channels the bot was added to, since it may post to no other.
func (c *Client) Channels(ctx context.Context, creds *chat.Credentials) ([]chat.Channel, error) {
	out := []chat.Channel{}
	cursor := ""
	for range maxChannelPages {
		q := url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"200"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page struct {
			Channels []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				// Shared leaves out a channel shared only between workspaces of one company, which is is_org_shared.
				Shared bool `json:"is_ext_shared"`
			} `json:"channels"`
			Meta struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.get(ctx, "users.conversations", creds.BotToken, q, &page); err != nil {
			return nil, err
		}
		for _, ch := range page.Channels {
			out = append(out, chat.Channel{ID: ch.ID, Name: ch.Name, External: ch.Shared})
		}
		if cursor = page.Meta.NextCursor; cursor == "" {
			break
		}
	}
	return out, nil
}

// External implements chat.ExternalChannels. It needs the permission Channels does.
func (c *Client) External(ctx context.Context, creds *chat.Credentials, channelID string) (bool, error) {
	var out struct {
		Channel struct {
			ID     string `json:"id"`
			Shared *bool  `json:"is_ext_shared"`
			// Anyhow is set as well for one shared only within the company.
			Anyhow *bool `json:"is_shared"`
		} `json:"channel"`
	}
	if err := c.get(ctx, "conversations.info", creds.BotToken, url.Values{"channel": {channelID}}, &out); err != nil {
		return false, err
	}
	shared := out.Channel.Shared
	if shared == nil {
		shared = out.Channel.Anyhow
	}
	if out.Channel.ID == "" || shared == nil {
		return false, errors.New("Slack does not say whether the channel is shared with another company") //nolint:staticcheck // ST1005: Slack is a name
	}
	return *shared, nil
}

// DirectChannel implements chat.Platform. Posting to a person's id opens the bot's direct messages with them, so nothing is opened here and no permission is needed for it. The Ref of what is sent carries the conversation's own id.
func (c *Client) DirectChannel(_ context.Context, _ *chat.Credentials, userID string) (string, error) {
	return userID, nil
}

// directID reports whether a conversation is a direct message with one person.
func directID(channelID string) bool { return strings.HasPrefix(channelID, "D") }

// call posts JSON to a Web API method.
func (c *Client) call(ctx context.Context, method, token string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return errors.New("encoding the request failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.API+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("building the request failed")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	return do(ctx, c.HTTP, token, req, out)
}

// get reads from a Web API method, for the ones that take no JSON.
func (c *Client) get(ctx context.Context, method, token string, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.API+"/"+method+"?"+q.Encode(), nil)
	if err != nil {
		return errors.New("building the request failed")
	}
	return do(ctx, c.HTTP, token, req, out)
}

var (
	// refusals are what Slack answers when credentials do not work, or do not work for this.
	refusals = []string{"invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive", "not_allowed_token_type", "missing_scope", "team_access_not_granted"}
	// unsure are what Slack answers when it may have acted on the request all the same.
	unsure = []string{"internal_error", "fatal_error", "service_unavailable", "request_timeout"}
	// limited are the names a rate limit has when it does not come as a 429.
	limited = []string{"ratelimited", "rate_limited"}

	codePattern = regexp.MustCompile(`^[a-z0-9_]{1,80}$`)
)

// do sends a request and reads Slack's answer, which says in its body whether it worked.
func do(ctx context.Context, client *http.Client, token string, req *http.Request, out any) error {
	req.Header.Set("Authorization", "Bearer "+token)
	status, body, err := chat.Do(ctx, client, req)
	if err != nil {
		return err
	}
	var r struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	unread := json.Unmarshal(body, &r) != nil
	if status < 300 && !unread && r.OK {
		if out != nil && json.Unmarshal(body, out) != nil {
			return fmt.Errorf("%w in a form that can be read", chat.ErrUnreachable)
		}
		return nil
	}
	code := r.Error
	if !codePattern.MatchString(code) {
		code = ""
	}
	switch {
	case slices.Contains(limited, code):
		return &chat.RateLimitedError{After: chat.RetryAfter("")}
	case status >= 500 || slices.Contains(unsure, code) || status < 300 && unread:
		return fmt.Errorf("%w properly (%d)", chat.ErrUnreachable, status)
	case slices.Contains(refusals, code):
		status = http.StatusUnauthorized
	}
	return &chat.APIError{Provider: "Slack", Status: status, Code: code}
}

// gone adds chat.ErrGone to a refusal whose code is one of codes.
func gone(err error, codes ...string) error {
	var refused *chat.APIError
	if errors.As(err, &refused) && slices.Contains(codes, refused.Code) {
		return fmt.Errorf("%w: %w", chat.ErrGone, err)
	}
	return err
}
