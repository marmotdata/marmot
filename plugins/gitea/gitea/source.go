// Package gitea catalogues the repositories of a Gitea or Forgejo organisation or user, with their branches, open pull requests, open issues, Actions workflows and packages, and offers typed reads and pull request and issue tools on them.
package gitea

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Gitea"

	organizationType = "Organization"
	repositoryType   = "Repository"
	branchType       = "Branch"
	pullRequestType  = "Pull Request"
	issueType        = "Issue"
	workflowType     = "Workflow"
	packageType      = "Package"

	branchesActive = "active"
	branchesAll    = "all"

	defaultBranchMaxAgeDays = 30
	maxBranchMaxAgeDays     = 3650

	// maxRepositories and maxChildren bound one run; a longer list fails the run rather than leave the rest out.
	maxRepositories = 10000
	maxChildren     = 5000
	maxPackages     = 20000
	// decidedFirst is how many of the most recently closed pull requests are read to find those Marmot opened.
	decidedFirst = 50
	// maxReadmeBytes and maxBodyBytes cap what is kept as documentation.
	maxReadmeBytes = 128 << 10
	maxBodyBytes   = 64 << 10
)

var (
	// ownerPattern and repoPattern are Gitea's own name rules, so a value that passes them can only name an account or repository.
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,39}$`)
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	topicPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,49}$`)
)

// Config for the Gitea plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// URL and Token are asked for only without a connection: connected, Marmot sets both from the connection before every run.
	URL   string `json:"url,omitempty" label:"Server URL" description:"Address of the Gitea or Forgejo server, such as https://git.example.com, or its API address ending in /api/v1. Plain http is accepted only for a server on this machine." show_when:"connection:unset"`
	Owner string `json:"owner" label:"Organisation or user" description:"The organisation or user whose repositories to discover, such as analytics." validate:"required"`
	Token string `json:"token,omitempty" label:"Access token" description:"A Gitea or Forgejo access token. Discovery needs the read:repository, read:issue, read:organization and read:user scopes, and read:package for packages." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Gitea" stores. It is not a credential: Marmot trades it for an OAuth access token and sets Token before each run. The plugin never sends it to Gitea, and refuses to run with a Connection but no Token.
	Connection string `json:"connection,omitempty" label:"Gitea connection" description:"Set by Marmot when the pipeline is connected to Gitea or Forgejo." hidden:"true" sensitive:"true"`

	Repositories []string `json:"repositories,omitempty" label:"Repositories" description:"Only discover these repositories, by name. Leave empty to discover all of them."`
	Topics       []string `json:"topics,omitempty" label:"Topics" description:"Only discover repositories with at least one of these topics."`

	IncludePrivate      bool   `json:"include_private" group:"What to include" label:"Private repositories" description:"Include private repositories the token can read." default:"false"`
	IncludeArchived     bool   `json:"include_archived" group:"What to include" label:"Archived repositories" description:"Include archived repositories." default:"false"`
	IncludeReadme       bool   `json:"include_readme" group:"What to include" label:"README as documentation" description:"Attach each repository's README to it as documentation." default:"true"`
	IncludeTeams        bool   `json:"include_teams" group:"What to include" label:"Owners from teams" description:"Set each repository's owners to the organisation's teams that can write to its code." default:"true"`
	IncludeBranches     bool   `json:"include_branches" group:"What to include" label:"Branches" description:"Discover the branches of each repository." default:"true"`
	Branches            string `json:"branches,omitempty" group:"What to include" label:"Which branches" description:"Active covers the default branch, branches with an open pull request and branches with a recent commit. All covers every branch." default:"active" validate:"omitempty,oneof=active all" show_when:"include_branches:true"`
	BranchMaxAgeDays    int    `json:"branch_max_age_days,omitempty" group:"What to include" label:"Active for (days)" description:"How many days after its last commit a branch still counts as active." default:"30" show_when:"branches:active"`
	IncludePullRequests bool   `json:"include_pull_requests" group:"What to include" label:"Pull requests" description:"Discover open pull requests, and the most recently closed and merged ones that Marmot opened." default:"true"`
	IncludeIssues       bool   `json:"include_issues" group:"What to include" label:"Issues" description:"Discover open issues." default:"true"`
	IncludeWorkflows    bool   `json:"include_workflows" group:"What to include" label:"Actions workflows" description:"Discover the Actions workflows of each repository with Actions turned on." default:"true"`
	IncludePackages     bool   `json:"include_packages" group:"What to include" label:"Packages" description:"Discover the owner's packages, linked to their repositories." default:"false"`

	// Tools bounds what tools may change. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it; it stays in the spec so its fields are known.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// Example configuration for the plugin
var _ = `
url: "https://git.example.com"
owner: "analytics"
token: "${GITEA_TOKEN}"
topics:
  - "data"
