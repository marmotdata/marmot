// Package atlassian catalogues an Atlassian Cloud site: Jira projects and
// their issues, and Confluence spaces and their pages, with descriptions
// and page content as documentation.
//
// Jira and Confluence are one plugin because they are one site behind
// one sign-in: a single Atlassian connection, cloud id and credential
// reach both, and a team that keeps its runbooks in Confluence tracks the
// work in Jira on the same site. Each product can be turned off.
//
// Its tools read, search, create and work Jira issues and write draft
// Confluence pages, only in the projects and spaces a runner allows, and
// its triggers report issues created or moved to another status in
// watched projects.
package atlassian

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. A page or issue that only some may view, or of which nothing is known, is left out before. Of the rest it gets it in a space or project that Atlassian says everybody may see, or anywhere when the pipeline says include_limited.
	openStatistic = "marmot.text.open"
	// closedReason is the metadata field that says why a text isn't marked.
	closedReason  = "text_closed_reason"
	closedSpace   = "Confluence does not say that everyone may see the space. Use an account that sees only what everyone may and turn on include_limited."
	closedProject = "Jira does not say that everyone may see the project, which it tells only the project's administrators. Use an account that sees only what everyone may and turn on include_limited."
)

const (
	jiraProvider       = "Jira"
	confluenceProvider = "Confluence"

	projectType = "Project"
	issueType   = "Issue"
	spaceType   = "Space"
	pageType    = "Page"

	defaultMaxIssues = 1000
	defaultMaxPages  = 2000
	// maxDocBytes caps a description or page kept as documentation.
	maxDocBytes = 128 << 10
)

var (
	// projectKeyPattern is Jira's project key rule, so a key can be put
	// into JQL without escaping.
	projectKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,254}$`)
	spaceKeyPattern   = regexp.MustCompile(`^~?[A-Za-z0-9_-]{1,255}$`)
)

// Config for the Atlassian plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	SiteURL string `json:"site_url,omitempty" label:"Site" description:"Your Atlassian site, such as https://acme.atlassian.net. A connected pipeline that reaches a single site can leave it empty."`
	// Email and Token are asked for only without a connection: connected,
	// Marmot sets Token to an OAuth access token before every run.
	Email string `json:"email,omitempty" label:"Email" description:"The email address of the Atlassian account the API token belongs to." show_when:"connection:unset"`
	Token string `json:"token,omitempty" label:"API token" description:"An API token for that account, created in your Atlassian account's security settings. Everyone who can view assets in Marmot can see what is read with it, so use an account that sees only what everyone may." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Atlassian" stores. It is not a
	// credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Atlassian connection" description:"Set by Marmot when the pipeline is connected to Atlassian." hidden:"true" sensitive:"true"`

	IncludeJira         bool     `json:"include_jira" group:"What to include" label:"Jira projects and issues" description:"Catalogue Jira projects and their issues." default:"true"`
	Projects            []string `json:"projects,omitempty" group:"What to include" label:"Jira projects" description:"Only catalogue these projects, by key such as ENG. Leave empty for every project you can browse." show_when:"include_jira:true"`
	IncludeIssues       bool     `json:"include_issues" group:"What to include" label:"Issues" description:"Catalogue open issues: those not in a done status." default:"true" show_when:"include_jira:true"`
	IncludeClosedIssues bool     `json:"include_closed_issues" group:"What to include" label:"Done issues" description:"Catalogue issues in a done status as well." default:"false" show_when:"include_issues:true"`
	IncludeConfluence   bool     `json:"include_confluence" group:"What to include" label:"Confluence spaces and pages" description:"Catalogue Confluence spaces and their pages." default:"true"`
	Spaces              []string `json:"spaces,omitempty" group:"What to include" label:"Confluence spaces" description:"Only catalogue these spaces, by key such as ENG. Leave empty for every space you can view." show_when:"include_confluence:true"`
	IncludePersonal     bool     `json:"include_personal_spaces" group:"What to include" label:"Personal spaces" description:"Catalogue people's personal spaces as well." default:"false" show_when:"include_confluence:true"`
	IncludeContent      bool     `json:"include_content" group:"What to include" label:"Content as documentation" description:"Attach issue descriptions and page content to them as documentation." default:"true"`
	IncludeLimited      bool     `json:"include_limited" group:"What to include" label:"Texts of unknown access" description:"Open the texts to search and assistants although Atlassian does not say who may see them. Turn it on when the account sees only what everyone may." default:"false" show_when:"include_content:true"`

	MaxIssues int `json:"max_issues_per_project,omitempty" group:"Advanced" label:"Most issues per project" description:"Stop reading a project's issues after this many, most recently updated first." default:"1000" validate:"omitempty,min=1,max=100000"`
	MaxPages  int `json:"max_pages_per_space,omitempty" group:"Advanced" label:"Most pages per space" description:"Stop reading a space's pages after this many." default:"2000" validate:"omitempty,min=1,max=100000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner. Discovery never uses these settings."`
}

