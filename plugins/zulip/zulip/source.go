// Package zulip catalogues a Zulip organization and its channels, and lets Marmot tasks post messages and reports to channels a runner allows. Discovery never reads a message, a direct message, a member list or an email address: it lists the channels the bot is subscribed to, and the tools post, and delete what they posted.
package zulip

import (
	"context"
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
	provider         = "Zulip"
	organizationType = "Organization"
	channelType      = "Channel"

	// maxDescriptionBytes caps a channel description in metadata.
	maxDescriptionBytes = 500
)

// Config for the Zulip plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL    string `json:"url" label:"Organization URL" description:"The address of your Zulip organization, such as https://acme.zulipchat.com." validate:"required"`
	Email  string `json:"email" label:"Bot email" description:"The bot's email address, shown with its API key under Personal settings, Bots." validate:"required"`
	APIKey string `json:"api_key" label:"API key" description:"The bot's API key. The plugin sees the channels the bot is subscribed to." sensitive:"true" validate:"required"`

	IncludeChannels []string `json:"include_channels,omitempty" group:"What to include" label:"Channels to include" description:"Only catalogue channels whose name matches one of these patterns, such as sales or team-*. Leave empty for every channel."`
	ExcludeChannels []string `json:"exclude_channels,omitempty" group:"What to include" label:"Channels to skip" description:"Skip channels whose name matches one of these patterns, such as off-topic or *-social."`
	IncludePrivate  bool     `json:"include_private" group:"What to include" label:"Private channels" description:"Catalogue the private channels the bot is subscribed to as well. Their names and descriptions are visible to anyone who can read the catalogue." default:"false"`
	SkipArchived    bool     `json:"skip_archived" group:"What to include" label:"Skip archived channels" description:"Leave archived channels out of the catalogue." default:"true"`

	// Tools bounds where tools may post. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which channels tools may post to. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds where the tools may post, on top of what the bot may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Channels []string `json:"channels,omitempty" label:"Channels" description:"Channels the tools may post to, as #name, or glob patterns such as #alerts-*. Empty allows none. Deleting a message the tools posted needs no entry."`
}

// Example configuration for the plugin
var _ = `
url: "https://acme.zulipchat.com"
email: "marmot-bot@acme.zulipchat.com"
api_key: "${ZULIP_API_KEY}"
include_private: true
tags:
  - "zulip"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "zulip",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Zulip",
		Description:   "Discover a Zulip organization's channels, and let tasks post messages and reports to them",
		Icon:          "zulip",
		Category:      "communication",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(OrganizationFields{}, organizationType, "Zulip organization metadata fields"),
			pluginsdk.AssetSchemaOf(ChannelFields{}, channelType, "Zulip channel metadata fields"),
		},
	}
}

// Source implements the Zulip plugin.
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
	c := newClient(config.URL, config.Email, config.APIKey)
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
	config.Email = strings.TrimSpace(config.Email)
	if !strings.Contains(config.Email, "@") {
		return nil, fieldError("email", "is not an email address")
	}
	for _, p := range append(slices.Clone(config.IncludeChannels), config.ExcludeChannels...) {
		if strings.TrimSpace(p) == "" {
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

// baseURL checks the configured organization address and returns it without a trailing slash or /api/v1.
func baseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an http or https address", raw)
	}
	p := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api/v1")
	return u.Scheme + "://" + u.Host + strings.TrimRight(p, "/"), nil
}

// globMatch matches a channel name against a pattern in which * stands for any run of characters and ? for one, without regard to case. Zulip channel names may hold spaces and slashes, so path.Match does not fit.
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

// keep reports whether the pipeline's channel settings keep a channel. Archived channels are left to the caller.
func (c *Config) keep(ch *subscription) bool {
	if ch.InviteOnly && !c.IncludePrivate {
		return false
	}
	match := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(p string) bool {
			return globMatch(strings.TrimPrefix(strings.TrimSpace(p), "#"), ch.Name)
		})
	}
	if len(c.IncludeChannels) > 0 && !match(c.IncludeChannels) {
		return false
	}
	return !match(c.ExcludeChannels)
}

// Validate validates the plugin configuration without calling Zulip.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// user is the part of a Zulip user the plugin reads: an ID and a display name. Email addresses in the same answers are never decoded.
type user struct {
	UserID   int64  `json:"user_id"`
	FullName string `json:"full_name"`
}

// subscription is one channel the bot is subscribed to, with the fields the plugin keeps. The subscriber list is never asked for.
type subscription struct {
	StreamID    int64  `json:"stream_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	DateCreated int64  `json:"date_created"`
	CreatorID   *int64 `json:"creator_id"`
	InviteOnly  bool   `json:"invite_only"`
	WebPublic   bool   `json:"is_web_public"`
	Archived    bool   `json:"is_archived"`
}

// server is what one call of the plugin learnt about the organization and the bot.
type server struct {
	c        *client
	me       user
	realm    string
	realmURL string
	host     string
}