tags:
  - "gitea"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:                           "gitea",
		MarmotVersion:                ">=0.13.0",
		Name:                         "Gitea",
		Description:                  "Discover organisations, repositories, branches, pull requests, issues, Actions workflows and packages from Gitea or Forgejo",
		Icon:                         "gitea",
		Category:                     "source-control",
		Status:                       "experimental",
		Features:                     []string{"Assets", "Lineage", "Documentation"},
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(OrganizationFields{}, organizationType, "Gitea organisation metadata fields"),
			pluginsdk.AssetSchemaOf(RepositoryFields{}, repositoryType, "Gitea repository metadata fields"),
			pluginsdk.AssetSchemaOf(BranchFields{}, branchType, "Gitea branch metadata fields"),
			pluginsdk.AssetSchemaOf(PullRequestFields{}, pullRequestType, "Gitea pull request metadata fields"),
			pluginsdk.AssetSchemaOf(IssueFields{}, issueType, "Gitea issue metadata fields"),
			pluginsdk.AssetSchemaOf(WorkflowFields{}, workflowType, "Gitea Actions workflow metadata fields"),
			pluginsdk.AssetSchemaOf(PackageFields{}, packageType, "Gitea package metadata fields"),
		},
	}
}

// Source implements the Gitea plugin.
type Source struct {
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Gitea. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// ApplyDefaults sets each bool that defaults to true only when its key is absent, so an explicit false stays false.
	pluginsdk.ApplyDefaults(config, rawConfig)
	if config.Branches == "" {
		config.Branches = branchesActive
	}
	if config.BranchMaxAgeDays == 0 {
		config.BranchMaxAgeDays = defaultBranchMaxAgeDays
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func validRepoName(name string) bool {
	return repoPattern.MatchString(name) && name != "." && name != ".." && !strings.HasSuffix(strings.ToLower(name), ".git")
}

// Validate checks the config without calling Gitea.
func (c *Config) Validate() error {
	if !ownerPattern.MatchString(c.Owner) {
		return fmt.Errorf("owner %q is not a Gitea organisation or user name", c.Owner)
	}
	// A connected pipeline gets its URL from the connection, so it may be empty until Marmot sets it.
	if c.URL != "" || c.Connection == "" {
		if _, err := parseServerURL(c.URL); err != nil {
			return err
		}
	}
	for _, r := range c.Repositories {
		if !validRepoName(r) {
			return fmt.Errorf("repositories: %q is not a repository name", r)
		}
	}
	for _, t := range c.Topics {
		if !topicPattern.MatchString(t) {
			return fmt.Errorf("topics: %q is not a Gitea topic", t)
		}
	}
	if c.Filter != nil {
		for _, p := range append(slices.Clone(c.Filter.Include), c.Filter.Exclude...) {
			if _, err := regexp.Compile(p); err != nil {
				return fmt.Errorf("filter: %q does not compile: %w", p, err)
			}
		}
	}
	if c.Branches != branchesActive && c.Branches != branchesAll {
		return fmt.Errorf("branches: %q is neither %s nor %s", c.Branches, branchesActive, branchesAll)
	}
	if c.BranchMaxAgeDays < 1 || c.BranchMaxAgeDays > maxBranchMaxAgeDays {
		return fmt.Errorf("branch_max_age_days: %d is not between 1 and %d", c.BranchMaxAgeDays, maxBranchMaxAgeDays)
	}
	if err := c.Tools.Validate(); err != nil {
		return err
	}
	// Writes are narrower than reads, never wider.
	if len(c.Repositories) > 0 {
		for _, r := range c.Tools.Repos {
			if !slices.Contains(c.Repositories, r) {
				return fmt.Errorf("tools.repos: %q is not in repositories, so it is not catalogued or readable", r)
			}
		}
	}
	return nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Gitea, which this Marmot cannot use; set an access token and the server URL instead")

// newAPIClient returns a client signed in with the config's credential. A connection is not a credential the plugin can use: only a Marmot that can exchange it does, and it sets Token and URL before the plugin runs.
func (c *Config) newAPIClient(userAgent string) (*client, error) {
	if c.Token == "" {
		if c.Connection != "" {
			return nil, errConnectionNotExchanged
		}
		return nil, errors.New("no Gitea access token: set token, or connect the pipeline to Gitea")
	}
	server, err := parseServerURL(c.URL)
	if err != nil {
		return nil, err
	}
	return newClient(server, c.Token, userAgent), nil
}

// branchMaxAge is how recent a branch's last commit must be for it to count as active.
func (c *Config) branchMaxAge() time.Duration {
	return time.Duration(c.BranchMaxAgeDays) * 24 * time.Hour
}

// inScope reports whether the config allows a repository: catalogued, readable and, for those in tools.repos, writable. Discovery and every tool go through it, so a read can never see a repository the catalogue was told to leave out.
func (c *Config) inScope(r *repository) bool {
	if !strings.EqualFold(r.Owner.Login, c.Owner) {
		return false
	}
	if len(c.Repositories) > 0 && !slices.Contains(c.Repositories, r.Name) {
		return false
	}
	if r.Private && !c.IncludePrivate {
		return false
	}
	if r.Archived && !c.IncludeArchived {
		return false
	}
	if len(c.Topics) > 0 && !slices.ContainsFunc(r.Topics, func(t string) bool { return slices.Contains(c.Topics, t) }) {
		return false
	}
	return c.filterAllows(c.Owner + "/" + r.Name)
}

// filterAllows applies the name filter Marmot itself applies to discovered assets, so the reads honour it too.
func (c *Config) filterAllows(name string) bool {
	if c.Filter == nil {
		return true
	}
	matches := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(p string) bool {
			re, err := regexp.Compile(p)
			return err == nil && re.MatchString(name)
		})
	}
	if len(c.Filter.Include) > 0 && !matches(c.Filter.Include) {
		return false
	}
	return !matches(c.Filter.Exclude)
}

// Validate validates the plugin configuration without calling Gitea.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type account struct {
	Login   string `json:"login"`
	HTMLURL string `json:"html_url"`
}

