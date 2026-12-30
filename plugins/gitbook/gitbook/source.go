// Package gitbook catalogues GitBook: the organizations a token belongs to, their collections, spaces and pages, with each page's text as documentation, and the sites that publish the spaces. Collections contain spaces, spaces their pages and pages the pages nested under them; a Git-synced space references the GitHub or GitLab repository it syncs with, and a page references the pages it links to. Its tools search and read pages and propose page changes as change requests in the spaces a runner allows, and its trigger reports new revisions of watched spaces.
package gitbook

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "GitBook"

	organizationType = "Organization"
	collectionType   = "Collection"
	spaceType        = "Space"
	pageType         = "Page"
	siteType         = "Site"

	containsEdge   = "CONTAINS"
	referencesEdge = "REFERENCES"

	// defaultMaxPages bounds one run, so a huge organization cannot page forever.
	defaultMaxPages = 10000
	// maxContentBytes caps the page text kept as documentation, as the Notion, Outline and Atlassian plugins do.
	maxContentBytes = 128 << 10
	// maxConfigListSize bounds every ID list in the config.
	maxConfigListSize = 500
	// maxMembers bounds the member names kept on an organization.
	maxMembers = 1000
)

// idPattern is the shape of a GitBook ID, as the API's EntityId schema gives it.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const idChars = `[A-Za-z0-9_-]{1,64}`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "gitbook",
		MarmotVersion: ">=0.17.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "GitBook",
		Description:   "Discover organizations, collections, spaces, pages and sites from GitBook, with page text as documentation and links from Git-synced spaces to their repositories",
		Icon:          "gitbook",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		// Each page's document is read on its own, so a large space takes a while.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(OrganizationFields{}, organizationType, "GitBook organization metadata fields"),
			pluginsdk.AssetSchemaOf(CollectionFields{}, collectionType, "GitBook collection metadata fields"),
			pluginsdk.AssetSchemaOf(SpaceFields{}, spaceType, "GitBook space metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "GitBook page metadata fields"),
			pluginsdk.AssetSchemaOf(SiteFields{}, siteType, "GitBook site metadata fields"),
		},
	}
}

// Config for the GitBook plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot signs in to GitBook through its OAuth authorization at https://oauth.gitbook.com and sets Token to an access token before every run.
	Token string `json:"token,omitempty" label:"Personal access token" description:"A GitBook personal access token, created under Settings, Developer settings. It reads what its owner can see. Everyone who can view assets in Marmot can see what is read with it, so use an account that sees only what everyone may." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to GitBook" stores. It is not a credential: Marmot trades it for an access token and sets Token. The plugin never sends it anywhere, and refuses to run with a Connection but no Token.
	Connection string `json:"connection,omitempty" label:"GitBook connection" description:"Set by Marmot when the pipeline is connected to GitBook." hidden:"true" sensitive:"true"`

	Organizations []string `json:"organizations,omitempty" label:"Organizations" description:"IDs of the GitBook organizations to catalog. Empty catalogs every organization the token belongs to."`
	Spaces        []string `json:"spaces,omitempty" label:"Spaces" description:"Only catalog these spaces, by ID. Empty catalogs every space in the organizations that all their members may open."`

	IncludeContent bool `json:"include_content" group:"What to include" label:"Page text as documentation" description:"Attach each page's text, converted to Markdown, to it as documentation." default:"true"`
	IncludeLinks   bool `json:"include_links" group:"What to include" label:"Links between pages" description:"Draw a REFERENCES edge from a page to each catalogued page it links to." default:"true"`
	IncludeSites   bool `json:"include_sites" group:"What to include" label:"Sites" description:"Catalog the organizations' published sites and link each to the spaces it publishes. Needs the site:read scope." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Content only some may see" description:"Also catalog the collections, spaces and sites that not every member may open, and open the texts of those GitBook does not tell about. Everyone who can view assets in Marmot then sees them." default:"false"`
	IncludeMembers bool `json:"include_members" group:"What to include" label:"Member names" description:"List the display names of each organization's members on the organization. Email addresses and roles are never read." default:"false"`

	RepositoryHosts map[string]string `json:"repository_hosts,omitempty" group:"Advanced" label:"Self-hosted repository hosts" description:"Hosts of self-hosted GitHub Enterprise or GitLab instances, as host to github or gitlab, so Git-synced spaces on them link to repositories. github.com and gitlab.com are known."`
	RepositoryZones map[string]string `json:"repository_zones,omitempty" group:"Advanced" label:"Repository zones" description:"Marmot zone of the GitHub or GitLab plugin that catalogs each repository host, as host to zone. Without an entry, repositories are linked with no zone."`

	MaxPages int `json:"max_pages,omitempty" group:"Advanced" label:"Most pages" description:"Stop after this many pages in one run." default:"10000" validate:"omitempty,min=1,max=200000"`

	// Tools bounds what tools may read and change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the plugin's tools may touch, on top of what the token may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Spaces        []string `json:"spaces,omitempty" label:"Spaces to read" description:"IDs of the spaces whose pages tools may search and read. Empty allows none"`
	ProposeSpaces []string `json:"propose_spaces,omitempty" label:"Spaces for change requests" description:"IDs of the spaces in which tools may open, close and reopen change requests. Empty allows none"`
}