// connect reads the organization's name and address and the bot's identity.
func (s *Source) connect(ctx context.Context, config *Config) (*server, error) {
	sv := &server{c: s.client(config), realmURL: config.URL}
	var settings struct {
		RealmName string `json:"realm_name"`
		RealmURL  string `json:"realm_url"`
		RealmURI  string `json:"realm_uri"`
	}
	if err := sv.c.get(ctx, "/server_settings", nil, &settings); err != nil {
		return nil, fmt.Errorf("reading the Zulip organization's settings: %w", err)
	}
	for _, u := range []string{settings.RealmURL, settings.RealmURI} {
		if b, err := baseURL(u); u != "" && err == nil {
			sv.realmURL = b
			break
		}
	}
	u, _ := url.Parse(sv.realmURL) // baseURL checked it
	sv.host = strings.ToLower(u.Host)
	sv.realm = oneLine(settings.RealmName)
	if sv.realm == "" {
		sv.realm = sv.host
	}
	if err := sv.c.get(ctx, "/users/me", nil, &sv.me); err != nil {
		return nil, fmt.Errorf("reading the Zulip bot account: %w", err)
	}
	return sv, nil
}

// subscriptions lists the channels the bot is subscribed to, archived ones included, sorted by name.
func (sv *server) subscriptions(ctx context.Context) ([]subscription, error) {
	var out struct {
		Subscriptions []subscription `json:"subscriptions"`
	}
	if err := sv.c.get(ctx, "/users/me/subscriptions", url.Values{"include_subscribers": {"false"}}, &out); err != nil {
		return nil, fmt.Errorf("listing the bot's Zulip channels: %w", err)
	}
	slices.SortFunc(out.Subscriptions, func(a, b subscription) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out.Subscriptions, nil
}

// userName looks one person up by ID, for their display name only.
func (sv *server) userName(ctx context.Context, id int64) (string, error) {
	var out struct {
		User user `json:"user"`
	}
	if err := sv.c.get(ctx, "/users/"+strconv.FormatInt(id, 10), nil, &out); err != nil {
		return "", err
	}
	return oneLine(out.User.FullName), nil
}

// channelURL is a channel's address in the Zulip web app, encoded the way Zulip encodes it: the ID, a dash and the name with spaces as dashes, with percent signs written as dots.
func (sv *server) channelURL(ch *subscription) string {
	slug := strconv.FormatInt(ch.StreamID, 10) + "-" + strings.ReplaceAll(ch.Name, " ", "-")
	enc := strings.NewReplacer("%", ".", "(", ".28", ")", ".29", ".", ".2E").Replace(url.PathEscape(slug))
	return sv.realmURL + "/#narrow/channel/" + enc
}

func (sv *server) orgMRN(config *Config) string {
	return config.AssetMRN(organizationType, provider, sv.host)
}

func (sv *server) channelMRN(config *Config, id int64) string {
	return config.AssetMRN(channelType, provider, sv.host, strconv.FormatInt(id, 10))
}

// Discover catalogues the organization and the channels the bot is subscribed to. It reads the channel list only, never a message.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	sv, err := s.connect(ctx, config)
	if err != nil {
		return nil, err
	}
	subs, err := sv.subscriptions(ctx)
	if err != nil {
		return nil, err
	}
	var chans []subscription
	names := map[int64]string{}
	for _, ch := range subs {
		if !config.keep(&ch) || (ch.Archived && config.SkipArchived) {
			continue
		}
		chans = append(chans, ch)
		if ch.CreatorID != nil {
			names[*ch.CreatorID] = ""
		}
	}
	ids := make([]int64, 0, len(names))
	for id := range names {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		n, err := sv.userName(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("looking up a channel creator: %w", err)
		}
		names[id] = n
	}

	result := &pluginsdk.DiscoveryResult{}
	orgMRN := sv.orgMRN(config)
	orgMeta := map[string]any{"name": sv.realm, "host": sv.host, "url": sv.realmURL}
	result.Assets = append(result.Assets, asset(config, organizationType, sv.realm, orgMRN, "", sv.realmURL, orgMeta))
	for i := range chans {
		ch := &chans[i]
		link := sv.channelURL(ch)
		meta := map[string]any{
			"channel_id":   ch.StreamID,
			"name":         ch.Name,
			"organization": sv.realm,
			"private":      ch.InviteOnly,
			"web_public":   ch.WebPublic,
			"archived":     ch.Archived,
			"url":          link,
		}
		description := capText(oneLine(ch.Description), maxDescriptionBytes)
		if description != "" {
			meta["description"] = description
		}
		if ch.CreatorID != nil && names[*ch.CreatorID] != "" {
			meta["created_by"] = names[*ch.CreatorID]
		}
		if ch.DateCreated > 0 {
			meta["created_at"] = time.Unix(ch.DateCreated, 0).UTC().Format(time.RFC3339)
		}
		mrn := sv.channelMRN(config, ch.StreamID)
		result.Assets = append(result.Assets, asset(config, channelType, oneLine(ch.Name), mrn, description, link, meta))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: orgMRN, Target: mrn, Type: "CONTAINS"})
	}
	log.Info().Int("channels", len(chans)).Msg("Zulip discovery completed")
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
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Zulip", Icon: "zulip", URL: link}}
	}
	return a
}
