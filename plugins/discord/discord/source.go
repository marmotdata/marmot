// Package discord catalogues a Discord server and its channels, and lets
// Marmot tasks post messages and reports to channels a runner allows.
// Discovery never reads message content: it records only what the channel
// list says. The tools post, and delete what they posted, and the trigger
// reads new messages in the channels it watches.
package discord

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider    = "Discord"
	serverType  = "Server"
	channelType = "Channel"
)

// Discord channel types the plugin knows. Voice, stage and category
// channels hold no messages to report into and are not catalogued;
// categories are recorded on their channels instead.
const (
	chanText         = 0
	chanDM           = 1
	chanGroupDM      = 3
	chanCategory     = 4
	chanAnnouncement = 5
	chanForum        = 15
	chanMedia        = 16
)

// catalogued is every channel type discovery keeps, by its name.
var catalogued = map[int]string{
	chanText:         "text",
	chanAnnouncement: "announcement",
	chanForum:        "forum",
	chanMedia:        "media",
}

// postable are the channel types a message can be posted to directly;
// forums and media channels take posts only inside threads.
var postable = []int{chanText, chanAnnouncement}

// viewChannel is the VIEW_CHANNEL permission bit and administrator the ADMINISTRATOR bit, which grants every permission whatever a channel's overwrites say.
const (
	viewChannel   = 1 << 10
	administrator = 1 << 3
)

var snowflakePattern = regexp.MustCompile(`^[0-9]{15,21}$`)

// Config for the Discord plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets
	// it, and GuildID, from the Discord chat connection before every run.
	Token string `json:"token,omitempty" label:"Bot token" description:"The bot token of your Discord application, from its Bot page. The bot needs the View Channels, Send Messages and Embed Links permissions in the server, and Read Message History for triggers and so a delete can be undone." sensitive:"true" show_when:"connection:unset"`
	// Connection is what signing in with Discord stores. It is not a
	// credential: Marmot trades it for the bot token and the server id.
	Connection string `json:"connection,omitempty" label:"Discord connection" description:"Set by Marmot when the pipeline uses a Discord connection." hidden:"true" sensitive:"true"`
	GuildID    string `json:"guild_id,omitempty" label:"Server ID" description:"The id of the Discord server to catalogue. Turn on Developer Mode in Discord, then right-click the server and copy its id." show_when:"connection:unset"`

	IncludeChannels []string `json:"include_channels,omitempty" group:"What to include" label:"Channels to include" description:"Only catalogue channels whose name matches one of these patterns, such as sales or team-*. Leave empty for every channel."`
	ExcludeChannels []string `json:"exclude_channels,omitempty" group:"What to include" label:"Channels to skip" description:"Skip channels whose name matches one of these patterns, such as off-topic or *-private."`
	IncludePrivate  bool     `json:"include_private" group:"What to include" label:"Private channels" description:"Catalogue channels hidden from @everyone as well. Their names are visible to anyone who can read the catalogue." default:"false"`

	// Tools bounds where tools may post. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which channels tools may post to. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds where the tools may post, on top of what the bot may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Channels []string `json:"channels,omitempty" label:"Channels" description:"Channels the tools may post to, as #name, or glob patterns such as #alerts-*. Empty allows none."`
}