// Example configuration for the plugin
var _ = `
site_url: "https://acme.atlassian.net"
email: "catalog@acme.com"
token: "${ATLASSIAN_API_TOKEN}"
projects:
  - "ENG"
spaces:
  - "ENG"
tags:
  - "atlassian"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:                           "atlassian",
		MarmotVersion:                ">=0.17.0",
		IdentityScope:                pluginsdk.IdentityScopeAccount,
		Name:                         "Atlassian",
		Description:                  "Discover Jira projects and issues, and Confluence spaces and pages, from an Atlassian Cloud site",
		Icon:                         "atlassian",
		Category:                     "knowledge",
		Status:                       "experimental",
		Features:                     []string{"Assets", "Lineage", "Documentation", "Tools", "Triggers", "Unread Parts"},
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Jira project metadata fields"),
			pluginsdk.AssetSchemaOf(IssueFields{}, issueType, "Jira issue metadata fields"),
			pluginsdk.AssetSchemaOf(SpaceFields{}, spaceType, "Confluence space metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "Confluence page metadata fields"),
		},
	}
}

// Source implements the Atlassian plugin.
type Source struct {
	// gatewayURL replaces https://api.atlassian.com in tests.
	gatewayURL string
	// now replaces time.Now in tests of the triggers.
	now func() time.Time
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
	if config.SiteURL != "" {
		site, err := parseSiteURL(config.SiteURL)
		if err != nil {
			return nil, err
		}
		config.SiteURL = site
	}
	for _, k := range config.Projects {
		if !projectKeyPattern.MatchString(k) {
			return nil, fmt.Errorf("projects: %q is not a Jira project key", k)
		}
	}
	for _, k := range config.Spaces {
		if !spaceKeyPattern.MatchString(k) {
			return nil, fmt.Errorf("spaces: %q is not a Confluence space key", k)
		}
	}
	if config.Email != "" && config.SiteURL == "" {
		return nil, errors.New("site_url is required with an email and API token")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	if !config.IncludeJira && !config.IncludeConfluence {
		return nil, errors.New("nothing to catalogue: turn on Jira, Confluence or both")
	}
	if config.MaxIssues == 0 {
		config.MaxIssues = defaultMaxIssues
	}
	if config.MaxPages == 0 {
		config.MaxPages = defaultMaxPages
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Atlassian, which this Marmot cannot use; set an email and API token instead")

// newSiteClient picks how to call the site. A connected pipeline's token,
// or a token without an email, is an OAuth access token used through the
// gateway; an email and API token call the site directly.
func (s *Source) newSiteClient(ctx context.Context, config *Config) (*client, error) {
	switch {
	case config.Token == "" && config.Connection != "":
		return nil, errConnectionNotExchanged
	case config.Token == "":
		return nil, errors.New("no Atlassian credential: set an email and API token, or connect the pipeline to Atlassian")
	case config.Connection == "" && config.Email != "":
		return &client{
			auth:       basicAuth(config.Email, config.Token),
			jira:       config.SiteURL,
			confluence: config.SiteURL,
			site:       config.SiteURL,
			http:       newHTTPClient(),
			sleep:      sleepContext,
		}, nil
	}
	return gatewayClient(ctx, s.gatewayURL, config.Token, config.SiteURL)
}

// Validate validates the plugin configuration without calling Atlassian.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the site's Jira projects and Confluence spaces.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newSiteClient(ctx, config)
	if err != nil {
		return nil, err
	}
	b := &builder{config: config, client: c, host: hostOf(c.site), result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, groups: map[string]bool{}}

	if config.IncludeJira {
		if err := b.jira(ctx); err != nil {
			return nil, err
		}
	}
	if config.IncludeConfluence {
		if err := b.confluence(ctx); err != nil {
			return nil, err
		}
	}

	b.nameEmptyProduct()
	letGo(ctx, b.result, b.left)

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Atlassian discovery completed")
	return b.result, nil
}

func hostOf(site string) string {
	_, host, _ := strings.Cut(site, "://")
	return host
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config *Config
	client *client
	// host is the site's host name, the first level of every MRN, so two
	// sites never share an asset.
	host   string
	result *pluginsdk.DiscoveryResult
	// noProjects and noSpaces say that the site had none to read for a pipeline that reads them all.
	noProjects, noSpaces bool
	seen                 map[string]bool
	// left holds what only some people may see.
	left []leftOut
	// groups says which of the Confluence groups asked about holds every user, by their IDs, and groupsRefused that the login may not read groups.
	groups        map[string]bool
	groupsRefused bool
}

func (b *builder) add(provider, assetType, name, mrn, description, link string, metadata map[string]any, labels []string) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	tags := pluginsdk.InterpolateTags(b.config.Tags, metadata)
	for _, l := range labels {
		if !slices.Contains(tags, l) {
			tags = append(tags, l)
		}
	}
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      tags,
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: provider, Icon: strings.ToLower(provider), URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func (b *builder) contains(parent, child string) {
	if parent != "" && parent != child {
		b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: parent, Target: child, Type: "CONTAINS"})
	}
}

// document attaches a text to an asset, whose metadata say so when the text stays closed. open says that everybody may see the space or project it is in.
func (b *builder) document(provider, mrn, markdown string, metadata map[string]any, open bool) {
	if !b.config.IncludeContent || strings.TrimSpace(markdown) == "" {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(markdown, maxDocBytes), Source: provider,
	})
	if open {
		b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
		return
	}
	if provider == jiraProvider {
		metadata[closedReason] = closedProject
	} else {
		metadata[closedReason] = closedSpace
	}
}

func setOwner(metadata map[string]any, name string) {
	if name == "" {
		return
	}
	metadata["owner"] = name
	metadata["owners"] = []string{name}
}

// oneLine keeps a title on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
