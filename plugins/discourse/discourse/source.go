// Package discourse catalogues a Discourse forum through its REST API: categories and their subcategories, tags and tag groups, groups, and the topics worth keeping as knowledge (wiki topics, pinned and banner topics, and every topic in the categories a pipeline names), with each topic's first post as documentation. Replies and private messages are never read. It offers typed tools to search, create, tag and reply to topics in the categories a runner allows, and a trigger for new topics.
package discourse

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Discourse"
	// defaultMaxTopics bounds one run, so a forum with a very large wiki cannot page forever.
	defaultMaxTopics = 5000
	// defaultMaxMembers caps the members listed per group.
	defaultMaxMembers = 50
	// maxContentBytes caps the first post kept as documentation, as the Notion and MediaWiki plugins do.
	maxContentBytes = 128 << 10
	// maxDescription caps an asset's description.
	maxDescription = 1000
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "discourse",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Discourse",
		Description:   "Discover categories, tags, groups and wiki or pinned topics from a Discourse forum, with each topic's first post as documentation",
		Icon:          "discourse",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// Each catalogued topic is read on its own.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CategoryFields{}, categoryType, "Discourse category metadata fields"),
			pluginsdk.AssetSchemaOf(TagFields{}, tagType, "Discourse tag metadata fields"),
			pluginsdk.AssetSchemaOf(TagGroupFields{}, tagGroupType, "Discourse tag group metadata fields"),
			pluginsdk.AssetSchemaOf(GroupFields{}, groupType, "Discourse group metadata fields"),
			pluginsdk.AssetSchemaOf(TopicFields{}, topicType, "Discourse topic metadata fields"),
		},
	}
}

// Config for the Discourse plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	URL string `json:"url" label:"Forum URL" description:"The forum's address, such as https://forum.example.com." validate:"required"`

	APIKey      string `json:"api_key,omitempty" group:"Authentication" label:"API key" description:"An API key from the forum's admin API settings. A read-only key is enough for discovery. Leave empty to read a public forum anonymously." sensitive:"true"`
	APIUsername string `json:"api_username,omitempty" group:"Authentication" label:"API username" description:"The username the API key acts as. Needed for a key that may act as any user, and leave it empty for a key granted to one user."`

	TopicCategories  []string `json:"topic_categories,omitempty" group:"Discovery" label:"Topic categories" description:"Categories whose topics are all catalogued, by slug, or as parent/child for a subcategory. Wiki, pinned and banner topics are catalogued from every category."`
	TopicTags        []string `json:"topic_tags,omitempty" group:"Discovery" label:"Topic tags" description:"Catalogue a topic from the topic categories only when it has one of these tags. Leave empty for every topic."`
	WikiTopics       bool     `json:"wiki_topics" group:"Discovery" label:"Wiki topics" description:"Catalogue every topic whose first post is a wiki post." default:"true"`
	PinnedTopics     bool     `json:"pinned_topics" group:"Discovery" label:"Pinned and banner topics" description:"Catalogue topics pinned in a category or site-wide, and the site's banner topic." default:"true"`
	RestrictedTopics bool     `json:"restricted_topics" group:"Discovery" label:"Restricted categories" description:"Also catalogue the categories only some groups may read, with their topics." default:"false"`
	IncludeContent   bool     `json:"include_content" group:"Discovery" label:"First post as documentation" description:"Attach each topic's first post, converted to Markdown, to it as documentation." default:"true"`
	IncludeLinks     bool     `json:"include_links" group:"Discovery" label:"Links between topics" description:"Draw a REFERENCES edge from a topic to each catalogued topic its first post links to." default:"true"`
	IncludeTags      bool     `json:"include_tags" group:"Discovery" label:"Tags and tag groups" description:"Catalogue the forum's tags and tag groups. Reading tag groups needs a staff account's key." default:"true"`
	IncludeGroups    bool     `json:"include_groups" group:"Discovery" label:"Groups" description:"Catalogue the forum's groups, apart from the automatic ones such as trust levels." default:"true"`
	GroupMembers     bool     `json:"group_members" group:"Discovery" label:"Group members" description:"Record the display names of each group's members." default:"false"`

	MaxGroupMembers int `json:"max_group_members,omitempty" group:"Advanced" label:"Most members per group" description:"List at most this many members of each group." default:"50" validate:"omitempty,min=1,max=1000"`
	MaxTopics       int `json:"max_topics,omitempty" group:"Advanced" label:"Most topics" description:"Stop after this many topics in one run." default:"5000" validate:"omitempty,min=1,max=100000"`

	// Tools bounds what tools may read and change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the categories tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds the topics the plugin's tools may read and change, on top of what the API key may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Categories []string `json:"categories,omitempty" description:"Categories whose topics tools may search, create, tag and reply to, by slug or as parent/child. Empty allows nothing"`
}