// Example configuration for the plugin
var _ = `
token: "${DISCORD_BOT_TOKEN}"
guild_id: "123456789012345678"
include_channels:
  - "sales"
  - "team-*"
tags:
  - "discord"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "discord",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Discord",
		Description:   "Discover a Discord server's channels, and let tasks post messages and reports to them",
		Icon:          "discord",
		Category:      "communication",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ServerFields{}, serverType, "Discord server metadata fields"),
			pluginsdk.AssetSchemaOf(ChannelFields{}, channelType, "Discord channel metadata fields"),
		},
	}
}

// Source implements the Discord plugin.
type Source struct {
	// api is Discord's REST API; empty is discord.com. Tests point it at
	// a fake.
	api string
	// tick is the trigger's poll interval override, for tests; zero uses the configured one.
	tick time.Duration
}

var _ pluginsdk.Source = (*Source)(nil)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.GuildID != "" && !snowflakePattern.MatchString(config.GuildID) {
		return nil, errors.New("guild_id must be a Discord server id: digits only")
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

var errConnectionNotExchanged = errors.New("this pipeline uses a Discord connection, which this Marmot cannot use; set a bot token and server id instead")

func (c *Config) credential() (string, error) {
	if c.Token != "" {
		if c.GuildID == "" {
			return "", errors.New("no Discord server: set guild_id to the server's id")
		}
		return c.Token, nil
	}
	if c.Connection != "" {
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Discord bot token: set token, or use a Discord connection")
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

// Validate validates the plugin configuration without calling Discord.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type guild struct {
	ID                     string `json:"id"`
	Name                   string `json:"name"`
	Description            string `json:"description"`
	ApproximateMemberCount int    `json:"approximate_member_count"`
	PreferredLocale        string `json:"preferred_locale"`
	Roles                  []role `json:"roles"`
}

type role struct {
	ID          string `json:"id"`
	Permissions string `json:"permissions"`
}

// everyone is the permission set of the @everyone role, whose id is the server's own. A server that does not list the role, or lists it with unreadable permissions, is taken to let everyone view channels, which leaves privacy to each channel's overwrite.
func (g *guild) everyone() uint64 {
	for _, r := range g.Roles {
		if r.ID == g.ID {
			if p, err := strconv.ParseUint(r.Permissions, 10, 64); err == nil {
				return p
			}
		}
	}
	return viewChannel
}

type overwrite struct {
	ID    string `json:"id"`
	Type  int    `json:"type"`
	Allow string `json:"allow"`
	Deny  string `json:"deny"`
}

type channel struct {
	ID         string      `json:"id"`
	Type       int         `json:"type"`
	GuildID    string      `json:"guild_id"`
	Name       string      `json:"name"`
	Topic      string      `json:"topic"`
	Position   int         `json:"position"`
	ParentID   string      `json:"parent_id"`
	NSFW       bool        `json:"nsfw"`
	Overwrites []overwrite `json:"permission_overwrites"`
	// hidden is whether the channel is private to @everyone, which resolve works out from the server's roles.
	hidden bool
}

// private reports whether the channel is hidden from a member who holds only @everyone, following Discord's order: the role's own permissions (everyone), then the channel's @everyone overwrite, whose role id is the server's own, removing its deny and adding its allow (https://docs.discord.com/developers/topics/permissions).
func (ch *channel) private(guildID string, everyone uint64) bool {
	if everyone&administrator != 0 {
		return false
	}
	perms := everyone
	for _, o := range ch.Overwrites {
		if o.Type == 0 && o.ID == guildID {
			deny, _ := strconv.ParseUint(o.Deny, 10, 64)   // an unreadable deny denies nothing
			allow, _ := strconv.ParseUint(o.Allow, 10, 64) // an unreadable allow allows nothing
			perms = perms&^deny | allow
		}
	}
	return perms&viewChannel == 0
}

func getGuild(ctx context.Context, c *client, id string) (*guild, error) {
	var g guild
	if err := c.call(ctx, "GET", "/guilds/"+id+"?with_counts=true", nil, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

func listChannels(ctx context.Context, c *client, guildID string) ([]channel, error) {
	var chans []channel
	if err := c.call(ctx, "GET", "/guilds/"+guildID+"/channels", nil, &chans); err != nil {
		return nil, err
	}
	return chans, nil
}

// Discover catalogues the server and its channels. It reads the channel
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
	c := newClient(s.api, token)
	g, err := getGuild(ctx, c, config.GuildID)
	if err != nil {
		return nil, fmt.Errorf("reading the Discord server: %w", err)
	}
	chans, err := listChannels(ctx, c, g.ID)
	if err != nil {
		return nil, fmt.Errorf("listing Discord channels: %w", err)
	}
	categories := map[string]string{}
	for _, ch := range chans {
		if ch.Type == chanCategory {
			categories[ch.ID] = oneLine(ch.Name)
		}
	}

	result := &pluginsdk.DiscoveryResult{}
	serverName := oneLine(g.Name)
	serverMRN := config.AssetMRN(serverType, provider, g.ID)
	serverMeta := map[string]any{"guild_id": g.ID, "url": "https://discord.com/channels/" + g.ID}
	if g.ApproximateMemberCount > 0 {
		serverMeta["member_count"] = g.ApproximateMemberCount
	}
	if g.PreferredLocale != "" {
		serverMeta["locale"] = g.PreferredLocale
	}
	result.Assets = append(result.Assets, asset(config, serverType, serverName, serverMRN, oneLine(g.Description), serverMeta["url"].(string), serverMeta))

	slices.SortFunc(chans, func(a, b channel) int { return a.Position - b.Position })
	kept := 0
	for i := range chans {
		ch := &chans[i]
		kind, ok := catalogued[ch.Type]
		if !ok || !config.keep(ch.Name) {
			continue
		}
		private := ch.private(g.ID, g.everyone())
		if private && !config.IncludePrivate {
			continue
		}
		name := oneLine(ch.Name)
		link := "https://discord.com/channels/" + g.ID + "/" + ch.ID
		meta := map[string]any{
			"channel_id":   ch.ID,
			"server":       serverName,
			"channel_type": kind,
			"private":      private,
			"nsfw":         ch.NSFW,
			"url":          link,
		}
		if cat := categories[ch.ParentID]; cat != "" {
			meta["category"] = cat
		}
		if topic := oneLine(ch.Topic); topic != "" {
			meta["topic"] = topic
		}
		mrn := config.AssetMRN(channelType, provider, g.ID, ch.ID)
		result.Assets = append(result.Assets, asset(config, channelType, "#"+name, mrn, oneLine(ch.Topic), link, meta))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: serverMRN, Target: mrn, Type: "CONTAINS"})
		kept++
	}
	log.Info().Int("channels", kept).Msg("Discord discovery completed")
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
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Discord", Icon: "discord", URL: link}},
	}
	if description != "" {
		a.Description = &description
	}
	return a
}
