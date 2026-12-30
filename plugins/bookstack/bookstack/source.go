// Package bookstack catalogues a BookStack wiki through its REST API: shelves, books, chapters and pages, with each page's Markdown, or its HTML converted to Markdown, as documentation. Containment draws CONTAINS edges and links between pages draw REFERENCES edges. Page revisions, comments, the audit log, users and roles are never read, and people appear only as display names. It offers typed tools to search, read, update and create pages in the books a runner allows, and a trigger for page updates.
package bookstack

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "BookStack"
	// defaultMaxPages bounds one run, so a very large wiki cannot read forever.
	defaultMaxPages = 10000
	// maxContentBytes caps the page text kept as documentation, as the Notion and MediaWiki plugins do.
	maxContentBytes = 128 << 10
	// maxDescription caps an asset's description.
	maxDescription = 1000
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "bookstack",
		MarmotVersion: ">=0.17.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "BookStack",
		Description:   "Discover shelves, books, chapters and pages from a BookStack wiki, with each page's text as documentation",
		Icon:          "bookstack",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// Each catalogued page is read on its own.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ShelfFields{}, shelfType, "BookStack shelf metadata fields"),
			pluginsdk.AssetSchemaOf(BookFields{}, bookType, "BookStack book metadata fields"),
			pluginsdk.AssetSchemaOf(ChapterFields{}, chapterType, "BookStack chapter metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "BookStack page metadata fields"),
		},
	}
}

// Config for the BookStack plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	URL string `json:"url" label:"BookStack URL" description:"The wiki's address, such as https://wiki.example.com." validate:"required"`

	TokenID     string `json:"token_id" group:"Authentication" label:"Token ID" description:"The ID of an API token, from the API Tokens section of a user's profile. The account's role needs permission to manage the permissions of all content, so that content only some may see can be left out." validate:"required"`
	TokenSecret string `json:"token_secret" group:"Authentication" label:"Token secret" description:"The secret shown once when the API token was created." validate:"required" sensitive:"true"`

	Books            []string `json:"books,omitempty" group:"Discovery" label:"Books" description:"Catalogue only these books, by slug, and the shelves holding them. Leave empty for every book the token's user can see."`
	IncludeShelves   bool     `json:"include_shelves" group:"Discovery" label:"Shelves" description:"Catalogue shelves and the books on them." default:"true"`
	IncludeContent   bool     `json:"include_content" group:"Discovery" label:"Page text as documentation" description:"Attach each page's Markdown, or its HTML converted to Markdown, to it as documentation." default:"true"`
	IncludeLinks     bool     `json:"include_links" group:"Discovery" label:"Links between pages" description:"Draw a REFERENCES edge from a page to each catalogued page it links to." default:"true"`
	IncludeDrafts    bool     `json:"include_drafts" group:"Discovery" label:"Drafts" description:"Also catalogue unpublished draft pages. BookStack shows a draft only to the person who wrote it, so these are the token's user's own drafts." default:"false"`
	IncludeTemplates bool     `json:"include_templates" group:"Discovery" label:"Templates" description:"Also catalogue pages marked as templates." default:"false"`
	IncludeLimited   bool     `json:"include_limited" group:"Discovery" label:"Content only some may see" description:"Also catalogue shelves, books, chapters and pages that only some of the wiki's people may see, and let the tools read them. Everyone who can view assets in Marmot then sees them too." default:"false"`

	MaxPages int `json:"max_pages,omitempty" group:"Advanced" label:"Most pages" description:"Stop after this many pages in one run." default:"10000" validate:"omitempty,min=1,max=1000000"`

	// Tools bounds what tools may read and change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the books tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds the pages the plugin's tools may read and change, on top of what the token's user may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Books []string `json:"books,omitempty" description:"Books whose pages tools may search, read, update and create, by slug. Empty allows nothing"`
}

// Example configuration for the plugin
var _ = `
url: "https://wiki.example.com"
token_id: "${BOOKSTACK_TOKEN_ID}"
token_secret: "${BOOKSTACK_TOKEN_SECRET}"
books: ["engineering-handbook"]
tags:
  - "wiki"
`

// Source implements the BookStack plugin.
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

// slugPattern is a book slug as BookStack makes one: lowercase letters, digits and hyphens.
var slugPattern = regexp.MustCompile(`^[\p{Ll}\p{Lo}\p{N}_-]{1,255}$`)

// tokenIDPattern is a BookStack token ID: BookStack makes 32 random letters and digits.
var tokenIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"include_shelves": &config.IncludeShelves,
		"include_content": &config.IncludeContent,
		"include_links":   &config.IncludeLinks,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxPages == 0 {
		config.MaxPages = defaultMaxPages
	}
	config.TokenID = strings.TrimSpace(config.TokenID)
	config.TokenSecret = strings.TrimSpace(config.TokenSecret)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := wikiURL(config.URL)
	if err != nil {
		return nil, fieldError("url", err.Error())
	}
	config.URL = base.String()
	if !tokenIDPattern.MatchString(config.TokenID) {
		return nil, fieldError("token_id", "a token ID holds only letters, digits, hyphens and underscores")
	}
	if strings.ContainsAny(config.TokenSecret, ":\r\n") {
		return nil, fieldError("token_secret", "a token secret holds no colon or line break")
	}
	for field, slugs := range map[string][]string{"books": config.Books, "tools.books": config.Tools.Books} {
		for i, s := range slugs {
			s = strings.ToLower(strings.TrimSpace(s))
			if !slugPattern.MatchString(s) {
				return nil, fieldError(field, fmt.Sprintf("%q is not a book slug", slugs[i]))
			}
			slugs[i] = s
		}
	}
	return config, nil
}

// wikiURL checks a configured wiki address and returns it without a query, fragment or trailing slash.
func wikiURL(raw string) (*url.URL, error) {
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
	base, _ := wikiURL(config.URL) // checked by parseConfig
	c := newClient(base, config.TokenID, config.TokenSecret)
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c
}

// Validate checks a raw config without calling the wiki.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the wiki's shelves, books, chapters and pages. Any request the wiki refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	w := newWiki(config, s.client(config))
	if err := w.read(ctx); err != nil {
		return nil, err
	}
	result := w.build()
	if n := len(w.left); n > 0 {
		log.Info().Int("items", n).Msg("Left out shelves, books, chapters and pages that only some people may see")
		letGo(ctx, result, append(w.left, w.pastMax()...))
	}
	if n := len(w.unknown); n > 0 {
		log.Warn().Int("items", n).Msg("BookStack does not say that every role may see some shelves, books, chapters and pages, so search and assistants leave their texts closed. The metadata of each page says what opens it")
	}
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("BookStack discovery completed")
	return result, nil
}
