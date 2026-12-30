// Package gitlab catalogues the groups and projects of a GitLab instance,
// GitLab.com or self-managed, and inside each project its branches, open
// merge requests and open issues.
package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider         = "GitLab"
	groupType        = "Group"
	projectType      = "Repository"
	branchType       = "Branch"
	mergeRequestType = "Merge Request"
	issueType        = "Issue"

	branchesActive = "active"
	branchesAll    = "all"

	defaultBranchMaxAgeDays = 30
	maxBranchMaxAgeDays     = 3650
	defaultMaxProjects      = 2000
	// maxChildren bounds the branches, merge requests or issues read from
	// one project, so one busy project cannot dominate a run.
	maxChildren = 1000
	maxGroups   = 5000
	// maxReadmeBytes and maxBodyBytes cap what is kept as documentation.
	maxReadmeBytes     = 128 << 10
	maxBodyBytes       = 64 << 10
	maxCodeownersBytes = 256 << 10
)

// pathPattern is a GitLab namespace or project path: segments of letters,
// digits, dots, dashes and underscores.
var pathPattern = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*(/[A-Za-z0-9_.][A-Za-z0-9_.-]*)*$`)

// Config for the GitLab plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// InstanceURL and Token are asked for only without a connection:
	// connected, Marmot sets both from the GitLab connection before every
	// run.
	InstanceURL string `json:"instance_url,omitempty" label:"GitLab URL" description:"Your GitLab instance, such as https://gitlab.example.com. Leave it empty for GitLab.com." show_when:"connection:unset"`
	Token       string `json:"token,omitempty" label:"Access token" description:"A personal, group or project access token with the read_api scope, or the api scope for tools that make changes. Everyone who can view assets in Marmot can see what is read with it, so use an account that sees only what everyone may." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to GitLab" stores, through GitLab's OAuth
	// authorization at <instance>/oauth/authorize on GitLab.com or a
	// self-managed instance, asking for read_api. It is not a credential:
	// Marmot trades it for an OAuth access token and sets Token. It also
	// keys the receipts open_issue returns, since it outlives the access
	// tokens GitLab rotates.
	Connection string `json:"connection,omitempty" label:"GitLab connection" description:"Set by Marmot when the pipeline is connected to GitLab." hidden:"true" sensitive:"true"`
	// MarmotURL is the Marmot instance's public root URL, which Marmot sets
	// on every call. It is not secret: what the tools post links to it. A
	// value publicRoot rejects is treated as unset.
	MarmotURL string `json:"marmot_url,omitempty" label:"Marmot URL" description:"Set by Marmot: the public root URL of the Marmot instance, which issues and comments the tools post link to" hidden:"true"`

	Groups   []string `json:"groups,omitempty" label:"Groups" description:"Only catalogue these groups, by full path such as acme/data. Leave empty for the top-level groups you are a member of."`
	Projects []string `json:"projects,omitempty" label:"Projects" description:"Only catalogue these projects, by full path such as acme/data/pipelines."`

	IncludeSubgroups     bool   `json:"include_subgroups" group:"What to include" label:"Subgroups" description:"Catalogue the subgroups of each group and their projects." default:"true"`
	IncludeArchived      bool   `json:"include_archived" group:"What to include" label:"Archived projects" description:"Catalogue archived projects as well." default:"false"`
	IncludeReadme        bool   `json:"include_readme" group:"What to include" label:"README as documentation" description:"Attach each project's README to it as documentation." default:"true"`
	IncludeOwners        bool   `json:"include_codeowners" group:"What to include" label:"Owners from CODEOWNERS" description:"Set each project's owners to the owners of the last catch-all * rule outside any section in its CODEOWNERS, docs/CODEOWNERS or .gitlab/CODEOWNERS file." default:"false"`
	IncludeBranches      bool   `json:"include_branches" group:"What to include" label:"Branches" description:"Discover the branches of each project." default:"true"`
	Branches             string `json:"branches,omitempty" group:"What to include" label:"Which branches" description:"Active covers the default branch, branches with an open merge request and branches with a recent commit. All covers every branch." default:"active" validate:"omitempty,oneof=active all" show_when:"include_branches:true"`
	BranchMaxAgeDays     int    `json:"branch_max_age_days,omitempty" group:"What to include" label:"Active for (days)" description:"How many days after its last commit a branch still counts as active." default:"30" show_when:"branches:active"`
	IncludeMergeRequests bool   `json:"include_merge_requests" group:"What to include" label:"Merge requests" description:"Discover open merge requests." default:"true"`
	IncludeIssues        bool   `json:"include_issues" group:"What to include" label:"Issues" description:"Discover open issues." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Content only some may see" description:"Also catalog private groups and projects in a group that is open to others, and the issues, merge requests and code that an open project keeps to its members. Everyone who can view assets in Marmot then sees them, and the tools read them." default:"false"`

	MaxProjects int `json:"max_projects,omitempty" group:"Advanced" label:"Most projects" description:"Stop after this many projects in one run." default:"2000" validate:"omitempty,min=1,max=50000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
instance_url: "https://gitlab.example.com"
token: "${GITLAB_TOKEN}"
groups:
  - "acme/data"
tags:
  - "gitlab"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:                           "gitlab",
		MarmotVersion:                ">=0.17.0",
		Name:                         "GitLab",
		Description:                  "Discover groups, projects, branches, merge requests and issues from GitLab.com or a self-managed GitLab",
		Icon:                         "gitlab",
		Category:                     "source-control",
		Status:                       "experimental",
		Features:                     []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GroupFields{}, groupType, "GitLab group metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "GitLab project metadata fields"),
			pluginsdk.AssetSchemaOf(BranchFields{}, branchType, "GitLab branch metadata fields"),
			pluginsdk.AssetSchemaOf(MergeRequestFields{}, mergeRequestType, "GitLab merge request metadata fields"),
			pluginsdk.AssetSchemaOf(IssueFields{}, issueType, "GitLab issue metadata fields"),
		},
	}
}

// Source implements the GitLab plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, *url.URL, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, nil, err
	}
	instance, err := parseInstanceURL(config.InstanceURL)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range append(slices.Clone(config.Groups), config.Projects...) {
		if !pathPattern.MatchString(p) || slices.Contains(strings.Split(p, "/"), "..") {
			return nil, nil, fmt.Errorf("%q is not a GitLab group or project path", p)
		}
	}
	if config.BranchMaxAgeDays < 0 || config.BranchMaxAgeDays > maxBranchMaxAgeDays {
		return nil, nil, fmt.Errorf("branch_max_age_days: %d is not between 1 and %d", config.BranchMaxAgeDays, maxBranchMaxAgeDays)
	}
	if config.BranchMaxAgeDays == 0 {
		config.BranchMaxAgeDays = defaultBranchMaxAgeDays
	}
	if config.MaxProjects == 0 {
		config.MaxProjects = defaultMaxProjects
	}
	if err := config.Tools.validate(); err != nil {
		return nil, nil, err
	}
	return config, instance, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to GitLab, which this Marmot cannot use; set an access token instead")

func (c *Config) credential() (string, error) {
	if c.Token != "" {
		return c.Token, nil
	}
	if c.Connection != "" {
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no GitLab token: set an access token, or connect the pipeline to GitLab")
}

func (c *Config) activeBranches() bool {
	return c.IncludeBranches && c.Branches != branchesAll
}

// Validate validates the plugin configuration without calling GitLab.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the groups, their projects and what each project
// holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, instance, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(instance, token)
	b := &builder{
		config: config, client: c, host: instance.Host,
		result:   &pluginsdk.DiscoveryResult{},
		seen:     map[string]bool{},
		groupMRN: map[int]string{},
		asked:    map[string]int{}, forbidden: map[string]int{},
	}

	groups, projects, err := b.list(ctx)
	if err != nil {
		return nil, err
	}
	groups, projects = b.leaveOut(groups, projects)
	for i := range groups {
		b.addGroup(&groups[i])
	}
	for i := range groups {
		if parent, ok := b.groupMRN[groups[i].ParentID]; ok {
			b.contains(parent, b.groupMRN[groups[i].ID])
		}
	}
	for i := range projects {
		p := &projects[i]
		mrn := b.addProject(ctx, p)
		if mrn == "" {
			continue
		}
		if parent, ok := b.groupMRN[p.Namespace.ID]; ok {
			b.contains(parent, mrn)
		}
		b.children(ctx, p, mrn)
	}
	if err := b.lostRight(); err != nil {
		return nil, err
	}
	if b.cut {
		nameCutShort(ctx, b.result, "Not every project of some groups was read. Raise the pipeline's max_projects to read the rest, and set instance_url to GitLab's external URL.", []string{groupType}, projectType)
	}

	b.letGo(ctx)
	if b.leftOut > 0 {
		log.Info().Int("items", b.leftOut).Msg("Left out groups, projects and parts of projects that only some people may see")
	}
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("GitLab discovery completed")
	return b.result, nil
}

// list reads the groups and projects in scope. Named projects without
// named groups are read one by one, with the groups they sit in;
// otherwise each group's projects are listed, subgroups included unless
// turned off.
func (b *builder) list(ctx context.Context) ([]group, []project, error) {
	cfg := b.config
	if len(cfg.Groups) == 0 && len(cfg.Projects) > 0 {
		var groups []group
		var projects []project
		seenGroups := map[int]bool{}
		for _, path := range cfg.Projects {
			var p project
			if err := b.client.get(ctx, "/projects/"+escapeID(path), nil, &p); err != nil {
				log.Warn().Err(err).Str("project", path).Msg("Cannot read the configured GitLab project")
				b.result.NotRead = append(b.result.NotRead, pluginsdk.NotRead{Under: b.mrn(projectType, path), Type: projectType, Reason: "Some projects the pipeline names could not be read. If one is gone, take it out of the pipeline."})
				continue
			}
			if p.Archived && !cfg.IncludeArchived {
				continue
			}
			projects = append(projects, p)
			if p.Namespace.Kind == "group" && !seenGroups[p.Namespace.ID] {
				var g group
				if err := b.client.get(ctx, "/groups/"+escapeID(p.Namespace.FullPath), url.Values{"with_projects": {"false"}}, &g); err != nil {
					log.Warn().Err(err).Str("group", p.Namespace.FullPath).Msg("Cannot read the group of a configured GitLab project")
					if !refused(err) {
						b.result.NotRead = append(b.result.NotRead, notListed(b.mrn(groupType, p.Namespace.FullPath), groupType, "groups of some projects"))
					}
				} else {
					seenGroups[g.ID] = true
					groups = append(groups, g)
				}
			}
		}
		return groups, projects, nil
	}

	var roots []group
	if len(cfg.Groups) == 0 {
		var err error
		roots, err = getPaged[group](ctx, b.client, "/groups", url.Values{"top_level_only": {"true"}, "min_access_level": {"10"}}, maxGroups)
		if err != nil {
			return nil, nil, fmt.Errorf("listing your GitLab groups: %w", err)
		}
	} else {
		for _, path := range cfg.Groups {
			var g group
			if err := b.client.get(ctx, "/groups/"+escapeID(path), url.Values{"with_projects": {"false"}}, &g); err != nil {
				if isNotFound(err) {
					log.Warn().Str("group", path).Msg("Configured GitLab group does not exist, or the token cannot see it")
					b.result.NotRead = append(b.result.NotRead, pluginsdk.NotRead{Under: b.mrn(groupType, path), Type: groupType, Reason: "Some groups the pipeline names do not exist, or the token cannot see them. If one is gone, take it out of the pipeline."})
					continue
				}
				return nil, nil, fmt.Errorf("reading GitLab group %s: %w", path, err)
			}
			roots = append(roots, g)
		}
	}

	var groups []group
	var projects []project
	seenGroups := map[int]bool{}
	seenProjects := map[int]bool{}
	for i, root := range roots {
		if seenGroups[root.ID] {
			continue
		}
		seenGroups[root.ID] = true
		groups = append(groups, root)
		if cfg.IncludeSubgroups {
			subs, err := getPaged[group](ctx, b.client, "/groups/"+escapeID(fmt.Sprint(root.ID))+"/descendant_groups", nil, maxGroups)
			if err != nil {
				log.Warn().Err(err).Str("group", root.FullPath).Msg("Failed to list GitLab subgroups")
				if !refused(err) {
					b.result.NotRead = append(b.result.NotRead, notListed(b.mrn(groupType, root.FullPath), groupType, "subgroups of some groups"))
				}
			}
			for _, g := range subs {
				if !seenGroups[g.ID] {
					seenGroups[g.ID] = true
					groups = append(groups, g)
				}
			}
		}
		q := url.Values{
			"include_subgroups": {fmt.Sprint(cfg.IncludeSubgroups)},
			"with_shared":       {"false"},
			"order_by":          {"last_activity_at"},
			"sort":              {"desc"},
		}
		if !cfg.IncludeArchived {
			q.Set("archived", "false")
		}
		remaining := cfg.MaxProjects - len(projects)
		if remaining <= 0 {
			log.Warn().Int("limit", cfg.MaxProjects).Msg("Stopped listing GitLab projects at the configured limit")
			for _, r := range roots[i:] {
				b.result.NotRead = append(b.result.NotRead, pluginsdk.NotRead{Under: b.mrn(groupType, r.FullPath), Type: projectType, Reason: "The pipeline's max_projects was reached before every group was read. Raise it to read the rest."})
			}
			break
		}
		list, foreign, err := getPages[project](ctx, b.client, "/groups/"+escapeID(fmt.Sprint(root.ID))+"/projects", q, remaining)
		if err != nil {
			return nil, nil, fmt.Errorf("listing the projects of GitLab group %s: %w", root.FullPath, err)
		}
		b.cut = b.cut || foreign || len(list) >= remaining
		for _, p := range list {
			if seenProjects[p.ID] {
				continue
			}
			if len(cfg.Projects) > 0 && !slices.ContainsFunc(cfg.Projects, func(path string) bool { return strings.EqualFold(path, p.PathWithNamespace) }) {
				continue
			}
			seenProjects[p.ID] = true
			projects = append(projects, p)
		}
	}
	return groups, projects, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	// asked and forbidden count the projects asked for their issues, branches or merge requests, and those that answered 403.
	asked, forbidden map[string]int
	// cut says that a listing of projects ended before its last page.
	cut bool
	// leftOut counts the groups, projects and parts of projects left out because only some people may see them.
	leftOut int
	// left names them, for when Marmot would keep them.
	left   []leftOut
	config *Config
	client *client
	// host is the instance's host, the first level of every MRN, so two
	// instances never share an asset.
	host     string
	result   *pluginsdk.DiscoveryResult
	seen     map[string]bool
	groupMRN map[int]string
}

// mrn builds an asset's MRN from the instance host and a full path.
func (b *builder) mrn(assetType, fullPath string, more ...string) string {
	path := append([]string{b.host}, strings.Split(fullPath, "/")...)
	return b.config.AssetMRN(assetType, provider, append(path, more...)...)
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any, labels []string) bool {
	if b.seen[mrn] {
		log.Debug().Str("asset", name).Msg("Skipping asset whose MRN is already taken")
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
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "GitLab", Icon: "gitlab", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func (b *builder) contains(parent, child string) {
	if parent != "" && child != "" && parent != child {
		b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: parent, Target: child, Type: "CONTAINS"})
	}
}

// document adds a text of the asset added last.
func (b *builder) document(mrn, text string, limit int, everybody bool) {
	if strings.TrimSpace(text) == "" {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(text, limit), Source: provider,
	})
	if !everybody {
		b.result.Assets[len(b.result.Assets)-1].Metadata["text_closed_reason"] = closedReason
		return
	}
	b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openMark, Value: 1})
}

// oneLine keeps a title on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