// Example configuration for the plugin
var _ = `
url: "https://forum.example.com"
api_key: "${DISCOURSE_API_KEY}"
api_username: "system"
topic_categories: ["handbook"]
tags:
  - "forum"
`

// Source implements the Discourse plugin.
type Source struct {
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
	// noSleep skips retry waits in tests.
	noSleep bool
}

var _ pluginsdk.Source = (*Source)(nil)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// categoryRefPattern is a category named by slug, or by its parent's slug and its own.
var categoryRefPattern = regexp.MustCompile(`^[\p{Ll}\p{Lo}\p{N}_-]{1,100}(/[\p{Ll}\p{Lo}\p{N}_-]{1,100})?$`)

// tagPattern is a tag name as Discourse stores it, lowercased.
var tagPattern = regexp.MustCompile(`^[^\s,/#?&%<>"'\x60]{1,100}$`)

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"wiki_topics":     &config.WikiTopics,
		"pinned_topics":   &config.PinnedTopics,
		"include_content": &config.IncludeContent,
		"include_links":   &config.IncludeLinks,
		"include_tags":    &config.IncludeTags,
		"include_groups":  &config.IncludeGroups,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxTopics == 0 {
		config.MaxTopics = defaultMaxTopics
	}
	if config.MaxGroupMembers == 0 {
		config.MaxGroupMembers = defaultMaxMembers
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := forumURL(config.URL)
	if err != nil {
		return nil, fieldError("url", err.Error())
	}
	config.URL = base.String()
	config.APIKey = strings.TrimSpace(config.APIKey)
	config.APIUsername = strings.TrimSpace(config.APIUsername)
	if config.APIKey == "" && config.APIUsername != "" {
		return nil, fieldError("api_key", "set the API key the username belongs to")
	}
	for field, refs := range map[string][]string{"topic_categories": config.TopicCategories, "tools.categories": config.Tools.Categories} {
		for i, r := range refs {
			r = strings.ToLower(strings.TrimSpace(r))
			if !categoryRefPattern.MatchString(r) {
				return nil, fieldError(field, fmt.Sprintf("%q is not a category slug, or parent/child slugs", refs[i]))
			}
			refs[i] = r
		}
	}
	for i, t := range config.TopicTags {
		t = strings.ToLower(strings.TrimSpace(t))
		if !tagPattern.MatchString(t) {
			return nil, fieldError("topic_tags", fmt.Sprintf("%q is not a tag name", config.TopicTags[i]))
		}
		config.TopicTags[i] = t
	}
	return config, nil
}

// forumURL checks a configured forum address and returns it without a query, fragment or trailing slash.
func forumURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return nil, fmt.Errorf("%q is not an http or https address", raw)
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

func (s *Source) client(config *Config) *client {
	base, _ := forumURL(config.URL) // checked by parseConfig
	c := newClient(base, config.APIKey, config.APIUsername)
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c
}

// Validate checks a raw config without calling the forum.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the forum's categories, tags, tag groups, groups and chosen topics. Any request the forum refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	f := newForum(config, s.client(config))
	if err := f.read(ctx); err != nil {
		return nil, err
	}
	result := f.build()
	// A tag holds topics too, so those are named beside their categories.
	left := f.left
	for i := range f.categories {
		if !f.catalogued(&f.categories[i]) {
			left = append(left, leftOut{f.mrn(categoryType, strconv.FormatInt(f.categories[i].ID, 10)), categoryType})
		}
	}
	letGo(ctx, result, left)
	if f.leftOut > 0 {
		log.Info().Int("items", f.leftOut).Msg("Left out categories, topics, tags and tag groups that Discourse does not say everyone may see")
	}
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("Discourse discovery completed")
	return result, nil
}