type repository struct {
	Name          string      `json:"name"`
	FullName      string      `json:"full_name"`
	Description   string      `json:"description"`
	Owner         account     `json:"owner"`
	Private       bool        `json:"private"`
	Fork          bool        `json:"fork"`
	Parent        *repository `json:"parent"`
	Mirror        bool        `json:"mirror"`
	Template      bool        `json:"template"`
	Empty         bool        `json:"empty"`
	Archived      bool        `json:"archived"`
	DefaultBranch string      `json:"default_branch"`
	Language      string      `json:"language"`
	HTMLURL       string      `json:"html_url"`
	Website       string      `json:"website"`
	Topics        []string    `json:"topics"`
	Licenses      []string    `json:"licenses"`
	CreatedAt     *time.Time  `json:"created_at"`
	HasIssues     bool        `json:"has_issues"`
	HasPulls      bool        `json:"has_pull_requests"`
	HasActions    bool        `json:"has_actions"`
}

type organization struct {
	Name        string `json:"name"`
	Username    string `json:"username"`
	FullName    string `json:"full_name"`
	Description string `json:"description"`
	Website     string `json:"website"`
	Location    string `json:"location"`
	Visibility  string `json:"visibility"`
}

// Discover catalogues the owner, its repositories and, inside each, its branches, open pull requests, the closed and merged pull requests Marmot opened, open issues and Actions workflows, then the owner's packages. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := config.newAPIClient("marmot-plugin-gitea")
	if err != nil {
		return nil, err
	}
	d := &discovery{config: config, c: c, now: s.clock(), result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}}
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	log.Info().
		Int("assets", len(d.result.Assets)).
		Int("lineage", len(d.result.Lineage)).
		Int("documentation", len(d.result.Documentation)).
		Msg("Gitea discovery completed")
	return d.result, nil
}

