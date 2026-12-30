// Package wikijs catalogues a Wiki.js 2 wiki through its GraphQL API: the wiki, the folders its page paths make and its pages, with each page's text as documentation. The wiki contains its top-level folders and pages, each folder its subfolders and pages, and a page references the pages it links to. Unpublished and private pages are left out unless a pipeline asks for them, and people appear only as the display names of a page's author and creator. Its tools search, read, update and create pages under the paths a runner allows, and its trigger reports pages updated under watched paths.
package wikijs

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
	// provider is the name catalogued assets carry.
	provider = "Wiki.js"
	// mrnProvider is the provider part of every MRN, the plugin's ID, so MRNs hold no dot.
	mrnProvider = "WikiJS"

	wikiType   = "Wiki"
	folderType = "Folder"
	pageType   = "Page"

	containsEdge   = "CONTAINS"
	referencesEdge = "REFERENCES"

	// defaultMaxPages bounds one run, so a huge wiki cannot read forever.
	defaultMaxPages = 10000
	// maxContentBytes caps the page text kept as documentation, as the Notion, GitBook and MediaWiki plugins do.
	maxContentBytes = 128 << 10
	// maxDescription caps an asset's description.
	maxDescription = 1000
	// maxConfigListSize bounds every list in the config.
	maxConfigListSize = 500
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "wikijs",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Wiki.js",
		Description:   "Discover the folders and pages of a Wiki.js wiki, with page text as documentation and links between pages",
		Icon:          "wikijs",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		// Pages are read in batches with their text, so a large wiki takes a while.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WikiFields{}, wikiType, "Wiki.js wiki metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Wiki.js folder metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "Wiki.js page metadata fields"),
		},
	}
}

// Config for the Wiki.js plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL    string `json:"url" label:"Wiki URL" description:"The wiki's address, such as https://wiki.example.com." validate:"required"`
	APIKey string `json:"api_key" label:"API key" description:"A Wiki.js API key, created under Administration, API access. The plugin sees what the key's group may see." sensitive:"true" validate:"required"`

	Locales []string `json:"locales,omitempty" group:"Discovery" label:"Locales" description:"Only catalog pages in these locales, such as en. Empty catalogs every locale."`
	Paths   []string `json:"paths,omitempty" group:"Discovery" label:"Paths" description:"Only catalog pages at or under these paths, such as engineering/runbooks. Empty catalogs the whole wiki."`

	IncludeContent     bool `json:"include_content" group:"What to include" label:"Page text as documentation" description:"Attach each page's text to it as documentation, with HTML pages converted to Markdown." default:"true"`
	IncludeLinks       bool `json:"include_links" group:"What to include" label:"Links between pages" description:"Draw a REFERENCES edge from a page to each catalogued page it links to." default:"true"`
	IncludeAuthors     bool `json:"include_authors" group:"What to include" label:"Author names" description:"Record the display names of each page's last editor and creator. Email addresses are never read." default:"true"`
	IncludeUnpublished bool `json:"include_unpublished" group:"What to include" label:"Unpublished pages" description:"Also catalog pages that are not published." default:"false"`
	IncludePrivate     bool `json:"include_private" group:"What to include" label:"Private pages" description:"Also catalog pages marked private." default:"false"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Content only some may see" description:"Also catalog the pages that only some of the wiki's people may see. Everyone who can view assets in Marmot then sees them, and the tools read them. Unpublished and private pages have settings of their own."`

	MaxPages int `json:"max_pages,omitempty" group:"Advanced" label:"Most pages" description:"Stop after this many pages in one run." default:"10000" validate:"omitempty,min=1,max=200000"`

	// Tools bounds what tools may read and change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the paths tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the plugin's tools may touch, on top of what the API key may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Paths      []string `json:"paths,omitempty" label:"Paths to read" description:"Paths at or under which tools may search and read pages, such as engineering. Empty allows none"`
	WritePaths []string `json:"write_paths,omitempty" label:"Paths to change" description:"Paths at or under which tools may update and create pages. Empty allows none"`
}

// Example configuration for the plugin
var _ = `
url: "https://wiki.example.com"
api_key: "${WIKIJS_API_KEY}"
paths:
  - "engineering"
tags:
  - "wiki"
`

