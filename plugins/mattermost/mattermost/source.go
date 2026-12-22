// Package mattermost catalogues the teams and channels of a Mattermost server, and lets Marmot tasks post messages and reports to channels a runner allows. Discovery never reads a message and never touches a direct or group message: it lists the public and private channels the account belongs to, and the tools post, and delete what they posted.
package mattermost

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider    = "Mattermost"
	teamType    = "Team"
	channelType = "Channel"

	// maxHeaderBytes caps a channel header in metadata; headers often hold links and long notes.
	maxHeaderBytes = 500
	// maxUsersPerLookup is the most user IDs one POST /users/ids asks for.
	maxUsersPerLookup = 200
)

// Channel types, as Mattermost spells them. D and G are direct and group messages, which the plugin never touches.
const (
	channelOpen    = "O"
	channelPrivate = "P"
)

// Config for the Mattermost plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL   string `json:"url" label:"Server URL" description:"The address of your Mattermost server, such as https://chat.example.com." validate:"required"`
	Token string `json:"token" label:"Access token" description:"A bot account's access token, or a personal access token. The plugin sees the teams and channels that account belongs to." sensitive:"true" validate:"required"`

	Teams           []string `json:"teams,omitempty" group:"What to include" label:"Teams" description:"Names of the teams to catalogue, as in their URLs, such as engineering. Leave empty for every team the account is in."`
	IncludeChannels []string `json:"include_channels,omitempty" group:"What to include" label:"Channels to include" description:"Only catalogue channels whose name matches one of these patterns, such as sales or team-*. Leave empty for every channel."`
	ExcludeChannels []string `json:"exclude_channels,omitempty" group:"What to include" label:"Channels to skip" description:"Skip channels whose name matches one of these patterns, such as off-topic or *-social."`
	IncludePrivate  bool     `json:"include_private" group:"What to include" label:"Private channels" description:"Catalogue the private channels the account belongs to as well. Their names and purposes are visible to anyone who can read the catalogue." default:"false"`
	SkipArchived    bool     `json:"skip_archived" group:"What to include" label:"Skip archived channels" description:"Leave archived channels out of the catalogue." default:"true"`

	// Tools bounds where tools may post. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which channels tools may post to. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds where the tools may post, on top of what the account may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Channels []string `json:"channels,omitempty" label:"Channels" description:"Channels the tools may post to, as #name or team/#name, or glob patterns such as team/#alerts-*. Empty allows none."`
}

