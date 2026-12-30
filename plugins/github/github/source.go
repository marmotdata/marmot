// Package github catalogues the repositories of a GitHub organisation or
// user and offers a small set of typed reads and pull request tools.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. Whoever may open a repository reads all its texts, and a private one is only here when the pipeline chose it, so every text gets it.
const openStatistic = "marmot.text.open"

// tokenEnv is read when the config carries no token, so a runner can keep
// the token in its environment and out of the pipeline file.
const tokenEnv = "GITHUB_TOKEN"

// maxRepositories bounds one discovery run, well above any owner the
// plugin is meant for, so a misconfigured owner cannot page forever.
const maxRepositories = 10000

// Config for the GitHub plugin.
type Config struct {
	// Tags, links, filters and the zone are rarely needed for GitHub, so
	// they sit in the collapsed Advanced section.
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Owner string `json:"owner" label:"Organisation" description:"The GitHub organisation or user whose repositories to discover, for example acme." validate:"required"`
	// Token, topics and archived repositories are asked for only without a
	// connection: connected, Marmot mints the token and the person picks
	// the repositories themselves. Owner, repositories and include_private
	// carry no show_when, because Connect to GitHub fills them in itself
	// and a form drops the values of fields it is not showing.
	Token string `json:"token,omitempty" label:"Access token" description:"A fine-grained personal access token. Leave it empty to use the GITHUB_TOKEN environment variable where the pipeline runs." sensitive:"true" show_when:"connection:unset"`
	// The GitHub App fields sign the plugin in as an App installation it
	// mints its own short-lived tokens for, so no long-lived token exists.
	// They need a private key file where the pipeline runs, so they are
	// for runners and the CLI: hidden in Marmot's form, where signing in
	// to GitHub is the connection. Kept in the spec so a pipeline that
	// sets them keeps its values when edited in the UI.
	AppID             string `json:"app_id,omitempty" label:"GitHub App ID" description:"The ID or client ID of a GitHub App to sign in as, instead of an access token." show_when:"token:unset" hidden:"true"`
	AppPrivateKeyFile string `json:"app_private_key_file,omitempty" file:"true" label:"GitHub App private key file" description:"Path to the App's private key (PEM) where the pipeline runs, read again whenever the file changes." show_when:"token:unset" hidden:"true"`
	InstallationID    int64  `json:"installation_id,omitempty" label:"Installation ID" description:"The App installation to use; leave empty to use the App's installation on the organisation." show_when:"token:unset" hidden:"true"`
	LimitPermissions  bool   `json:"limit_permissions" label:"Request only needed permissions" description:"Ask for installation tokens that hold only the permissions the enabled features need, failing the run with the name of any permission the App lacks." default:"true" show_when:"app_id:set" hidden:"true"`
	// Connection is what "Connect to GitHub" stores. It is not a
	// credential: before each run Marmot trades it for a token through the
	// GitHub App that issued it and sets Token. The plugin never sends it
	// to GitHub, and refuses to run with a Connection but no Token.
	Connection string `json:"connection,omitempty" label:"GitHub connection" description:"Set by Marmot when the pipeline is connected with Connect to GitHub. Marmot exchanges it for a short-lived token before each run." hidden:"true" sensitive:"true"`
	// AppSlug names the GitHub App whose installation token Marmot set as
	// Token. It is not secret: it is how delete_comment knows which bot's
	// comments are the plugin's own. Empty means Token is a person's.
	AppSlug string `json:"app_slug,omitempty" label:"GitHub App" description:"Set by Marmot with the token of a GitHub App installation: the app's slug, whose bot writes the plugin's comments" hidden:"true"`
	// MarmotURL is the Marmot instance's public root URL, which Marmot sets
	// on every call, overwriting any value in the pipeline. It is not
	// secret: pull requests and comments link to it. A value publicRoot
	// rejects is treated as unset.
	MarmotURL string `json:"marmot_url,omitempty" label:"Marmot URL" description:"Set by Marmot: the public root URL of the Marmot instance, which pull requests and comments link to" hidden:"true"`

	Repositories    []string `json:"repositories,omitempty" description:"Only discover these repositories. Leave empty to discover all of them."`
	Topics          []string `json:"topics,omitempty" description:"Only discover repositories with at least one of these topics." show_when:"connection:unset"`
	IncludePrivate  bool     `json:"include_private" group:"What to include" label:"Private repositories" description:"Include private and internal repositories the token can read." default:"false"`
	IncludeArchived bool     `json:"include_archived" group:"What to include" label:"Archived repositories" description:"Include archived repositories." default:"false" show_when:"connection:unset"`
	IncludeReadme   bool     `json:"include_readme" group:"What to include" label:"README as documentation" description:"Attach each repository's README to it as documentation." default:"true"`
	IncludeOwners   bool     `json:"include_codeowners" group:"What to include" label:"Owners from CODEOWNERS" description:"Set each repository's owners to the owners of the catch-all * rule in its CODEOWNERS file." default:"true"`

	IncludeBranches     bool   `json:"include_branches" group:"What to include" label:"Branches" description:"Discover the branches of each repository." default:"true"`
	Branches            string `json:"branches,omitempty" group:"What to include" label:"Which branches" description:"Active covers the default branch, branches with an open pull request and branches with a recent commit. All covers every branch." default:"active" validate:"omitempty,oneof=active all" show_when:"include_branches:true"`
	BranchMaxAgeDays    int    `json:"branch_max_age_days,omitempty" group:"What to include" label:"Active for (days)" description:"How many days after its last commit a branch still counts as active." default:"30" show_when:"branches:active"`
	IncludePullRequests bool   `json:"include_pull_requests" group:"What to include" label:"Pull requests" description:"Discover open pull requests, and the most recently closed and merged ones that Marmot opened." default:"true"`
	IncludeIssues       bool   `json:"include_issues" group:"What to include" label:"Issues" description:"Discover open issues." default:"true"`

	FindSources bool `json:"find_sources" group:"What to include" label:"Look for other sources in config files" description:"Read a short list of config files, such as Compose and Terraform files, to suggest other sources, keeping no passwords and no file text. Anyone who can see a repository in Marmot can see what was found in it." default:"true"`
	// findSourcesSet says that the pipeline's config names find_sources. One from before the setting existed does not, and then only public repositories are read.
	findSourcesSet bool

	BaseURL string `json:"base_url,omitempty" group:"Advanced" label:"API URL" description:"Leave empty for github.com. For GitHub Enterprise Server, use https://<host>/api/v3."`

	// Tools bounds what tools may change. It is set with the
	// pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
owner: "acme"
token: "${GITHUB_TOKEN}"
topics:
  - "data"
include_private: true
tags:
  - "github"
`

const (
	// branchesActive and branchesAll are the values of branches.
	branchesActive = "active"
	branchesAll    = "all"
	// defaultBranchMaxAgeDays is branch_max_age_days when unset, and
	// maxBranchMaxAgeDays bounds it at about ten years.
	defaultBranchMaxAgeDays = 30
	maxBranchMaxAgeDays     = 3650
	// installationTokenPrefix starts every GitHub App installation token,
	// including the GITHUB_TOKEN of a GitHub Actions job.
	installationTokenPrefix = "ghs_"
)

var (
	// ownerPattern and repoPattern are GitHub's own name rules, so a value
	// that passes them can only name an account or repository.
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	topicPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,49}$`)
)

