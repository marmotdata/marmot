package slack

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

var _ chat.Platform = (*Client)(nil)

// manifest describes the app to Slack. Everything arrives over Socket Mode, so it holds no address of this Marmot. A manifest cannot make the app-level token, which a person makes with the connections:write permission.
//
//go:embed manifest.json
var manifest string

// Manifest is the app manifest to create Marmot's Slack app from, as JSON.
func Manifest() string { return manifest }

// CreateURL is the page at Slack that creates the app with the manifest filled in.
func CreateURL() string {
	return "https://api.slack.com/apps?" + url.Values{"new_app": {"1"}, "manifest_json": {manifest}}.Encode()
}

// permissions are the scopes the bot's token needs, and what each is for. Without an optional one the bot works, and reads less.
var permissions = []struct {
	scope, use string
	optional   bool
}{
	{"app_mentions:read", "hear mentions in channels", false},
	{"channels:history", "read a thread it is mentioned in, in a public channel", true},
	{"channels:read", "list the public channels it is in", false},
	{"chat:write", "post and edit its messages", false},
	{"commands", "take the /marmot command", false},
	{"groups:history", "read a thread it is mentioned in, in a private channel", true},
	{"groups:read", "list the private channels it is in", false},
	{"im:history", "hear direct messages", false},
	{"users:read", "see the names of the people who wrote in a thread it reads", true},
}

// Verify implements chat.Platform.
func (c *Client) Verify(ctx context.Context, creds *chat.Credentials) (*chat.Bot, error) {
	granted := &scopes{}
	client := *c.HTTP
	granted.next = client.Transport
	client.Transport = granted
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.API+"/auth.test", nil)
	if err != nil {
		return nil, errors.New("building the request failed")
	}
	var who struct {
		Team   string `json:"team"`
		User   string `json:"user"`
		TeamID string `json:"team_id"`
		UserID string `json:"user_id"`
		BotID  string `json:"bot_id"`
	}
	if err := do(ctx, &client, creds.BotToken, req, &who); err != nil {
		return nil, fmt.Errorf("checking the bot token: %w", err)
	}
	if who.BotID == "" {
		return nil, fmt.Errorf("%w: this token belongs to a person, and Marmot needs the bot token, which starts with xoxb-", chat.ErrFatal)
	}
	bot := &chat.Bot{
		UserID: who.UserID, Username: who.User, Name: who.User, WorkspaceID: who.TeamID, WorkspaceName: who.Team,
		URL: "slack://user?" + url.Values{"team": {who.TeamID}, "id": {who.UserID}}.Encode(),
	}
	if have, known := granted.list(); known {
		for _, p := range permissions {
			if slices.Contains(have, p.scope) {
				continue
			}
			says := fmt.Sprintf("The app may not %s. Add the bot token scope %s in Slack under OAuth & Permissions, then install the app again.", p.use, p.scope)
			if p.optional {
				bot.Notes = append(bot.Notes, says)
			} else {
				bot.Missing = append(bot.Missing, says)
			}
		}
	}
	if creds.AppToken == "" {
		bot.Missing = append(bot.Missing, "There is no app-level token, so Marmot can post to Slack but not hear it. Create one in Slack under Basic Information with the scope connections:write.")
		return bot, nil
	}
	// The address this returns is never opened, and lapses.
	if _, err := c.open(ctx, creds.AppToken); err != nil {
		return nil, fmt.Errorf("checking the app-level token: %w", err)
	}
	return bot, nil
}

// scopes reads the permissions of a token from the header Slack sends with every answer.
type scopes struct {
	next http.RoundTripper

	mu    sync.Mutex
	have  []string
	known bool
}

// RoundTrip implements http.RoundTripper.
func (s *scopes) RoundTrip(req *http.Request) (*http.Response, error) {
	next := s.next
	if next == nil {
		next = http.DefaultTransport
	}
	resp, err := next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if v := resp.Header.Values("X-Oauth-Scopes"); len(v) > 0 {
		s.mu.Lock()
		s.known = true
		s.have = strings.FieldsFunc(strings.Join(v, ","), func(r rune) bool { return r == ',' || r == ' ' })
		s.mu.Unlock()
	}
	return resp, nil
}

func (s *scopes) list() ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.have, s.known
}
