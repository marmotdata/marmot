// Package slack catalogues a Slack workspace and its channels, and lets
// Marmot tasks post messages and reports to channels a runner allows. It
// never reads message content in discovery and never reaches a direct
// message: it lists public channels, and private ones the app was added
// to, the tools post, and delete what they posted, and the trigger reads
// new messages in the channels it watches.
package slack

import (
	"context"
	"errors"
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
	provider      = "Slack"
	workspaceType = "Workspace"
	channelType   = "Channel"

	// pageSize is the channels asked for per page; Slack recommends at
	// most 200.
	pageSize = 200
	// maxPages bounds one listing: 100 pages is 20,000 channels.
	maxPages = 100
)

// Config for the Slack plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets
	// it from the Slack chat connection's bot token before every run.
	Token string `json:"token,omitempty" label:"Bot token" description:"The Bot User OAuth Token of your Slack app, starting xoxb-. It needs channels:read, groups:read for private channels, chat:write for tools and channels:history for triggers." sensitive:"true" show_when:"connection:unset"`
	// Connection is what signing in with Slack stores. It is not a
	// credential: Marmot trades it for the bot token.
	Connection string `json:"connection,omitempty" label:"Slack connection" description:"Set by Marmot when the pipeline uses a Slack connection." hidden:"true" sensitive:"true"`

	IncludeChannels []string `json:"include_channels,omitempty" group:"What to include" label:"Channels to include" description:"Only catalogue channels whose name matches one of these patterns, such as sales or team-*. Leave empty for every channel."`
	ExcludeChannels []string `json:"exclude_channels,omitempty" group:"What to include" label:"Channels to skip" description:"Skip channels whose name matches one of these patterns, such as random or *-social."`
	IncludePrivate  bool     `json:"include_private" group:"What to include" label:"Private channels" description:"Catalogue the private channels the app was added to as well. Needs the groups:read scope. Their names are visible to anyone who can read the catalogue." default:"false"`
	SkipArchived    bool     `json:"skip_archived" group:"What to include" label:"Skip archived channels" description:"Leave archived channels out of the catalogue." default:"true"`

	// Tools bounds where tools may post. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which channels tools may post to. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds where the tools may post, on top of what the app may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Channels []string `json:"channels,omitempty" label:"Channels" description:"Channels the tools may post to, as #name, or glob patterns such as #alerts-*. Empty allows none."`
}

// Example configuration for the plugin
var _ = `
token: "${SLACK_BOT_TOKEN}"
include_channels:
  - "sales"
  - "team-*"
skip_archived: true
tags:
  - "slack"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "slack",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Slack",
		Description:   "Discover a Slack workspace's channels, and let tasks post messages and reports to them",
		Icon:          "slack",
		Category:      "communication",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Slack workspace metadata fields"),
			pluginsdk.AssetSchemaOf(ChannelFields{}, channelType, "Slack channel metadata fields"),
		},
	}
}

// Source implements the Slack plugin.
type Source struct {
	// api is Slack's Web API; empty is slack.com. Tests point it at a fake.
	api string
	// noWait skips rate-limit waits, for tests.
	noWait bool
	// tick is the trigger's poll interval override, for tests; zero uses the configured one.
	tick time.Duration
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) client(token string) *client {
	c := newClient(s.api, token)
	if s.noWait {
		c.sleep = func(context.Context, time.Duration) error { return nil }
	}
	return c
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
	for _, p := range append(slices.Clone(config.IncludeChannels), config.ExcludeChannels...) {
		if _, err := path.Match(strings.ToLower(p), ""); err != nil {
			return nil, fmt.Errorf("channel pattern %q is not valid: %w", p, err)
		}
	}
	for _, p := range config.Tools.Channels {
		p = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "#"))
		if p == "" {
			return nil, errors.New("tools.channels: an entry is empty")
		}
		if _, err := path.Match(strings.ToLower(p), ""); err != nil {
			return nil, fmt.Errorf("tools.channels: %q is not a valid pattern: %w", p, err)
		}
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline uses a Slack connection, which this Marmot cannot use; set a bot token instead")

func (c *Config) credential() (string, error) {
	if c.Token != "" {
		return c.Token, nil
	}
	if c.Connection != "" {
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Slack bot token: set token, or use a Slack connection")
}

// matchAny reports whether a channel name matches one of the patterns, with or without their #, without regard to case.
func matchAny(patterns []string, name string) bool {
	n := strings.ToLower(name)
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, _ := path.Match(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "#"))), n) // patterns were checked when the config loaded
		return ok
	})
}

// keep reports whether the channel filters keep a channel by its name.
func (c *Config) keep(name string) bool {
	if len(c.IncludeChannels) > 0 && !matchAny(c.IncludeChannels, name) {
		return false
	}
	return !matchAny(c.ExcludeChannels, name)
}

// allowed reports whether tools.channels lets the tools post to a channel.
func (c *Config) allowed(name string) bool {
	return matchAny(c.Tools.Channels, name)
}

// types is the conversation types listed: never im or mpim, so a direct
// message is never even seen.
func (c *Config) types() string {
	if c.IncludePrivate {
		return "public_channel,private_channel"
	}
	return "public_channel"
}

// Validate validates the plugin configuration without calling Slack.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type identity struct {
	URL    string `json:"url"`
	Team   string `json:"team"`
	TeamID string `json:"team_id"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id"`
}