// lookupOwner reads the owner, returning its organisation, or nil for a user, and its page on the server. The page comes from Gitea's html_url, which follows the server's ROOT_URL, so links stay right when the API is reached at another address. An owner that does not exist fails the run.
func lookupOwner(ctx context.Context, c *client, owner string) (*organization, string, error) {
	var user account
	if err := c.get(ctx, "/users/"+url.PathEscape(owner), nil, &user); err != nil {
		return nil, "", fmt.Errorf("looking up owner %s: %w", owner, err)
	}
	page := strings.TrimSuffix(user.HTMLURL, "/")
	if page == "" {
		page = c.webURL("/" + url.PathEscape(owner))
	}
	var org organization
	err := c.get(ctx, "/orgs/"+url.PathEscape(owner), nil, &org)
	if err == nil {
		return &org, page, nil
	}
	if !isNotFound(err) {
		return nil, "", fmt.Errorf("looking up owner %s: %w", owner, err)
	}
	return nil, page, nil
}

// listRepositories lists the repositories discovery considers: the configured ones one by one, or every repository of the owner the token can see. A configured repository Gitea does not return fails the run, since leaving it out would withdraw it.
func listRepositories(ctx context.Context, c *client, config *Config, org *organization) ([]repository, error) {
	if len(config.Repositories) > 0 {
		var repos []repository
		for _, name := range config.Repositories {
			var r repository
			if err := c.get(ctx, repoPath(config.Owner, name), nil, &r); err != nil {
				if isNotFound(err) {
					return nil, fmt.Errorf("repository %s/%s is not on the server, or the token cannot read it: remove it from repositories or grant the token access", config.Owner, name)
				}
				return nil, err
			}
			repos = append(repos, r)
		}
		return repos, nil
	}
	if org != nil {
		return getPaged[repository](ctx, c, "/orgs/"+url.PathEscape(config.Owner)+"/repos", nil, maxRepositories)
	}
	return getPaged[repository](ctx, c, "/users/"+url.PathEscape(config.Owner)+"/repos", nil, maxRepositories)
}

// repositoryInScope fetches a repository named in a tool and refuses it unless the config allows it, before anything else is read from it.
func repositoryInScope(ctx context.Context, c *client, config *Config, name string) (*repository, error) {
	if !validRepoName(name) {
		return nil, fmt.Errorf("%q is not a repository name", name)
	}
	if len(config.Repositories) > 0 && !slices.Contains(config.Repositories, name) {
		return nil, fmt.Errorf("repository %s is %w: it is not in repositories", name, ErrOutOfScope)
	}
	var r repository
	if err := c.get(ctx, repoPath(config.Owner, name), nil, &r); err != nil {
		return nil, fmt.Errorf("reading repository %s/%s: %w", config.Owner, name, err)
	}
	if !config.inScope(&r) {
		return nil, fmt.Errorf("repository %s/%s is %w: the discovery settings leave it out", config.Owner, name, ErrOutOfScope)
	}
	return &r, nil
}

// optional runs a read whose 404 means the feature is not there, such as a repository with no Actions; any other failure fails the run.
func optional(err error) error {
	if err == nil || statusOf(err) == http.StatusNotFound {
		return nil
	}
	return err
}
