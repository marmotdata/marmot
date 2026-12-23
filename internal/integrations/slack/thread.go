package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	threadPage = "200"
	// maxThreadPages is the most requests one reading makes. Slack gives the oldest messages first and a company's own app 50 requests a minute.
	maxThreadPages = 10
)

var _ chat.ThreadReader = (*Client)(nil)

// posted is a message of a thread as conversations.replies gives it.
type posted struct {
	Subtype    string  `json:"subtype"`
	User       string  `json:"user"`
	BotID      string  `json:"bot_id"`
	Username   string  `json:"username"`
	Text       string  `json:"text"`
	TS         string  `json:"ts"`
	Team       string  `json:"team"`
	UserTeam   string  `json:"user_team"`
	Profile    profile `json:"user_profile"`
	BotProfile struct {
		Name string `json:"name"`
	} `json:"bot_profile"`
	Attachments []struct {
		Title    string `json:"title"`
		Text     string `json:"text"`
		Fallback string `json:"fallback"`
	} `json:"attachments"`
	Files []json.RawMessage `json:"files"`
}

// profile is all that is read of a person: the name Slack shows is the display name, or the real name of someone who chose none.
type profile struct {
	DisplayName string `json:"display_name"`
	RealName    string `json:"real_name"`
}

func (p profile) name() string {
	if p.DisplayName != "" {
		return p.DisplayName
	}
	return p.RealName
}

// Thread implements chat.ThreadReader.
func (c *Client) Thread(ctx context.Context, creds *chat.Credentials, in chat.Target, after, until string) ([]chat.ThreadMessage, error) {
	var out []chat.ThreadMessage
	cursor := ""
	for range maxThreadPages {
		q := url.Values{"channel": {in.ChannelID}, "ts": {in.ThreadID}, "limit": {threadPage}, "latest": {until}}
		if after != "" {
			q.Set("oldest", after)
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page struct {
			Messages []posted `json:"messages"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.get(ctx, "conversations.replies", creds.BotToken, q, &page); err != nil {
			return nil, lacking(err, "scopes channels:history and groups:history")
		}
		for _, m := range page.Messages {
			// The message that began the thread may come whatever was asked for
			if older(m.TS, until) && (after == "" || older(after, m.TS)) && (slices.Contains(readable, m.Subtype) || m.Subtype == "bot_message") {
				out = append(out, m.read(creds))
			}
		}
		if cursor = page.Meta.NextCursor; cursor == "" {
			return out, nil
		}
	}
	return nil, chat.ErrLongThread
}

// PersonName implements chat.ThreadReader.
func (c *Client) PersonName(ctx context.Context, creds *chat.Credentials, userID string) (string, error) {
	var got struct {
		User struct {
			Profile profile `json:"profile"`
		} `json:"user"`
	}
	if err := c.get(ctx, "users.info", creds.BotToken, url.Values{"user": {userID}}, &got); err != nil {
		return "", lacking(err, "scope users:read")
	}
	return got.User.Profile.name(), nil
}

func (m posted) read(creds *chat.Credentials) chat.ThreadMessage {
	out := chat.ThreadMessage{
		ID: m.TS, Bot: m.BotID != "" || m.User == "" || m.User == "USLACKBOT", Own: m.User != "" && m.User == creds.BotUserID, Text: plain(m.Text, nil),
		Actor: chat.Actor{Provider: chat.ProviderSlack, WorkspaceID: creds.WorkspaceID, UserID: m.User},
	}
	for _, team := range []string{m.Team, m.UserTeam} {
		if team != "" {
			out.Actor.WorkspaceID = team
		}
	}
	for _, name := range []string{m.Profile.name(), m.Username, m.BotProfile.Name} {
		if out.Actor.Name == "" {
			out.Actor.Name = name
		}
	}
	came := out.Text == ""
	if came {
		// What another tool posts, such as an alert, often stands in an attachment
		var parts []string
		for _, a := range m.Attachments {
			text := strings.TrimSpace(a.Title + "\n" + a.Text)
			if text == "" {
				text = a.Fallback
			}
			parts = append(parts, plain(text, nil))
		}
		out.Text = strings.TrimSpace(strings.Join(parts, "\n"))
	}
	// Slack does not say that it marks a bot's file or /me message as a bot's
	out.Passed = !out.Bot && out.Text != "" && (came || len(m.Files) > 0 || m.Subtype == "file_share" || m.Subtype == "me_message")
	seconds, _, _ := strings.Cut(m.TS, ".")
	if n, err := strconv.ParseInt(seconds, 10, 64); err == nil {
		out.At = time.Unix(n, 0).UTC()
	}
	return out
}

// older reports whether one message was sent before another, by their ids, which are times with six decimals.
func older(a, b string) bool {
	as, af, _ := strings.Cut(a, ".")
	bs, bf, _ := strings.Cut(b, ".")
	if len(as) != len(bs) {
		return len(as) < len(bs)
	}
	if as != bs {
		return as < bs
	}
	return af < bf
}

// lacking says what to do about a permission the app does not have.
func lacking(err error, scopes string) error {
	var refused *chat.APIError
	if !errors.As(err, &refused) || refused.Code != "missing_scope" {
		return err
	}
	return &chat.PermissionError{Err: err, Fix: fmt.Sprintf("an administrator should add the bot token %s in Slack under OAuth & Permissions and install the app again", scopes)}
}
