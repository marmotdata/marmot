// Package rocketchat catalogues a Rocket.Chat workspace, its teams and its channels, and lets Marmot tasks post messages and reports to channels a runner allows. Discovery never reads a message, a direct message, a member list or an email address: it lists the teams and rooms the bot belongs to, and the tools post, and delete what they posted.
package rocketchat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider      = "Rocket.Chat"
	workspaceType = "Workspace"
	teamType      = "Team"
	channelType   = "Channel"

	// maxTextBytes caps a topic or description in metadata.
	maxTextBytes = 500
	// pageSize is how many rooms or teams one list call asks for, Rocket.Chat's default upper limit.
	pageSize = 100
	// maxListPages bounds one listing, so a server that keeps answering cannot hold a run forever.
	maxListPages = 1000
)

// Room types, as Rocket.Chat spells them. Direct messages (d) and omnichannel rooms (l) are never listed or touched.
const (
	roomPublic  = "c"
	roomPrivate = "p"
)

// Config for the Rocket.Chat plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL    string `json:"url" label:"Workspace URL" description:"The address of your Rocket.Chat workspace, such as https://chat.example.com." validate:"required"`
	UserID string `json:"user_id" label:"User ID" description:"The bot user's ID, shown with its personal access token when the token is created." validate:"required"`
	Token  string `json:"token" label:"Personal access token" description:"A personal access token of the bot user. The plugin sees the teams and channels that user belongs to." sensitive:"true" validate:"required"`

	IncludeChannels []string `json:"include_channels,omitempty" group:"What to include" label:"Channels to include" description:"Only catalogue channels whose name matches one of these patterns, such as sales or team-*. Leave empty for every channel."`
	ExcludeChannels []string `json:"exclude_channels,omitempty" group:"What to include" label:"Channels to skip" description:"Skip channels whose name matches one of these patterns, such as random or *-social."`
	IncludePrivate  bool     `json:"include_private" group:"What to include" label:"Private groups and teams" description:"Catalogue the private groups and private teams the bot belongs to as well. Their names, topics and descriptions are visible to anyone who can read the catalogue." default:"false"`
	SkipArchived    bool     `json:"skip_archived" group:"What to include" label:"Skip archived channels" description:"Leave archived channels out of the catalogue." default:"true"`

	// Tools bounds where tools may post. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which channels tools may post to. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds where the tools may post, on top of what the bot may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Channels []string `json:"channels,omitempty" label:"Channels" description:"Channels the tools may post to, as #name, or glob patterns such as #alerts-*. Empty allows none."`
}