// Example configuration for the plugin
var _ = `
url: "https://chat.example.com"
token: "${MATTERMOST_TOKEN}"
teams:
  - "engineering"
include_private: true
tags:
  - "mattermost"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "mattermost",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Mattermost",
		Description:   "Discover a Mattermost server's teams and channels, and let tasks post messages and reports to them",
		Icon:          "mattermost",
		Category:      "communication",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Mattermost team metadata fields"),
			pluginsdk.AssetSchemaOf(ChannelFields{}, channelType, "Mattermost channel metadata fields"),
		},
	}
}

// Source implements the Mattermost plugin.
type Source struct {
	// noWait skips rate-limit waits, for tests.
	noWait bool
	// now is the clock the trigger reads; nil is time.Now.
	now func() time.Time
	// tick is the trigger's poll interval override, for tests; zero uses the configured one.
	tick time.Duration
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) client(config *Config) *client {
	c := newClient(config.URL, config.Token)
	if s.noWait {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c
}

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := baseURL(config.URL)
	if err != nil {
		return nil, fieldError("url", err.Error())
	}
	config.URL = base
	for i, t := range config.Teams {
		config.Teams[i] = strings.ToLower(strings.TrimSpace(t))
		if config.Teams[i] == "" {
			return nil, fieldError("teams", "an entry is empty")
		}
	}
	for _, p := range append(slices.Clone(config.IncludeChannels), config.ExcludeChannels...) {
		if _, err := path.Match(strings.ToLower(p), ""); err != nil {
			return nil, fmt.Errorf("channel pattern %q is not valid: %w", p, err)
		}
	}
	for _, p := range config.Tools.Channels {
		if strings.TrimSpace(p) == "" {
			return nil, fieldError("tools.channels", "an entry is empty")
		}
		if _, err := path.Match(strings.ToLower(p), ""); err != nil {
			return nil, fieldError("tools.channels", fmt.Sprintf("%q is not a channel or glob pattern: %v", p, err))
		}
	}
	return config, nil
}

// baseURL checks the configured server address and returns it without a trailing slash or /api/v4.
func baseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an http or https address", raw)
	}
	p := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api/v4")
	return u.Scheme + "://" + u.Host + strings.TrimRight(p, "/"), nil
}

// keep reports whether the pipeline's channel settings keep a channel. Direct and group messages are never kept.
func (c *Config) keep(ch *channel) bool {
	switch ch.Type {
	case channelOpen:
	case channelPrivate:
		if !c.IncludePrivate {
			return false
		}
	default:
		return false
	}
	n := strings.ToLower(ch.Name)
	match := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(p string) bool {
			ok, _ := path.Match(strings.ToLower(strings.TrimPrefix(p, "#")), n) // patterns were checked when the config loaded
			return ok
		})
	}
	if len(c.IncludeChannels) > 0 && !match(c.IncludeChannels) {
		return false
	}
	return !match(c.ExcludeChannels)
}

// keepTeam reports whether the pipeline's team setting keeps a team.
func (c *Config) keepTeam(t *team) bool {
	return t.DeleteAt == 0 && (len(c.Teams) == 0 || slices.Contains(c.Teams, strings.ToLower(t.Name)))
}

// Validate validates the plugin configuration without calling Mattermost.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type user struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Nickname  string `json:"nickname"`
}

// displayName is a person's full name, or their nickname or username when they have none. Nothing else about a person is kept.
func (u *user) displayName() string {
	if n := oneLine(u.FirstName + " " + u.LastName); n != "" {
		return n
	}
	if n := oneLine(u.Nickname); n != "" {
		return n
	}
	return oneLine(u.Username)
}

type team struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
	Type        string `json:"type"`
	CreateAt    int64  `json:"create_at"`
	DeleteAt    int64  `json:"delete_at"`
}

type channel struct {
	ID          string `json:"id"`
	TeamID      string `json:"team_id"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Header      string `json:"header"`
	Purpose     string `json:"purpose"`
	CreatorID   string `json:"creator_id"`
	CreateAt    int64  `json:"create_at"`
	DeleteAt    int64  `json:"delete_at"`
}

func (ch *channel) archived() bool { return ch.DeleteAt > 0 }

// server is what one call of the plugin learnt about the server and the account.
type server struct {
	c       *client
	me      user
	siteURL string
}

// connect reads the account and the server's public address, used for links.
func (s *Source) connect(ctx context.Context, config *Config) (*server, error) {
	sv := &server{c: s.client(config), siteURL: config.URL}
	if err := sv.c.get(ctx, "/users/me", nil, &sv.me); err != nil {
		return nil, fmt.Errorf("reading the Mattermost account: %w", err)
	}
	var cc map[string]any
	if err := sv.c.get(ctx, "/config/client", url.Values{"format": {"old"}}, &cc); err != nil {
		return nil, fmt.Errorf("reading the Mattermost server's settings: %w", err)
	}
	if site, _ := cc["SiteURL"].(string); site != "" {
		if b, err := baseURL(site); err == nil {
			sv.siteURL = b
		}
	}
	return sv, nil
}