// hostPattern is a DNS name or address, with an optional port: nothing
// that could end a markdown link or start another.
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]{1,5})?$`)

// publicRoot returns raw as https://<host> when it is an https URL with a
// host and nothing else: no user, query, fragment or path beyond "/".
// Anything else returns "", so a bad value is never shown.
func publicRoot(raw string) string {
	if strings.ContainsAny(raw, "?#@\\ \t\r\n") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || !hostPattern.MatchString(u.Host) {
		return ""
	}
	return "https://" + u.Host
}

// marmotRoot is the Marmot instance's public root, or "" when marmot_url
// is unset or not a valid one.
func (c *Config) marmotRoot() string {
	return publicRoot(c.MarmotURL)
}

func validRepoName(name string) bool {
	return repoPattern.MatchString(name) && name != "." && name != ".."
}

// Validate checks the config without calling GitHub.
func (c *Config) Validate() error {
	if !ownerPattern.MatchString(c.Owner) {
		return fmt.Errorf("owner %q is not a GitHub organisation or user name", c.Owner)
	}
	if _, err := parseBaseURL(c.BaseURL); err != nil {
		return err
	}
	for _, r := range c.Repositories {
		if !validRepoName(r) {
			return fmt.Errorf("repositories: %q is not a repository name", r)
		}
	}
	for _, t := range c.Topics {
		if !topicPattern.MatchString(t) {
			return fmt.Errorf("topics: %q is not a GitHub topic", t)
		}
	}
	if err := c.validateAuth(); err != nil {
		return err
	}
	if c.Filter != nil {
		for _, p := range append(slices.Clone(c.Filter.Include), c.Filter.Exclude...) {
			if _, err := regexp.Compile(p); err != nil {
				return fmt.Errorf("filter: %q does not compile: %w", p, err)
			}
		}
	}
	if c.Branches != "" && c.Branches != branchesActive && c.Branches != branchesAll {
		return fmt.Errorf("branches: %q is neither %s nor %s", c.Branches, branchesActive, branchesAll)
	}
	if c.BranchMaxAgeDays < 0 || c.BranchMaxAgeDays > maxBranchMaxAgeDays {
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

// errConnectionNotExchanged is returned for a config holding a Connect to
// GitHub connection that no Marmot exchanged for a token.
var errConnectionNotExchanged = errors.New("this pipeline is connected with Connect to GitHub, which this Marmot cannot use; set an access token instead")

// credential returns the token to call GitHub with. A connection is not a
// credential the plugin can use: only a Marmot that can exchange it does,
// and it sets Token before the plugin runs. A connection left in place
// means this Marmot could not, so the plugin refuses rather than fall back
// to $GITHUB_TOKEN, which would read as someone else.
func (c *Config) credential() (string, error) {
	if c.Token != "" {
		return c.Token, nil
	}
	if c.Connection != "" {
		return "", errConnectionNotExchanged
	}
	return os.Getenv(tokenEnv), nil
}

// appMode reports whether the plugin signs in as a GitHub App.
func (c *Config) appMode() bool {
	return c.AppID != "" || c.AppPrivateKeyFile != "" || c.InstallationID != 0
}

// validateAuth refuses a config that mixes an access token, a connection
// and GitHub App sign-in, or that sets only part of the App.
func (c *Config) validateAuth() error {
	if !c.appMode() {
		return nil
	}
	if c.Token != "" {
		return errors.New("token and app_id are mutually exclusive: sign in with an access token or as a GitHub App, not both")
	}
	if c.Connection != "" {
		return errors.New("a pipeline connected with Connect to GitHub cannot also sign in as a GitHub App")
	}
	if !appIDPattern.MatchString(c.AppID) {
		return errors.New("app_id must be a GitHub App ID or client ID when signing in as a GitHub App")
	}
	if c.AppPrivateKeyFile == "" {
		return errors.New("app_private_key_file is required when signing in as a GitHub App")
	}
	if c.InstallationID < 0 {
		return errors.New("installation_id must be a positive number")
	}
	return nil
}

// newAPIClient builds the client for a config: as a GitHub App
// installation asking for perms, or with the access token.
func (c *Config) newAPIClient(perms map[string]string, userAgent string) (*client, error) {
	if c.appMode() {
		return newAppClient(c.BaseURL, c.appAuthFor(perms), userAgent)
	}
	token, err := c.credential()
	if err != nil {
		return nil, err
	}
	return newClient(c.BaseURL, token, userAgent)
}

// installation reports whether the token is certainly a GitHub App
// installation's, so a failure to list its repositories is real.
func (c *Config) installation() bool {
	return c.connected() || c.appMode()
}

// connected reports whether Marmot set the token from a Connect to GitHub connection. The token then belongs to a GitHub App installation, which someone granted exactly the repositories they want catalogued. Marmot deletes the connection when it sets the token, so what tells is an installation token together with the App it names.
func (c *Config) connected() bool {
	return c.AppSlug != "" && strings.HasPrefix(c.Token, installationTokenPrefix)
}

// installationToken reports whether token is a GitHub App installation's.
// Such a token can read every public repository on GitHub, so the owner's
// public repositories say nothing about what the installation was granted:
// only /installation/repositories does.
func (c *Config) installationToken(token string) bool {
	return c.installation() || strings.HasPrefix(token, installationTokenPrefix)
}

// activeBranches reports whether discovery keeps only the active branches.
// An unset branches means active, the default, so a config written before
// the setting existed stops cataloguing stale branches too.
func (c *Config) activeBranches() bool {
	return c.IncludeBranches && c.Branches != branchesAll
}

// branchMaxAge is how recent a branch's last commit must be for it to
// count as active.
func (c *Config) branchMaxAge() time.Duration {
	days := c.BranchMaxAgeDays
	if days == 0 {
		days = defaultBranchMaxAgeDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// inScope reports whether the config allows a repository: catalogued,
// readable and, for those in tools.repos, writable. Discovery and every
// tool go through it, so a read can never see a repository the catalogue
// was told to leave out.
func (c *Config) inScope(r *repository) bool {
	if !strings.EqualFold(r.Owner.Login, c.Owner) {
		return false
	}
	if len(c.Repositories) > 0 && !slices.Contains(c.Repositories, r.Name) {
		return false
	}
	if c.leavesOutPrivate(r) {
		return false
	}
	if r.Archived && !c.IncludeArchived {
		return false
	}
	if r.Disabled {
		return false
	}
	if len(c.Topics) > 0 && !slices.ContainsFunc(r.Topics, func(t string) bool { return slices.Contains(c.Topics, t) }) {
		return false
	}
	return c.filterAllows(c.Owner + "/" + r.Name)
}

// leavesOutPrivate reports whether a repository is left out for being private.
// A connected pipeline's installation holds only the repositories someone
// chose to grant it, private ones included, so choosing them again with
// include_private is not asked for.
func (c *Config) leavesOutPrivate(r *repository) bool {
	return !r.isPublic() && !c.IncludePrivate && !c.connected()
}

// filterAllows applies the name filter Marmot itself applies to discovered
// assets, so the reads honour it too.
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

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "github",
		MarmotVersion: ">=0.17.0",
		Name:          "GitHub",
		Description:   "Discover repositories, branches, pull requests and issues from a GitHub organisation or user",
		Icon:          "github",
		Category:      "source-control",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Tools", "Triggers"},
		// GitHub asks for requests one at a time, and each repository costs
		// several, so even a small organisation outlasts the default test.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   configSpec(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(RepositoryFields{}, assetType,
				"GitHub repository metadata fields"),
			pluginsdk.AssetSchemaOf(BranchFields{}, branchType,
				"GitHub branch metadata fields"),
			pluginsdk.AssetSchemaOf(PullRequestFields{}, pullRequestType,
				"GitHub pull request metadata fields"),
			pluginsdk.AssetSchemaOf(IssueFields{}, issueType,
				"GitHub issue metadata fields"),
		},
	}
}

// configSpec is the form for Config. The zone keeps the SDK's shared
// wording so it reads the same in every plugin.
func configSpec() []pluginsdk.ConfigField {
	return pluginsdk.DeriveSpec(Config{})
}

// Source implements the GitHub plugin.
type Source struct{}

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	findSources := config.FindSources
	pluginsdk.ApplyDefaults(config, rawConfig)
	// The key is read in any case of letters, but the default only heeds the exact one, and a no must be heard however it is written.
	for key, value := range rawConfig {
		if strings.EqualFold(key, "find_sources") && value != nil {
			config.FindSources, config.findSourcesSet = findSources, true
		}
	}
	return config, nil
}

// Validate validates the plugin configuration.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the owner's repositories and, inside each, its
// branches, open pull requests, the closed and merged pull requests Marmot
// opened, and open issues.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	c, err := config.newAPIClient(config.discoveryPermissions(), "marmot-plugin-github")
	if err != nil {
		return nil, err
	}

	repos, err := listRepositories(ctx, c, config)
	if err != nil {
		return nil, err
	}

	var inScope []*repository
	for i := range repos {
		if config.inScope(&repos[i]) {
			inScope = append(inScope, &repos[i])
		}
	}
	details := fetchDetails(ctx, c, config, inScope)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	result := &pluginsdk.DiscoveryResult{}
	for _, name := range config.Repositories {
		if !slices.ContainsFunc(repos, func(r repository) bool { return strings.EqualFold(r.Name, name) }) {
			result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: config.AssetMRN(assetType, provider, config.Owner, name), Type: assetType, Reason: "Some repositories the pipeline names do not exist, or the token cannot see them. If one is gone, take it out of the pipeline."})
		}
	}
	metadata := map[string]map[string]any{}
	for _, r := range inScope {
		d := details[r.Name]
		asset, doc := describeRepository(ctx, c, config, r, d)
		metadata[r.Name] = asset.Metadata
		result.Assets = append(result.Assets, asset)
		if doc != nil {
			result.Documentation = append(result.Documentation, *doc)
			result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: doc.MRN, MetricName: openStatistic, Value: 1})
		}
		describeChildren(ctx, c, config, r, d, *asset.MRN, result)
	}
	addClues(ctx, c, config, inScope, details, metadata)
	var private []string
	for i := range repos {
		if strings.EqualFold(repos[i].Owner.Login, config.Owner) && config.leavesOutPrivate(&repos[i]) {
			private = append(private, config.AssetMRN(assetType, provider, config.Owner, repos[i].Name))
		}
	}
	letGo(ctx, result, private)

	log.Info().
		Int("assets", len(result.Assets)).
		Int("lineage", len(result.Lineage)).
		Int("documentation", len(result.Documentation)).
		Msg("GitHub discovery completed")
	return result, nil
}

// listRepositories lists the repositories discovery considers. With a
// GitHub App installation token that is the installation's repositories;
// otherwise it reads the configured repositories one by one, or lists the
// owner's. An organisation lists every repository the token can see; a
// user only lists their private ones through /user/repos, as themselves.
func listRepositories(ctx context.Context, c *client, config *Config) ([]repository, error) {
	if config.installationToken(c.token) {
		repos, err := installationRepositories(ctx, c)
		if err == nil {
			for _, name := range config.Repositories {
				if !slices.ContainsFunc(repos, func(r repository) bool { return strings.EqualFold(r.Name, name) }) {
					log.Warn().Str("repository", name).Msg("Configured repository is not in the GitHub App installation")
				}
			}
			return repos, nil
		}
		// A connected pipeline's token is always an installation's, so a
		// failure here is real. A token that only looks like one gets the
		// listing it had before installations were told apart.
		if config.installation() {
			return nil, fmt.Errorf("listing the repositories of the GitHub App installation: %w", err)
		}
		log.Warn().Err(err).Msg("The token looks like a GitHub App installation token but cannot list the installation's repositories, so the owner's are listed instead")
	}

	if len(config.Repositories) > 0 {
		var repos []repository
		for _, name := range config.Repositories {
			var r repository
			if err := c.do(ctx, "GET", repoPath(config.Owner, name), nil, nil, &r); err != nil {
				if isNotFound(err) {
					log.Warn().Str("repository", name).Msg("Configured repository not found, or the token cannot see it")
					continue
				}
				return nil, err
			}
			repos = append(repos, r)
		}
		return repos, nil
	}

	var owner account
	if err := c.do(ctx, "GET", "/users/"+url.PathEscape(config.Owner), nil, nil, &owner); err != nil {
		return nil, fmt.Errorf("looking up owner %s: %w", config.Owner, err)
	}
	if owner.Type == "Organization" {
		return getPaged[repository](ctx, c, "/orgs/"+url.PathEscape(config.Owner)+"/repos", url.Values{"type": {"all"}}, maxRepositories)
	}

	// An installation token has no user, so /user fails and only the
	// owner's public repositories are listed.
	var me account
	if err := c.do(ctx, "GET", "/user", nil, nil, &me); err == nil && strings.EqualFold(me.Login, config.Owner) {
		return getPaged[repository](ctx, c, "/user/repos", url.Values{"affiliation": {"owner"}, "visibility": {"all"}}, maxRepositories)
	}
	return getPaged[repository](ctx, c, "/users/"+url.PathEscape(config.Owner)+"/repos", url.Values{"type": {"owner"}}, maxRepositories)
}

// installationRepositories lists every repository a GitHub App installation
// token was granted, private ones included. GitHub wraps the list in an
// object, so getPaged cannot read it.
func installationRepositories(ctx context.Context, c *client) ([]repository, error) {
	return getPagedField[repository](ctx, c, "/installation/repositories", "repositories", maxRepositories)
}

// inInstallation reports whether a GitHub App installation token was
// granted the named repository. It is checked before a tool reads one, as
// the token can read any public repository, granted or not.
func inInstallation(ctx context.Context, c *client, config *Config, name string) (bool, error) {
	repos, err := installationRepositories(ctx, c)
	if err != nil {
		return false, fmt.Errorf("listing the repositories of the GitHub App installation: %w", err)
	}
	return slices.ContainsFunc(repos, func(r repository) bool {
		return strings.EqualFold(r.Owner.Login, config.Owner) && strings.EqualFold(r.Name, name)
	}), nil
}

// repositoryInScope fetches a repository named in a tool and refuses it
// unless the config allows it, before anything else is read from it.
func repositoryInScope(ctx context.Context, c *client, config *Config, name string) (*repository, error) {
	if !validRepoName(name) {
		return nil, fmt.Errorf("%q is not a repository name", name)
	}
	if len(config.Repositories) > 0 && !slices.Contains(config.Repositories, name) {
		return nil, fmt.Errorf("repository %s is %w: it is not in repositories", name, ErrOutOfScope)
	}
	var r repository
	if err := c.do(ctx, "GET", repoPath(config.Owner, name), nil, nil, &r); err != nil {
		return nil, fmt.Errorf("reading repository %s/%s: %w", config.Owner, name, err)
	}
	if !config.inScope(&r) {
		return nil, fmt.Errorf("repository %s/%s is %w: the discovery settings leave it out", config.Owner, name, ErrOutOfScope)
	}
	// Discovery lists only the installation's repositories, so a tool must
	// not reach past them. As in discovery, a token that only looks like an
	// installation's and cannot list one is not held to it.
	if config.installationToken(c.token) {
		granted, err := inInstallation(ctx, c, config, name)
		switch {
		case err != nil && config.installation():
			return nil, err
		case err == nil && !granted:
			return nil, fmt.Errorf("repository %s/%s is %w: the GitHub App installation does not include it", config.Owner, name, ErrOutOfScope)
		}
	}
	return &r, nil
}