type textValue struct {
	Value string `json:"value"`
}

type channel struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	IsChannel  bool      `json:"is_channel"`
	IsGroup    bool      `json:"is_group"`
	IsIM       bool      `json:"is_im"`
	IsMPIM     bool      `json:"is_mpim"`
	IsPrivate  bool      `json:"is_private"`
	IsArchived bool      `json:"is_archived"`
	IsGeneral  bool      `json:"is_general"`
	IsShared   bool      `json:"is_ext_shared"`
	IsMember   bool      `json:"is_member"`
	NumMembers int       `json:"num_members"`
	Created    int64     `json:"created"`
	Topic      textValue `json:"topic"`
	Purpose    textValue `json:"purpose"`
}

// direct reports whether the conversation is a direct message, which the
// plugin never touches.
func (ch *channel) direct() bool {
	return ch.IsIM || ch.IsMPIM || strings.HasPrefix(ch.ID, "D")
}

func whoAmI(ctx context.Context, c *client) (*identity, error) {
	var id identity
	if err := c.post(ctx, "auth.test", map[string]any{}, &id); err != nil {
		return nil, err
	}
	return &id, nil
}

// listChannels lists the workspace's channels of the configured types.
func listChannels(ctx context.Context, c *client, config *Config, excludeArchived bool) ([]channel, error) {
	var out []channel
	cursor := ""
	for page := 0; page < maxPages; page++ {
		q := url.Values{"types": {config.types()}, "limit": {fmt.Sprint(pageSize)}, "exclude_archived": {fmt.Sprint(excludeArchived)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var resp struct {
			Channels []channel `json:"channels"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.get(ctx, "conversations.list", q, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Channels...)
		if cursor = resp.Meta.NextCursor; cursor == "" {
			return out, nil
		}
	}
	log.Warn().Int("channels", len(out)).Msg("Stopped listing Slack channels after the page limit")
	return out, nil
}

// Discover catalogues the workspace and its channels. It reads the channel
// list only, never a message.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := s.client(token)
	id, err := whoAmI(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("reading the Slack workspace: %w", err)
	}
	chans, err := listChannels(ctx, c, config, config.SkipArchived)
	if err != nil {
		if codeOf(err) == "missing_scope" && config.IncludePrivate {
			return nil, fmt.Errorf("listing Slack channels: private channels need the groups:read scope: %w", err)
		}
		return nil, fmt.Errorf("listing Slack channels: %w", err)
	}

	result := &pluginsdk.DiscoveryResult{}
	team := oneLine(id.Team)
	workspaceMRN := config.AssetMRN(workspaceType, provider, id.TeamID)
	base := strings.TrimRight(id.URL, "/")
	wsMeta := map[string]any{"team_id": id.TeamID}
	if base != "" {
		wsMeta["url"] = base
	}
	result.Assets = append(result.Assets, asset(config, workspaceType, team, workspaceMRN, "", base, wsMeta))

	slices.SortFunc(chans, func(a, b channel) int { return strings.Compare(a.Name, b.Name) })
	kept := 0
	for i := range chans {
		ch := &chans[i]
		if ch.direct() || !config.keep(ch.Name) || (ch.IsPrivate && !config.IncludePrivate) || (ch.IsArchived && config.SkipArchived) {
			continue
		}
		name := oneLine(ch.Name)
		meta := map[string]any{
			"channel_id":   ch.ID,
			"workspace":    team,
			"private":      ch.IsPrivate,
			"archived":     ch.IsArchived,
			"general":      ch.IsGeneral,
			"shared":       ch.IsShared,
			"member_count": ch.NumMembers,
		}
		if t := oneLine(ch.Topic.Value); t != "" {
			meta["topic"] = t
		}
		purpose := oneLine(ch.Purpose.Value)
		if purpose != "" {
			meta["purpose"] = purpose
		}
		if ch.Created > 0 {
			meta["created_at"] = time.Unix(ch.Created, 0).UTC().Format(time.RFC3339)
		}
		link := ""
		if base != "" {
			link = base + "/archives/" + ch.ID
			meta["url"] = link
		}
		mrn := config.AssetMRN(channelType, provider, id.TeamID, ch.ID)
		result.Assets = append(result.Assets, asset(config, channelType, "#"+name, mrn, purpose, link, meta))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: workspaceMRN, Target: mrn, Type: "CONTAINS"})
		kept++
	}
	log.Info().Int("channels", kept).Msg("Slack discovery completed")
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
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Slack", Icon: "slack", URL: link}}
	}
	return a
}
