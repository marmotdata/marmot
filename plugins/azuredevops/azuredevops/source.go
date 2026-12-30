// Package azuredevops catalogues the projects of an Azure DevOps Services organisation: their Git repositories, pipelines, environments, wikis, open pull requests and, when asked, classic release pipelines and artifact feeds, with lineage from repositories into pipelines and from pipelines into environments. Its tools read files, pull requests, work items and pipeline runs, and propose changes through pull requests on the repositories a runner allows; its triggers report failed pipeline runs and newly tagged work items and pull requests.
package azuredevops

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider        = "Azure DevOps"
	projectType     = "Project"
	repositoryType  = "Repository"
	pipelineType    = "Pipeline"
	releaseType     = "Release Pipeline"
	environmentType = "Environment"
	feedType        = "Feed"
	wikiType        = "Wiki"
	pageType        = "Page"
	pullRequestType = "Pull Request"

	defaultMaxWikiPages = 200
	maxMaxWikiPages     = 2000
)

var (
	// orgPattern is Azure DevOps' rule for organisation names, so a value that passes can only name one.
	orgPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,48}[A-Za-z0-9]?$`)
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Config for the Azure DevOps plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`
	pluginsdk.Federation `json:",inline"`

	Organization string `json:"organization" label:"Organization" description:"The Azure DevOps organization, as in dev.azure.com/<organization>." validate:"required"`
	// Token and the service principal fields are asked for only without a connection: connected, Marmot sets Token to an Entra ID access token before every run.
	Token string `json:"token,omitempty" label:"Personal access token" description:"A personal access token with read access to code, build, release, packaging, wiki and work items. Leave it empty to use the AZURE_DEVOPS_EXT_PAT environment variable where the pipeline runs." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Azure DevOps" stores. It is not a credential: Marmot trades it for an Entra ID access token and sets Token. The plugin never sends it anywhere and refuses to run with a Connection but no Token.
	Connection   string `json:"connection,omitempty" label:"Azure DevOps connection" description:"Set by Marmot when the pipeline is connected with Connect to Azure DevOps. Marmot exchanges it for a short-lived token before each run." hidden:"true" sensitive:"true"`
	TenantID     string `json:"tenant_id,omitempty" group:"Authentication" label:"Tenant ID" description:"Entra tenant of the service principal or managed identity to sign in as, instead of a personal access token." show_when:"connection:unset"`
	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Client ID" description:"Application (client) ID of the service principal or managed identity. Without a client secret, Marmot's identity token is presented through a federated credential." show_when:"connection:unset"`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" label:"Client secret" description:"Client secret of the service principal." sensitive:"true" show_when:"connection:unset"`
	// MarmotURL is the Marmot instance's public root URL, which Marmot sets on every call. Pull requests and comments link to it.
	MarmotURL string `json:"marmot_url,omitempty" label:"Marmot URL" description:"Set by Marmot: the public root URL of the Marmot instance, which pull requests and comments link to" hidden:"true"`

	Projects []string `json:"projects,omitempty" description:"Only discover these projects, by name. Leave empty to discover every project the credential can read. Everyone who can view assets in Marmot sees what this account can read, so choose one that sees only what everyone may."`

	IncludeReadme            bool `json:"include_readme" group:"What to include" label:"README as documentation" description:"Attach each repository's README to it as documentation." default:"true"`
	IncludePipelines         bool `json:"include_pipelines" group:"What to include" label:"Pipelines" description:"Discover YAML and classic build pipelines." default:"true"`
	IncludePipelineResources bool `json:"include_pipeline_resources" group:"What to include" label:"Repositories pipelines check out" description:"Read each YAML pipeline's file for the repositories it declares as resources." default:"true" show_when:"include_pipelines:true"`
	IncludeEnvironments      bool `json:"include_environments" group:"What to include" label:"Environments" description:"Discover environments, linked to the pipelines that recently deployed to them." default:"true"`
	IncludeWikis             bool `json:"include_wikis" group:"What to include" label:"Wikis" description:"Discover wikis and their pages, with each page's content as documentation." default:"true"`
	IncludePullRequests      bool `json:"include_pull_requests" group:"What to include" label:"Pull requests" description:"Discover active pull requests." default:"true"`
	IncludeReleases          bool `json:"include_releases" group:"What to include" label:"Classic release pipelines" description:"Discover classic release pipelines. Needs read access to releases." default:"false"`
	IncludeFeeds             bool `json:"include_feeds" group:"What to include" label:"Artifact feeds" description:"Discover Azure Artifacts feeds. Needs read access to packaging." default:"false"`
	MaxWikiPages             int  `json:"max_wiki_pages,omitempty" group:"Advanced" label:"Pages per wiki" description:"The most pages catalogued from one wiki, from 1 to 2000." default:"200"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"What only some may see" description:"Also catalogue repositories and wikis that only some of their project's people may read, and open them in read tools. Everyone who can view assets in Marmot then sees them." default:"false"`

	// Tools bounds what tools may change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