// Example configuration for the plugin
var _ = `
token: "${GITBOOK_TOKEN}"
organizations:
  - "Hq2Lx7aBcDeFgHiJkLmN"
tags:
  - "gitbook"
`

// Source implements the GitBook plugin.
type Source struct {
	// baseURL replaces GitBook's API address. Only tests set it, to point at a fake.
	baseURL string
	// noSleep skips retry waits in tests.
	noSleep bool
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
}

var _ pluginsdk.Source = (*Source)(nil)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

func checkIDs(field string, ids []string) error {
	if len(ids) > maxConfigListSize {
		return fieldError(field, fmt.Sprintf("takes at most %d IDs", maxConfigListSize))
	}
	for _, id := range ids {
		if !idPattern.MatchString(id) {
			return fieldError(field, fmt.Sprintf("%q is not a GitBook ID", id))
		}
	}
	return nil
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
		"include_sites":   &config.IncludeSites,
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
	for field, ids := range map[string][]string{
		"organizations":        config.Organizations,
		"spaces":               config.Spaces,
		"tools.spaces":         config.Tools.Spaces,
		"tools.propose_spaces": config.Tools.ProposeSpaces,
	} {
		if err := checkIDs(field, ids); err != nil {
			return nil, err
		}
	}
	hosts := make(map[string]string, len(config.RepositoryHosts))
	for host, kind := range config.RepositoryHosts {
		k := strings.ToLower(strings.TrimSpace(kind))
		if k != "github" && k != "gitlab" {
			return nil, fieldError("repository_hosts", fmt.Sprintf("%q must map to github or gitlab, not %q", host, kind))
		}
		h := strings.ToLower(strings.TrimSpace(host))
		if h == "" || strings.ContainsAny(h, "/ ") {
			return nil, fieldError("repository_hosts", fmt.Sprintf("%q is not a host", host))
		}
		hosts[h] = k
	}
	config.RepositoryHosts = hosts
	zones := make(map[string]string, len(config.RepositoryZones))
	for host, zone := range config.RepositoryZones {
		zones[strings.ToLower(strings.TrimSpace(host))] = strings.TrimSpace(zone)
	}
	config.RepositoryZones = zones
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to GitBook, which this Marmot cannot use; set a personal access token instead")

// credential returns the token to call GitBook with. A connected pipeline carries both its connection and the access token Marmot set from it; a connection left with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", fieldError("token", "set a GitBook personal access token, or connect the pipeline to GitBook")
}

// client returns an API client signed in with the config's credential.
func (s *Source) client(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, s.baseURL, token, userAgent)
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c, nil
}

// Validate checks a raw config without calling GitBook.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the organizations, collections, spaces, pages and sites the token can read. Any request GitBook refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.client(ctx, config, "marmot-plugin-gitbook")
	if err != nil {
		return nil, err
	}
	r := &reader{config: config, client: c}
	if err := r.read(ctx); err != nil {
		return nil, err
	}
	result := r.build()
	sayWhoMaySee(result, config.IncludeLimited, func(mrn string) string {
		if r.openPages[mrn] {
			return ""
		}
		return closedReason
	})
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Int("documentation", len(result.Documentation)).Msg("GitBook discovery completed")
	return result, nil
}
