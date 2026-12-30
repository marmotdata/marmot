// Package mediawiki catalogues a MediaWiki wiki through its Action API: the wiki, its namespaces, its categories and the pages in the namespaces a pipeline names, with each page's text as documentation. Namespaces hold their pages, categories their pages and subcategories, and pages reference the pages and GitHub or GitLab repositories they link to. It offers typed tools to read, search and edit pages in the namespaces or categories a runner allows, and a trigger for changed pages.
package mediawiki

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

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "MediaWiki"
	// defaultMaxPages bounds one run, so a wiki the size of Wikipedia cannot page forever.
	defaultMaxPages = 10000
	// maxContentBytes caps the page text kept as documentation, as the Notion and Outline plugins do.
	maxContentBytes = 128 << 10
	// maxDescription caps a page's description.
	maxDescription = 1000
	userAgentBase  = "marmot-plugin-mediawiki/1 (+https://github.com/marmotdata/marmot)"
)

// Namespaces never read: user pages and their talk pages, and the virtual Special and Media namespaces.
const (
	nsMedia    = -2
	nsSpecial  = -1
	nsMain     = 0
	nsUser     = 2
	nsUserTalk = 3
	nsCategory = 14
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "mediawiki",
		MarmotVersion: ">=0.17.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "MediaWiki",
		Description:   "Discover namespaces, categories and pages from a MediaWiki wiki, with page text as documentation",
		Icon:          "mediawiki",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// A namespace's pages are read 50 at a time with their text.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WikiFields{}, wikiType, "MediaWiki site metadata fields"),
			pluginsdk.AssetSchemaOf(NamespaceFields{}, namespaceType, "MediaWiki namespace metadata fields"),
			pluginsdk.AssetSchemaOf(CategoryFields{}, categoryType, "MediaWiki category metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "MediaWiki page metadata fields"),
		},
	}
}

// namespaceIDs is a list of namespace IDs, given as numbers or as strings of digits.
type namespaceIDs []int

// UnmarshalJSON takes numbers and numeric strings alike, since a form sends strings and YAML numbers.
func (n *namespaceIDs) UnmarshalJSON(raw []byte) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return errors.New("namespaces must be a list of namespace IDs")
	}
	out := make(namespaceIDs, 0, len(items))
	for _, item := range items {
		var v any
		if err := json.Unmarshal(item, &v); err != nil {
			return err
		}
		var id int
		switch x := v.(type) {
		case float64:
			if x != float64(int(x)) {
				return fmt.Errorf("%v is not a namespace ID", x)
			}
			id = int(x)
		case string:
			i, err := strconv.Atoi(strings.TrimSpace(x))
			if err != nil {
				return fmt.Errorf("%q is not a namespace ID", x)
			}
			id = i
		default:
			return fmt.Errorf("%v is not a namespace ID", v)
		}
		out = append(out, id)
	}
	*n = out
	return nil
}

// Config for the MediaWiki plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	URL string `json:"url" label:"API endpoint" description:"The address of the wiki's api.php, such as https://en.wikipedia.org/w/api.php." validate:"required"`

	Username    string `json:"username,omitempty" group:"Authentication" label:"Bot username" description:"The login name of a bot password from Special:BotPasswords, such as MarmotBot@marmot. Leave empty to read a public wiki anonymously."`
	BotPassword string `json:"bot_password,omitempty" group:"Authentication" label:"Bot password" description:"The password Special:BotPasswords generated for the bot username." sensitive:"true"`
	AccessToken string `json:"access_token,omitempty" group:"Authentication" label:"OAuth access token" description:"An access token from an owner-only OAuth 2.0 consumer registered on the wiki, used instead of a bot password." sensitive:"true"`

	Namespaces namespaceIDs `json:"namespaces,omitempty" group:"Discovery" label:"Namespaces" description:"IDs of the namespaces whose pages to catalog, such as 0 for the main namespace and 4 for project pages. User namespaces are never read, and talk namespaces only when listed." default:"[0]"`

	IncludeContent bool `json:"include_content" group:"Discovery" label:"Page text as documentation" description:"Attach each page's text, converted to Markdown, to it as documentation." default:"true"`
	IncludeLinks   bool `json:"include_links" group:"Discovery" label:"Links between pages" description:"Draw a REFERENCES edge from a page to each catalogued page and each GitHub or GitLab repository it links to." default:"true"`
	IncludeEditors bool `json:"include_editors" group:"Discovery" label:"Last editors" description:"Record the username of the account that last edited each page." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"Discovery" label:"Content only some may see" description:"Also catalog the pages the account can read but not everyone may. Everyone who can view assets in Marmot then sees them, and the tools read them."`

	MaxPages    int               `json:"max_pages,omitempty" group:"Advanced" label:"Most pages" description:"Stop after this many pages in one run." default:"10000" validate:"omitempty,min=1,max=500000"`
	GitHubHosts []string          `json:"github_hosts,omitempty" group:"Advanced" label:"GitHub hosts" description:"Hosts whose repository links point at GitHub repositories. Add a GitHub Enterprise Server host here." default:"[\"github.com\"]"`
	GitLabHosts []string          `json:"gitlab_hosts,omitempty" group:"Advanced" label:"GitLab hosts" description:"Hosts whose repository links point at GitLab projects. Add a GitLab Self-Managed host here." default:"[\"gitlab.com\"]"`
	RepoZones   map[string]string `json:"repo_zones,omitempty" group:"Advanced" label:"Repository zones" description:"Marmot zone of the GitHub or GitLab pipeline that catalogs each host's repositories, as host to zone."`

	// Tools bounds what tools may read and change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the pages tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds the pages the plugin's tools may read and change, on top of what the account may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Namespaces namespaceIDs `json:"namespaces,omitempty" description:"IDs of the namespaces whose pages tools may read, search and edit. User namespaces are never allowed. Empty allows only pages in the categories listed"`
	Categories []string     `json:"categories,omitempty" description:"Categories whose pages tools may read, search and edit, without the namespace prefix. Talk pages need their namespace listed. Empty allows only pages in the namespaces listed, and nothing when both lists are empty"`
}