// Example configuration for the plugin
var _ = `
url: "https://chat.example.com"
user_id: "${ROCKETCHAT_USER_ID}"
token: "${ROCKETCHAT_TOKEN}"
include_private: true
tags:
  - "rocketchat"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "rocketchat",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Rocket.Chat",
		Description:   "Discover a Rocket.Chat workspace's teams and channels, and let tasks post messages and reports to them",
		Icon:          "rocketchat",
		Category:      "communication",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Rocket.Chat workspace metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Rocket.Chat team metadata fields"),
			pluginsdk.AssetSchemaOf(ChannelFields{}, channelType, "Rocket.Chat channel metadata fields"),
		},
	}
}

// Source implements the Rocket.Chat plugin.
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
	c := newClient(config.URL, config.UserID, config.Token)
	if s.noWait {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c
}

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// userIDPattern is a Rocket.Chat user ID: 17 characters for users made by the server, 24 hex digits for some made by imports.
var userIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)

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
	config.UserID = strings.TrimSpace(config.UserID)
	if !userIDPattern.MatchString(config.UserID) {
		return nil, fieldError("user_id", "is not a Rocket.Chat user ID")
	}
	config.Token = strings.TrimSpace(config.Token)
	for _, p := range append(slices.Clone(config.IncludeChannels), config.ExcludeChannels...) {
		if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "#")) == "" {
			return nil, fieldError("include_channels", "a channel pattern is empty")
		}
	}
	for _, p := range config.Tools.Channels {
		if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "#")) == "" {
			return nil, fieldError("tools.channels", "an entry is empty")
		}
	}
	return config, nil
}

// baseURL checks the configured workspace address and returns it without a trailing slash or /api/v1.
func baseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an http or https address", raw)
	}
	p := strings.TrimRight(u.Path, "/")
	p = strings.TrimSuffix(strings.TrimSuffix(p, "/v1"), "/api")
	return u.Scheme + "://" + u.Host + strings.TrimRight(p, "/"), nil
}

// globMatch matches a channel name against a pattern in which * stands for any run of characters and ? for one, without regard to case.
func globMatch(pattern, name string) bool {
	var b strings.Builder
	b.WriteString("(?is)^")
	for _, r := range strings.TrimSpace(pattern) {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(strings.TrimSpace(name))
}

func matchAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		return globMatch(strings.TrimPrefix(strings.TrimSpace(p), "#"), name)
	})
}

// keep reports whether the pipeline's channel settings keep a room. Direct messages, omnichannel rooms and discussions are never kept; archived rooms are left to the caller.
func (c *Config) keep(r *room) bool {
	switch r.Type {
	case roomPublic:
	case roomPrivate:
		if !c.IncludePrivate {
			return false
		}
	default:
		return false
	}
	if r.ParentID != "" {
		return false
	}
	if len(c.IncludeChannels) > 0 && !matchAny(c.IncludeChannels, r.Name) {
		return false
	}
	return !matchAny(c.ExcludeChannels, r.Name)
}

// Validate validates the plugin configuration without calling Rocket.Chat.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// userRef is the part of a user Rocket.Chat embeds in rooms and messages that the plugin reads: an ID and a display name. Usernames and email addresses in the same answers are never decoded.
type userRef struct {
	ID   string `json:"_id"`
	Name string `json:"name"`
}

// me is the bot user. Its username is read only so the trigger can tell a mention of the bot; its email addresses are never decoded.
type me struct {
	ID       string `json:"_id"`
	Username string `json:"username"`
}

// room is one channel or private group, with the fields the plugin keeps. Member lists and message counts are never read.
type room struct {
	ID          string   `json:"_id"`
	Name        string   `json:"name"`
	FName       string   `json:"fname"`
	Type        string   `json:"t"`
	Topic       string   `json:"topic"`
	Description string   `json:"description"`
	ReadOnly    bool     `json:"ro"`
	Archived    bool     `json:"archived"`
	TeamID      string   `json:"teamId"`
	TeamMain    bool     `json:"teamMain"`
	ParentID    string   `json:"prid"`
	Created     string   `json:"ts"`
	Creator     *userRef `json:"u"`
}

func (r *room) label() string { return "#" + r.Name }

// team is one team the bot is in.
type team struct {
	ID        string `json:"_id"`
	Name      string `json:"name"`
	Type      int    `json:"type"`
	CreatedAt string `json:"createdAt"`
	RoomID    string `json:"roomId"`
}

func (t *team) private() bool { return t.Type == 1 }

// server is what one call of the plugin learnt about the workspace and the bot.
type server struct {
	c       *client
	me      me
	name    string
	siteURL string
	host    string
	version string
}

// connect reads the bot's identity and the workspace's name, address and version.
func (s *Source) connect(ctx context.Context, config *Config) (*server, error) {
	sv := &server{c: s.client(config), siteURL: config.URL}
	if err := sv.c.get(ctx, "/v1/me", nil, &sv.me); err != nil {
		return nil, fmt.Errorf("reading the Rocket.Chat bot user: %w", err)
	}
	var settings struct {
		Settings []struct {
			ID    string `json:"_id"`
			Value any    `json:"value"`
		} `json:"settings"`
	}
	if err := sv.c.get(ctx, "/v1/settings.public", url.Values{"_id": {"Site_Name,Site_Url"}}, &settings); err != nil {
		return nil, fmt.Errorf("reading the Rocket.Chat workspace's settings: %w", err)
	}
	for _, st := range settings.Settings {
		v, _ := st.Value.(string)
		switch st.ID {
		case "Site_Name":
			sv.name = oneLine(v)
		case "Site_Url":
			if b, err := baseURL(v); v != "" && err == nil {
				sv.siteURL = b
			}
		}
	}
	u, _ := url.Parse(sv.siteURL) // baseURL checked it
	sv.host = strings.ToLower(u.Host)
	if sv.name == "" {
		sv.name = sv.host
	}
	var info struct {
		Version string `json:"version"`
		Info    struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := sv.c.get(ctx, "/info", nil, &info); err != nil {
		return nil, fmt.Errorf("reading the Rocket.Chat version: %w", err)
	}
	v := info.Info.Version
	if v == "" {
		v = info.Version
	}
	sv.version = majorMinor(v)
	return sv, nil
}

// majorMinor keeps the major and minor parts of a version, the most Rocket.Chat tells a user who is not an administrator, so every token reports the same.
func majorMinor(v string) string {
	parts := strings.SplitN(oneLine(v), ".", 3)
	if len(parts) < 2 {
		return oneLine(v)
	}
	return parts[0] + "." + parts[1]
}

// pages reads every page of a Rocket.Chat list endpoint, whose answer holds the items under key and the total.
func pages[T any](ctx context.Context, c *client, path, key string) ([]T, error) {
	var out []T
	for page := 0; page < maxListPages; page++ {
		var raw map[string]json.RawMessage
		q := url.Values{"count": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(len(out))}}
		if err := c.get(ctx, path, q, &raw); err != nil {
			return nil, err
		}
		var items []T
		var total int
		if err := json.Unmarshal(raw[key], &items); err != nil && raw[key] != nil {
			return nil, fmt.Errorf("decoding %s: %w", path, err)
		}
		if t, ok := raw["total"]; ok {
			if err := json.Unmarshal(t, &total); err != nil {
				return nil, fmt.Errorf("decoding %s: %w", path, err)
			}
		}
		out = append(out, items...)
		if len(items) == 0 || len(out) >= total {
			return out, nil
		}
	}
	return nil, fmt.Errorf("listing %s: more than %d pages", path, maxListPages)
}

// rooms lists the public channels and, when asked, the private groups the bot belongs to, archived ones included, sorted by name.
func (sv *server) rooms(ctx context.Context, private bool) ([]room, error) {
	out, err := pages[room](ctx, sv.c, "/v1/channels.list.joined", "channels")
	if err != nil {
		return nil, fmt.Errorf("listing the bot's Rocket.Chat channels: %w", err)
	}
	if private {
		groups, err := pages[room](ctx, sv.c, "/v1/groups.list", "groups")
		if err != nil {
			return nil, fmt.Errorf("listing the bot's Rocket.Chat private groups: %w", err)
		}
		out = append(out, groups...)
	}
	slices.SortFunc(out, func(a, b room) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

// teams lists the teams the bot is in, sorted by name.
func (sv *server) teams(ctx context.Context) ([]team, error) {
	out, err := pages[team](ctx, sv.c, "/v1/teams.list", "teams")
	if err != nil {
		return nil, fmt.Errorf("listing the bot's Rocket.Chat teams: %w", err)
	}
	slices.SortFunc(out, func(a, b team) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

func (sv *server) roomURL(r *room) string {
	kind := "channel"
	if r.Type == roomPrivate {
		kind = "group"
	}
	return sv.siteURL + "/" + kind + "/" + url.PathEscape(r.Name)
}

func (sv *server) workspaceMRN(config *Config) string {
	return config.AssetMRN(workspaceType, provider, sv.host)
}

func (sv *server) teamMRN(config *Config, id string) string {
	return config.AssetMRN(teamType, provider, sv.host, id)
}

func (sv *server) channelMRN(config *Config, id string) string {
	return config.AssetMRN(channelType, provider, sv.host, id)
}

// timestamp turns a Rocket.Chat date into UTC RFC 3339, or "" when it is not one.
func timestamp(s string) string {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// Discover catalogues the workspace, its teams and the channels the bot belongs to. It reads the team and room lists only, never a message.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	sv, err := s.connect(ctx, config)
	if err != nil {
		return nil, err
	}
	teams, err := sv.teams(ctx)
	if err != nil {
		return nil, err
	}
	// Private teams' main rooms are private groups, so they are listed whenever a private team may be kept.
	rooms, err := sv.rooms(ctx, config.IncludePrivate)
	if err != nil {
		return nil, err
	}
	mainRooms := map[string]*room{}
	for i := range rooms {
		if rooms[i].TeamMain {
			mainRooms[rooms[i].ID] = &rooms[i]
		}
	}

	result := &pluginsdk.DiscoveryResult{}
	wsMRN := sv.workspaceMRN(config)
	wsMeta := map[string]any{"name": sv.name, "host": sv.host, "url": sv.siteURL}
	if sv.version != "" {
		wsMeta["version"] = sv.version
	}
	result.Assets = append(result.Assets, asset(config, workspaceType, sv.name, wsMRN, "", sv.siteURL, wsMeta))

	keptTeams := map[string]*team{}
	skippedTeams := map[string]bool{}
	teamMRNs := map[string]string{}
	for i := range teams {
		t := &teams[i]
		if t.private() && !config.IncludePrivate {
			skippedTeams[t.ID] = true
			continue
		}
		keptTeams[t.ID] = t
		mrn := sv.teamMRN(config, t.ID)
		teamMRNs[t.ID] = mrn
		meta := map[string]any{"team_id": t.ID, "name": t.Name, "private": t.private()}
		if c := timestamp(t.CreatedAt); c != "" {
			meta["created_at"] = c
		}
		name, description, link := t.Name, "", ""
		if mr := mainRooms[t.RoomID]; mr != nil {
			link = sv.roomURL(mr)
			meta["url"] = link
			if f := oneLine(mr.FName); f != "" {
				name = f
			}
			if v := capText(oneLine(mr.Topic), maxTextBytes); v != "" {
				meta["topic"] = v
			}
			if v := capText(oneLine(mr.Description), maxTextBytes); v != "" {
				meta["description"] = v
				description = v
			}
			if mr.Creator != nil {
				if n := oneLine(mr.Creator.Name); n != "" {
					meta["created_by"] = n
				}
			}
		}
		result.Assets = append(result.Assets, asset(config, teamType, name, mrn, description, link, meta))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: wsMRN, Target: mrn, Type: "CONTAINS"})
	}

	channels := 0
	for i := range rooms {
		r := &rooms[i]
		if r.TeamMain || skippedTeams[r.TeamID] || !config.keep(r) || (r.Archived && config.SkipArchived) {
			continue
		}
		link := sv.roomURL(r)
		meta := map[string]any{
			"channel_id": r.ID,
			"name":       r.Name,
			"private":    r.Type == roomPrivate,
			"read_only":  r.ReadOnly,
			"archived":   r.Archived,
			"url":        link,
		}
		parent := wsMRN
		if t := keptTeams[r.TeamID]; t != nil {
			meta["team"] = t.Name
			parent = teamMRNs[t.ID]
		}
		if v := capText(oneLine(r.Topic), maxTextBytes); v != "" {
			meta["topic"] = v
		}
		description := capText(oneLine(r.Description), maxTextBytes)
		if description != "" {
			meta["description"] = description
		}
		if r.Creator != nil {
			if n := oneLine(r.Creator.Name); n != "" {
				meta["created_by"] = n
			}
		}
		if c := timestamp(r.Created); c != "" {
			meta["created_at"] = c
		}
		name := oneLine(r.FName)
		if name == "" {
			name = r.Name
		}
		mrn := sv.channelMRN(config, r.ID)
		result.Assets = append(result.Assets, asset(config, channelType, name, mrn, description, link, meta))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: parent, Target: mrn, Type: "CONTAINS"})
		channels++
	}
	log.Info().Int("teams", len(keptTeams)).Int("channels", channels).Msg("Rocket.Chat discovery completed")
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
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Rocket.Chat", Icon: "rocketchat", URL: link}}
	}
	return a
}