// teams lists the teams the account is in that the pipeline keeps, sorted by name.
func (sv *server) teams(ctx context.Context, config *Config) ([]team, error) {
	var all []team
	if err := sv.c.get(ctx, "/users/me/teams", nil, &all); err != nil {
		return nil, fmt.Errorf("listing Mattermost teams: %w", err)
	}
	var out []team
	for i := range all {
		if config.keepTeam(&all[i]) {
			out = append(out, all[i])
		}
	}
	slices.SortFunc(out, func(a, b team) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// channels lists the channels the account belongs to in a team, archived ones included, sorted by name. Mattermost answers with every one in a single response.
func (sv *server) channels(ctx context.Context, teamID string) ([]channel, error) {
	var out []channel
	if err := sv.c.get(ctx, "/users/me/teams/"+url.PathEscape(teamID)+"/channels", url.Values{"include_deleted": {"true"}}, &out); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b channel) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// users looks people up by ID, for display names only.
func (sv *server) users(ctx context.Context, ids []string) (map[string]user, error) {
	out := map[string]user{}
	for start := 0; start < len(ids); start += maxUsersPerLookup {
		batch := ids[start:min(start+maxUsersPerLookup, len(ids))]
		var got []user
		if err := sv.c.call(ctx, "POST", "/users/ids", batch, &got); err != nil {
			return nil, fmt.Errorf("looking up channel creators: %w", err)
		}
		for _, u := range got {
			out[u.ID] = u
		}
	}
	return out, nil
}

// Discover catalogues the teams and their channels. It reads the channel list only, never a message.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	sv, err := s.connect(ctx, config)
	if err != nil {
		return nil, err
	}
	teams, err := sv.teams(ctx, config)
	if err != nil {
		return nil, err
	}
	if len(config.Teams) > 0 && len(teams) < len(config.Teams) {
		var missing []string
		for _, name := range config.Teams {
			if !slices.ContainsFunc(teams, func(t team) bool { return strings.EqualFold(t.Name, name) }) {
				missing = append(missing, name)
			}
		}
		return nil, fmt.Errorf("the account is not in team %s", strings.Join(missing, ", "))
	}

	type kept struct {
		team *team
		ch   channel
	}
	var chans []kept
	creators := map[string]bool{}
	for i := range teams {
		t := &teams[i]
		list, err := sv.channels(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("listing the channels of team %s: %w", t.Name, err)
		}
		for _, ch := range list {
			if !config.keep(&ch) || (ch.archived() && config.SkipArchived) {
				continue
			}
			chans = append(chans, kept{t, ch})
			if ch.CreatorID != "" {
				creators[ch.CreatorID] = true
			}
		}
	}
	ids := make([]string, 0, len(creators))
	for id := range creators {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	people, err := sv.users(ctx, ids)
	if err != nil {
		return nil, err
	}

	result := &pluginsdk.DiscoveryResult{}
	teamMRNs := map[string]string{}
	for i := range teams {
		t := &teams[i]
		mrn := config.AssetMRN(teamType, provider, t.ID)
		teamMRNs[t.ID] = mrn
		link := sv.siteURL + "/" + t.Name
		meta := map[string]any{"team_id": t.ID, "name": t.Name, "open": t.Type == "O", "url": link}
		if t.CreateAt > 0 {
			meta["created_at"] = time.UnixMilli(t.CreateAt).UTC().Format(time.RFC3339)
		}
		name := oneLine(t.DisplayName)
		if name == "" {
			name = t.Name
		}
		result.Assets = append(result.Assets, asset(config, teamType, name, mrn, oneLine(t.Description), link, meta))
	}
	for _, k := range chans {
		ch := k.ch
		link := sv.siteURL + "/" + k.team.Name + "/channels/" + ch.Name
		meta := map[string]any{
			"channel_id": ch.ID,
			"name":       ch.Name,
			"team":       k.team.Name,
			"private":    ch.Type == channelPrivate,
			"archived":   ch.archived(),
			"url":        link,
		}
		purpose := oneLine(ch.Purpose)
		if purpose != "" {
			meta["purpose"] = purpose
		}
		if h := capText(oneLine(ch.Header), maxHeaderBytes); h != "" {
			meta["header"] = h
		}
		if u, ok := people[ch.CreatorID]; ok {
			if n := u.displayName(); n != "" {
				meta["created_by"] = n
			}
		}
		if ch.CreateAt > 0 {
			meta["created_at"] = time.UnixMilli(ch.CreateAt).UTC().Format(time.RFC3339)
		}
		name := oneLine(ch.DisplayName)
		if name == "" {
			name = ch.Name
		}
		mrn := config.AssetMRN(channelType, provider, k.team.ID, ch.ID)
		result.Assets = append(result.Assets, asset(config, channelType, name, mrn, purpose, link, meta))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: teamMRNs[k.team.ID], Target: mrn, Type: "CONTAINS"})
	}
	log.Info().Int("teams", len(teams)).Int("channels", len(chans)).Msg("Mattermost discovery completed")
	return result, nil
}

func asset(config *Config, assetType, name, mrn, description, link string, metadata map[string]any) pluginsdk.Asset {
	a := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		a.Description = &description
	}
	if link != "" {
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Mattermost", Icon: "mattermost", URL: link}}
	}
	return a
}