organization: "contoso"
token: "${AZURE_DEVOPS_EXT_PAT}"
projects:
  - "Retail"
tags:
  - "azure-devops"
`

// boolDefaults are the switches that default to true; each is set only when its key is absent (R-PLUGIN-3).
var boolDefaults = []string{"include_readme", "include_pipelines", "include_pipeline_resources", "include_environments", "include_wikis", "include_pull_requests"}

func (c *Config) boolField(key string) *bool {
	switch key {
	case "include_readme":
		return &c.IncludeReadme
	case "include_pipelines":
		return &c.IncludePipelines
	case "include_pipeline_resources":
		return &c.IncludePipelineResources
	case "include_environments":
		return &c.IncludeEnvironments
	case "include_wikis":
		return &c.IncludeWikis
	case "include_pull_requests":
		return &c.IncludePullRequests
	}
	return nil
}

func invalid(field, msg string) error {
	return fmt.Errorf("%s: %s", field, msg)
}

// loadConfig decodes, defaults and checks a raw config without calling Azure DevOps. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	for _, key := range boolDefaults {
		if _, ok := raw[key]; !ok {
			*config.boolField(key) = true
		}
	}
	if config.MaxWikiPages == 0 {
		config.MaxWikiPages = defaultMaxWikiPages
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !orgPattern.MatchString(config.Organization) {
		return nil, invalid("organization", fmt.Sprintf("%q is not an Azure DevOps organization name", config.Organization))
	}
	if config.MaxWikiPages < 1 || config.MaxWikiPages > maxMaxWikiPages {
		return nil, invalid("max_wiki_pages", fmt.Sprintf("must be between 1 and %d", maxMaxWikiPages))
	}
	for _, p := range config.Projects {
		if !validName(p) {
			return nil, invalid("projects", fmt.Sprintf("%q is not a project name", p))
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// validName holds a project or repository name to characters Azure DevOps allows, and refuses one that could change a URL's path.
func validName(s string) bool {
	if s == "" || len(s) > 256 || s == "." || s == ".." {
		return false
	}
	return !strings.ContainsAny(s, "/\\?#%&*:<>|\"\x00\r\n\t")
}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "azuredevops",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Azure DevOps",
		Description:   "Discover projects, Git repositories, pipelines, environments, wikis and pull requests from Azure DevOps, with lineage from repositories to pipelines and environments",
		Icon:          "azuredevops",
		Category:      "source-control",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Azure DevOps project metadata fields"),
			pluginsdk.AssetSchemaOf(RepositoryFields{}, repositoryType, "Azure Repos repository metadata fields"),
			pluginsdk.AssetSchemaOf(PipelineFields{}, pipelineType, "Azure Pipelines pipeline metadata fields"),
			pluginsdk.AssetSchemaOf(ReleaseFields{}, releaseType, "Classic release pipeline metadata fields"),
			pluginsdk.AssetSchemaOf(EnvironmentFields{}, environmentType, "Azure Pipelines environment metadata fields"),
			pluginsdk.AssetSchemaOf(FeedFields{}, feedType, "Azure Artifacts feed metadata fields"),
			pluginsdk.AssetSchemaOf(WikiFields{}, wikiType, "Azure DevOps wiki metadata fields"),
			pluginsdk.AssetSchemaOf(PageFields{}, pageType, "Azure DevOps wiki page metadata fields"),
			pluginsdk.AssetSchemaOf(PullRequestFields{}, pullRequestType, "Azure Repos pull request metadata fields"),
		},
	}
}

// signInMethods are a personal access token, a service principal's client secret, and Marmot's identity presented to Entra ID through a federated credential.
func signInMethods() []pluginsdk.SignInMethod {
	marmot := pluginsdk.AzureIdentitySignInAt("")
	marmot.Federation.Trust = append(marmot.Federation.Trust, pluginsdk.TrustStep{
		Title: "Add the identity to the organization",
		Text:  "In Organization settings > Users, add the service principal or managed identity with Basic access and grant it read access to the projects.",
	})
	return []pluginsdk.SignInMethod{
		{
			ID: "token", Label: "Personal access token", Description: "Paste a personal access token.",
			Fields: []string{"token"},
		},
		{
			ID: "service_principal", Label: "Service principal", Description: "Sign in as a service principal with a client secret.",
			Fields: []string{"tenant_id", "client_id", "client_secret"}, Required: []string{"tenant_id", "client_id", "client_secret"},
		},
		marmot,
	}
}

// Source implements the Azure DevOps plugin.
type Source struct {
	// ep replaces the Azure DevOps and Entra ID addresses. Only tests set it, to point at a fake.
	ep *endpoints
	// env replaces the process environment. Only tests set it.
	env map[string]string
	// now is the clock; nil is the real one.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) endpoints() endpoints {
	if s.ep != nil {
		return *s.ep
	}
	return defaultEndpoints()
}

func (s *Source) getenv(key string) string {
	if s.env != nil {
		return s.env[key]
	}
	return os.Getenv(key)
}

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Validate validates the plugin configuration without calling Azure DevOps, and binds a federated config to Entra ID's audience.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	if err := config.validateAuth(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	auth, err := s.authorizer(ctx, config, pluginsdk.HTTPClient(ctx))
	if err != nil {
		return nil, err
	}
	return newClient(pluginsdk.HTTPClient(ctx), s.endpoints(), config.Organization, auth, userAgent), nil
}

// Discover catalogues the organisation. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal (R-PLUGIN-8).
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	if err := config.validateAuth(raw); err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-azuredevops")
	if err != nil {
		return nil, err
	}

	projects, err := c.listProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Azure DevOps projects: %w", err)
	}
	projects, err = selectProjects(projects, config.Projects)
	if err != nil {
		return nil, err
	}

	b := newBuilder(config)
	if err := b.readAllLimits(ctx, c, projects); err != nil {
		return nil, err
	}
	for i := range projects {
		if err := b.discoverProject(ctx, c, &projects[i]); err != nil {
			return nil, err
		}
	}
	if config.IncludeFeeds {
		// Feeds scoped to the organisation rather than a project.
		feeds, err := c.listFeeds(ctx, "")
		if err != nil {
			return nil, fmt.Errorf("listing Azure DevOps feeds: %w", err)
		}
		for i := range feeds {
			if feeds[i].Project == nil {
				b.addFeed(nil, &feeds[i])
			}
		}
	}
	b.resolveLineage()
	if len(b.left) > 0 {
		log.Info().Int("items", len(b.left)).Msg("Left out repositories and wikis that only some of their project's people may read")
		b.letGo(ctx)
	}
	return b.result, nil
}

// selectProjects keeps the projects the config names, in the order Azure DevOps lists them, and fails for a name it does not list, so a typo or a lost permission never reads as an empty project.
func selectProjects(all []project, want []string) ([]project, error) {
	slices.SortFunc(all, func(a, b project) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	if len(want) == 0 {
		return all, nil
	}
	var out []project
	for _, name := range want {
		i := slices.IndexFunc(all, func(p project) bool { return strings.EqualFold(p.Name, name) })
		if i < 0 {
			return nil, fmt.Errorf("project %q is not in organization or the credential cannot read it", name)
		}
		if !slices.ContainsFunc(out, func(p project) bool { return p.ID == all[i].ID }) {
			out = append(out, all[i])
		}
	}
	return out, nil
}