// Source implements the Wiki.js plugin.
type Source struct {
	// noSleep skips retry waits in tests.
	noSleep bool
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
}

var _ pluginsdk.Source = (*Source)(nil)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

var (
	// localePattern is a Wiki.js locale code, such as en or pt-br.
	localePattern = regexp.MustCompile(`^[a-z]{2,3}(-[a-zA-Z]{2,4})?$`)
	// segmentChars are the characters a path segment may hold: Wiki.js refuses dots, spaces and backslashes in paths.
	segmentChars = `[^\s./\\?#%<>"'\x60]{1,100}`
	// pathChars is a page path: segments joined by slashes, without a leading or trailing slash. Its length is bounded where it is used.
	pathChars   = segmentChars + `(/` + segmentChars + `)*`
	pathPattern = regexp.MustCompile(`^` + pathChars + `$`)
)

// cleanPaths trims slashes from configured paths and checks each one.
func cleanPaths(field string, paths []string) ([]string, error) {
	if len(paths) > maxConfigListSize {
		return nil, fieldError(field, fmt.Sprintf("takes at most %d paths", maxConfigListSize))
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		c := strings.Trim(strings.TrimSpace(p), "/")
		if !pathPattern.MatchString(c) {
			return nil, fieldError(field, fmt.Sprintf("%q is not a page path", p))
		}
		out = append(out, c)
	}
	return out, nil
}

// underAny says whether path is one of prefixes or below one of them, segment by segment, so engineering covers engineering/runbooks but not engineering-old.
func underAny(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// loadConfig decodes a raw config, applies the defaults its tags document and checks it. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_content": &config.IncludeContent,
		"include_links":   &config.IncludeLinks,
		"include_authors": &config.IncludeAuthors,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxPages == 0 {
		config.MaxPages = defaultMaxPages
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := wikiURL(config.URL)
	if err != nil {
		return nil, fieldError("url", err.Error())
	}
	config.URL = base.String()
	config.APIKey = strings.TrimSpace(config.APIKey)
	if config.APIKey == "" {
		return nil, fieldError("api_key", "set a Wiki.js API key")
	}
	if len(config.Locales) > maxConfigListSize {
		return nil, fieldError("locales", fmt.Sprintf("takes at most %d locales", maxConfigListSize))
	}
	for i, l := range config.Locales {
		l = strings.TrimSpace(l)
		if !localePattern.MatchString(l) {
			return nil, fieldError("locales", fmt.Sprintf("%q is not a locale code", config.Locales[i]))
		}
		config.Locales[i] = l
	}
	if config.Paths, err = cleanPaths("paths", config.Paths); err != nil {
		return nil, err
	}
	if config.Tools.Paths, err = cleanPaths("tools.paths", config.Tools.Paths); err != nil {
		return nil, err
	}
	if config.Tools.WritePaths, err = cleanPaths("tools.write_paths", config.Tools.WritePaths); err != nil {
		return nil, err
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

func (c *Config) host() string {
	u, _ := url.Parse(c.URL) // checked by loadConfig
	return u.Host
}

// pageURL is a page's address in the wiki, with its locale, which Wiki.js accepts whether or not locale namespacing is on.
func (c *Config) pageURL(locale, path string) string {
	return c.URL + "/" + url.PathEscape(locale) + "/" + (&url.URL{Path: path}).EscapedPath()
}

func (s *Source) client(ctx context.Context, config *Config, userAgent string) *client {
	c := newClient(ctx, config.URL, config.APIKey, userAgent)
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c
}

// Validate checks a raw config without calling Wiki.js.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the wiki, its folders and its pages. Any request Wiki.js refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	r := &reader{config: config, client: s.client(ctx, config, userAgentBase)}
	if err := r.read(ctx); err != nil {
		return nil, err
	}
	result := r.build()
	if len(r.left) > 0 {
		pages := 0
		for _, l := range r.left {
			if l.assetType == pageType {
				pages++
			}
		}
		log.Info().Int("items", pages).Msg("Left out pages that only some people may see")
	}
	if r.limits != nil && r.limits.untold {
		log.Warn().Msg("Wiki.js does not say who may see its pages, so search and assistants leave their texts closed. The metadata of each page says what opens it")
	}
	letGo(ctx, result, r.left)
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("Wiki.js discovery completed")
	return result, nil
}