// Example configuration for the plugin
var _ = `
url: "https://wiki.example.com/w/api.php"
username: "MarmotBot@marmot"
bot_password: "${MEDIAWIKI_BOT_PASSWORD}"
namespaces: [0, 4]
tags:
  - "wiki"
`

// Source implements the MediaWiki plugin.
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

// forbiddenNamespace says why a namespace is never read, or "".
func forbiddenNamespace(id int) string {
	switch {
	case id == nsUser || id == nsUserTalk:
		return "user pages are never read"
	case id < 0:
		return "virtual namespaces hold no pages"
	}
	return ""
}

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"include_content": &config.IncludeContent,
		"include_links":   &config.IncludeLinks,
		"include_editors": &config.IncludeEditors,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if _, ok := rawConfig["namespaces"]; !ok || len(config.Namespaces) == 0 {
		config.Namespaces = namespaceIDs{nsMain}
	}
	if _, ok := rawConfig["github_hosts"]; !ok {
		config.GitHubHosts = []string{"github.com"}
	}
	if _, ok := rawConfig["gitlab_hosts"]; !ok {
		config.GitLabHosts = []string{"gitlab.com"}
	}
	if config.MaxPages == 0 {
		config.MaxPages = defaultMaxPages
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	endpoint, err := apiEndpoint(config.URL)
	if err != nil {
		return nil, fieldError("url", err.Error())
	}
	config.URL = endpoint
	config.Username = strings.TrimSpace(config.Username)
	switch {
	case config.Username != "" && config.BotPassword == "":
		return nil, fieldError("bot_password", "set the bot password for "+config.Username)
	case config.Username == "" && config.BotPassword != "":
		return nil, fieldError("username", "set the bot username the bot password belongs to")
	case config.Username != "" && config.AccessToken != "":
		return nil, fieldError("access_token", "use a bot password or an OAuth access token, not both")
	}
	config.Namespaces = dedupe(config.Namespaces)
	for _, id := range config.Namespaces {
		if why := forbiddenNamespace(id); why != "" {
			return nil, fieldError("namespaces", fmt.Sprintf("namespace %d cannot be catalogued: %s", id, why))
		}
		if id == nsCategory {
			return nil, fieldError("namespaces", "namespace 14 holds categories, which are catalogued with the pages in them")
		}
	}
	config.Tools.Namespaces = dedupe(config.Tools.Namespaces)
	for _, id := range config.Tools.Namespaces {
		if why := forbiddenNamespace(id); why != "" {
			return nil, fieldError("tools.namespaces", fmt.Sprintf("namespace %d cannot be allowed: %s", id, why))
		}
	}
	for i, c := range config.Tools.Categories {
		name := normalizeTitle(c)
		if name == "" || strings.ContainsAny(name, "#<>[]{}|") {
			return nil, fieldError("tools.categories", fmt.Sprintf("%q is not a category name", c))
		}
		config.Tools.Categories[i] = name
	}
	return config, nil
}

func dedupe(ids namespaceIDs) namespaceIDs {
	out := namespaceIDs{}
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// apiEndpoint checks a configured api.php address and returns it without a query or fragment.
func apiEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("%q is not an http or https address", raw)
	}
	if !strings.HasSuffix(u.Path, "/api.php") {
		return "", fmt.Errorf("%q is not the address of an api.php, such as https://en.wikipedia.org/w/api.php", raw)
	}
	return u.Scheme + "://" + u.Host + u.Path, nil
}

// credentials is how the client signs in, if at all.
type credentials struct {
	username, botPassword, accessToken string
}

func (s *Source) client(config *Config, userAgent string) *client {
	c := newClient(config.URL, userAgent, credentials{username: config.Username, botPassword: config.BotPassword, accessToken: config.AccessToken})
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

// Discover catalogues the wiki, its configured namespaces, their pages and the categories those pages are in. Any request the wiki refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	w := &wiki{config: config, client: s.client(config, userAgentBase)}
	if w.limits, err = s.limits(ctx, config, w.client); err != nil {
		return nil, err
	}
	if err := w.read(ctx); err != nil {
		return nil, err
	}
	result := w.build()
	if len(w.left) > 0 {
		log.Info().Int("items", len(w.left)).Msg("Left out pages that only some people may see")
	}
	if w.limits != nil && w.limits.untold != "" {
		log.Warn().Msg("The wiki does not say who may read its pages, so search and assistants leave their texts closed. " + w.limits.untold)
	}
	w.letGo(ctx, result)
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("MediaWiki discovery completed")
	return result, nil
}
