// Package jenkins catalogues a Jenkins controller: its folders, multibranch projects, organisation folders and jobs, its list views and its nodes, with lineage from folders to what they hold, between jobs that trigger one another and from the repositories jobs build to the jobs. It also offers tools to read builds and console logs, start, abort, enable and disable allow-listed jobs, and a trigger that reports failed and unstable builds.
package jenkins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider   = "Jenkins"
	jobType    = "Job"
	folderType = "Folder"
	viewType   = "View"
	nodeType   = "Node"

	defaultMaxDepth = 10
	maxMaxDepth     = 50
)

// Config for the Jenkins plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL      string `json:"url" label:"Jenkins URL" description:"Address of the Jenkins controller, such as https://jenkins.example.com." validate:"required"`
	Username string `json:"username" label:"Username" description:"Jenkins user the plugin signs in as." validate:"required"`
	APIToken string `json:"api_token" label:"API token" description:"API token of that user, from the Security page of the user's settings." validate:"required" sensitive:"true"`

	Folders         []string `json:"folders,omitempty" group:"Discovery" label:"Folders and jobs" description:"Only catalog these folders and jobs, by full name such as data/orders. Leave empty for the whole controller."`
	IncludeConfig   bool     `json:"include_config" group:"Discovery" label:"Job configuration" description:"Read each job's config.xml for its repositories, branches, schedules, upstream triggers and pipeline build steps. The user needs the Extended Read permission." default:"true"`
	IncludeViews    bool     `json:"include_views" group:"Discovery" label:"Views" description:"Catalog the controller's list views that list a job in scope. The All view and personal views are left out." default:"true"`
	IncludeNodes    bool     `json:"include_nodes" group:"Discovery" label:"Nodes" description:"Catalog the built-in node and the agents." default:"true"`
	DiscoverLineage bool     `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link folders to their jobs, jobs to the jobs they trigger and repositories to the jobs that build them." default:"true"`

	GitHubHosts []string          `json:"github_hosts,omitempty" group:"Advanced" label:"GitHub hosts" description:"Hosts whose repositories are linked as GitHub repositories. Add a GitHub Enterprise Server host here." default:"[\"github.com\"]"`
	GitLabHosts []string          `json:"gitlab_hosts,omitempty" group:"Advanced" label:"GitLab hosts" description:"Hosts whose repositories are linked as GitLab projects. Add a GitLab Self-Managed host here." default:"[\"gitlab.com\"]"`
	RepoZones   map[string]string `json:"repo_zones,omitempty" group:"Advanced" label:"Repository zones" description:"Marmot zone of the GitHub or GitLab pipeline that catalogs each host's repositories, as host to zone."`
	MaxDepth    int               `json:"max_depth,omitempty" group:"Advanced" label:"Folder depth" description:"How many levels of folders to read." default:"10" validate:"omitempty,min=1,max=50"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"Which jobs tools may build, abort, enable and disable. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
url: "https://jenkins.example.com"
username: "marmot"
api_token: "${JENKINS_API_TOKEN}"
folders:
  - "data"
tags:
  - "jenkins"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "jenkins",
		MarmotVersion: ">=0.13.0",
		Name:          "Jenkins",
		Description:   "Discover folders, jobs, views and nodes from Jenkins, with lineage between jobs and from the repositories they build",
		Icon:          "jenkins",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(JobFields{}, jobType, "Jenkins job metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Jenkins folder metadata fields"),
			pluginsdk.AssetSchemaOf(ViewFields{}, viewType, "Jenkins view metadata fields"),
			pluginsdk.AssetSchemaOf(NodeFields{}, nodeType, "Jenkins node metadata fields"),
		},
	}
}

// Source implements the Jenkins plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if _, err := parseBaseURL(config.URL); err != nil {
		return nil, err
	}
	// ApplyDefaults sets these too; they are repeated so the defaults never depend on a struct tag alone (R-PLUGIN-2, R-PLUGIN-3).
	for key, dst := range map[string]*bool{"include_config": &config.IncludeConfig, "include_views": &config.IncludeViews, "include_nodes": &config.IncludeNodes, "discover_lineage": &config.DiscoverLineage} {
		if _, set := rawConfig[key]; !set {
			*dst = true
		}
	}
	if _, set := rawConfig["github_hosts"]; !set {
		config.GitHubHosts = []string{"github.com"}
	}
	if _, set := rawConfig["gitlab_hosts"]; !set {
		config.GitLabHosts = []string{"gitlab.com"}
	}
	if config.MaxDepth == 0 {
		config.MaxDepth = defaultMaxDepth
	}
	if config.MaxDepth < 1 || config.MaxDepth > maxMaxDepth {
		return nil, fmt.Errorf("max_depth must be between 1 and %d", maxMaxDepth)
	}
	for i, f := range config.Folders {
		f = strings.Trim(strings.TrimSpace(f), "/")
		if err := checkFullName(f); err != nil {
			return nil, fmt.Errorf("folders: %w", err)
		}
		config.Folders[i] = f
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// checkFullName refuses a full name that is empty, has an empty, . or .. segment, or holds a control character.
func checkFullName(name string) error {
	if name == "" {
		return errors.New("a job name is empty")
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%q is not a job's full name", name)
		}
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%q holds a control character", name)
		}
	}
	return nil
}

func newConfiguredClient(ctx context.Context, config *Config) *client {
	base, _ := parseBaseURL(config.URL)
	return newClient(pluginsdk.HTTPClient(ctx), base, config.Username, config.APIToken)
}

// Validate validates the plugin configuration without calling Jenkins.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config *Config
	client *client
	repos  repoMapper
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
	// jobs maps the full name of every catalogued folder and job to its MRN.
	jobs map[string]string
	// pending are job-to-job links, made once every job is known.
	pending []jobLink
}

type jobLink struct {
	folder, from, ref string
	downstream        bool
}

// Discover catalogues the controller's folders, jobs, views and nodes.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config: config,
		client: newConfiguredClient(ctx, config),
		repos:  repoMapper{githubHosts: config.GitHubHosts, gitlabHosts: config.GitLabHosts, zones: config.RepoZones},
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		edges:  map[string]bool{},
		jobs:   map[string]string{},
	}
	if err := d.walk(ctx, "", "", 1); err != nil {
		return nil, err
	}
	for _, want := range config.Folders {
		if _, ok := d.jobs[want]; !ok {
			log.Warn().Str("folder", want).Msg("Configured folder or job is not on the Jenkins controller, or the user cannot see it")
		}
	}
	if config.DiscoverLineage {
		d.linkJobs()
	}
	if config.IncludeViews {
		if err := d.discoverViews(ctx); err != nil {
			return nil, err
		}
	}
	if config.IncludeNodes {
		if err := d.discoverNodes(ctx); err != nil {
			return nil, err
		}
	}
	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Jenkins discovery completed")
	return d.result, nil
}

// inScope reports whether an item is catalogued, and whether discovery must look inside it to reach one that is.
func (d *discovery) inScope(fullName string) (catalog, descend bool) {
	if len(d.config.Folders) == 0 {
		return true, true
	}
	for _, f := range d.config.Folders {
		if fullName == f || strings.HasPrefix(fullName, f+"/") {
			return true, true
		}
		if strings.HasPrefix(f, fullName+"/") {
			descend = true
		}
	}
	return false, descend
}

// walk catalogues the items of a folder, then the items of each folder inside it.
func (d *discovery) walk(ctx context.Context, folder, folderMRN string, depth int) error {
	items, err := d.client.listItems(ctx, folder)
	if err != nil {
		if folder == "" {
			return fmt.Errorf("listing Jenkins jobs: %w", err)
		}
		return fmt.Errorf("listing the jobs of Jenkins folder %s: %w", folder, err)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	for _, it := range items {
		if it.FullName == "" {
			it.FullName = joinName(folder, it.Name)
		}
		catalog, descend := d.inScope(it.FullName)
		mrnValue := ""
		if catalog {
			mrnValue, err = d.addItem(ctx, folder, it)
			if err != nil {
				return err
			}
			if folderMRN != "" && d.config.DiscoverLineage {
				d.link(folderMRN, mrnValue, "CONTAINS")
			}
		}
		if it.isFolder() && descend {
			if depth >= d.config.MaxDepth {
				log.Warn().Str("folder", it.FullName).Int("max_depth", d.config.MaxDepth).Msg("Not reading a Jenkins folder below the configured depth")
				continue
			}
			if err := d.walk(ctx, it.FullName, mrnValue, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func joinName(folder, name string) string {
	if folder == "" {
		return name
	}
	return folder + "/" + name
}

// jobKind names what kind of item a Jenkins class is.
func jobKind(class string, folder bool) string {
	switch class {
	case "hudson.model.FreeStyleProject":
		return "freestyle"
	case "org.jenkinsci.plugins.workflow.job.WorkflowJob":
		return "pipeline"
	case "hudson.matrix.MatrixProject":
		return "matrix"
	case "org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject":
		return "multibranch"
	case "jenkins.branch.OrganizationFolder":
		return "organization_folder"
	case "com.cloudbees.hudson.plugins.folder.Folder":
		return "folder"
	}
	if folder {
		return "folder"
	}
	return "other"
}

// addItem catalogues one folder or job and queues its links.
func (d *discovery) addItem(ctx context.Context, folder string, it item) (string, error) {
	kind := jobKind(it.Class, it.isFolder())
	assetType := jobType
	if it.isFolder() {
		assetType = folderType
	}
	mrnValue := d.config.AssetMRN(assetType, provider, strings.Split(it.FullName, "/")...)
	d.jobs[it.FullName] = mrnValue

	metadata := map[string]any{"full_name": it.FullName, "job_kind": kind}
	setString(metadata, "job_class", it.Class)

	var cfg *jobConfig
	// A plain folder's config holds nothing discovery reads.
	if d.config.IncludeConfig && kind != "folder" {
		data, err := d.client.getConfigXML(ctx, it.FullName)
		if err != nil {
			return "", fmt.Errorf("reading the config.xml of Jenkins job %s (turn include_config off if the user lacks Extended Read): %w", it.FullName, err)
		}
		cfg, err = readJobConfig(data)
		if err != nil {
			return "", fmt.Errorf("reading the config.xml of Jenkins job %s: %w", it.FullName, err)
		}
	}

	if !it.isFolder() {
		setBool(metadata, "disabled", it.Disabled)
		setBool(metadata, "buildable", it.Buildable)
		setBool(metadata, "concurrent_build", it.ConcurrentBuild)
		setString(metadata, "label_expression", it.LabelExpression)
		if params := paramMetadata(it.params()); len(params) > 0 {
			metadata["parameters"] = params
		}
		if it.LastCompletedBuild != nil {
			setString(metadata, "last_build_result", it.LastCompletedBuild.Result)
		}
	}

	if cfg != nil {
		setString(metadata, "scm_type", cfg.SCMType)
		setString(metadata, "scm_owner", cfg.SCMOwner)
		setString(metadata, "script_path", cfg.ScriptPath)
		if !it.isFolder() {
			setString(metadata, "schedule", cfg.Schedule)
			setString(metadata, "poll_schedule", cfg.PollSchedule)
			if len(cfg.Branches) > 0 {
				metadata["branches"] = cfg.Branches
			}
		}
		var urls []string
		for _, r := range cfg.Remotes {
			u := r.URL
			if u == "" {
				u = githubRepoURL(r)
			}
			if u = cleanAddress(u, true); u != "" {
				urls = appendUnique(urls, u)
			}
			if d.config.DiscoverLineage {
				if repo, ok := d.repos.repoMRN(r); ok {
					d.link(repo, mrnValue, "FEEDS")
				}
			}
		}
		if len(urls) > 0 {
			metadata["repository_urls"] = urls
		}
		for _, ref := range cfg.UpstreamRefs {
			d.pending = append(d.pending, jobLink{folder: folder, from: it.FullName, ref: ref, downstream: false})
		}
		for _, ref := range cfg.BuildSteps {
			// The build step starts ref from this job, so this job is upstream.
			d.pending = append(d.pending, jobLink{folder: folder, from: it.FullName, ref: ref, downstream: true})
		}
	}
	for _, up := range it.UpstreamProjects {
		d.pending = append(d.pending, jobLink{from: it.FullName, ref: "/" + up.FullName})
	}
	for _, down := range it.DownstreamProjects {
		d.pending = append(d.pending, jobLink{from: it.FullName, ref: "/" + down.FullName, downstream: true})
	}

	name := it.FullName
	asset := pluginsdk.Asset{
		MRN:           &mrnValue,
		Name:          &name,
		Type:          assetType,
		Providers:     []string{provider},
		Metadata:      metadata,
		Tags:          d.config.Tags,
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Jenkins", URL: d.client.itemURL(it.FullName)}},
	}
	if desc := strings.TrimSpace(it.Description); desc != "" {
		asset.Description = &desc
	}
	d.result.Assets = append(d.result.Assets, asset)
	return mrnValue, nil
}

func githubRepoURL(r repoRef) string {
	if r.Owner == "" || r.Repo == "" {
		return ""
	}
	host := "github.com"
	if r.APIURL != "" {
		if h, _, ok := parseRepoURL(r.APIURL + "/x/y"); ok && h != "api.github.com" {
			host = h
		}
	}
	return "https://" + host + "/" + r.Owner + "/" + r.Repo
}

// linkJobs turns the queued job references into DEPENDS_ON edges from the upstream job to the downstream one. A job outside the catalogued set gets no edge.
func (d *discovery) linkJobs() {
	for _, l := range d.pending {
		target := resolveJobRef(l.folder, l.ref)
		if _, ok := d.jobs[target]; !ok && l.folder != "" && !strings.HasPrefix(l.ref, "/") {
			// Jenkins falls back to reading a relative name from the top.
			target = resolveJobRef("", l.ref)
		}
		targetMRN, ok := d.jobs[target]
		if !ok {
			log.Debug().Str("job", l.from).Str("reference", l.ref).Msg("Jenkins job reference names no catalogued job")
			continue
		}
		fromMRN := d.jobs[l.from]
		// downstream marks a reference to a job this one starts; the others name a job that starts this one.
		if l.downstream {
			d.link(fromMRN, targetMRN, "DEPENDS_ON")
		} else {
			d.link(targetMRN, fromMRN, "DEPENDS_ON")
		}
	}
}

// secretParam reports whether a parameter type holds a secret, whose default is never catalogued.
func secretParam(p paramDef) bool {
	for _, s := range []string{p.Type, p.Class} {
		ls := strings.ToLower(s)
		if strings.Contains(ls, "password") || strings.Contains(ls, "credentials") || strings.Contains(ls, "secret") {
			return true
		}
	}
	return false
}

func paramMetadata(defs []paramDef) []map[string]any {
	var out []map[string]any
	for _, p := range defs {
		m := map[string]any{"name": p.Name, "type": p.Type}
		setString(m, "description", p.Description)
		if len(p.Choices) > 0 {
			m["choices"] = p.Choices
		}
		if !secretParam(p) && p.DefaultValue != nil && p.DefaultValue.Value != nil {
			switch v := p.DefaultValue.Value.(type) {
			case string, bool, float64:
				m["default"] = v
			}
		}
		out = append(out, m)
	}
	return out
}

func (d *discovery) discoverViews(ctx context.Context) error {
	views, err := d.client.listViews(ctx)
	if err != nil {
		return fmt.Errorf("listing Jenkins views: %w", err)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	for _, v := range views {
		// The all view repeats every job, and a My View differs from user to user.
		if v.Class == "hudson.model.AllView" || v.Class == "hudson.model.MyView" {
			continue
		}
		var jobs []string
		for _, j := range v.Jobs {
			if _, ok := d.jobs[j.FullName]; ok {
				jobs = append(jobs, j.FullName)
			}
		}
		if len(d.config.Folders) > 0 && len(jobs) == 0 {
			continue
		}
		sort.Strings(jobs)
		metadata := map[string]any{}
		setString(metadata, "view_class", v.Class)
		if len(jobs) > 0 {
			metadata["jobs"] = jobs
		}
		mrnValue := d.config.AssetMRN(viewType, provider, v.Name)
		name := v.Name
		asset := pluginsdk.Asset{
			MRN: &mrnValue, Name: &name, Type: viewType, Providers: []string{provider}, Metadata: metadata, Tags: d.config.Tags,
			ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Jenkins", URL: d.client.base.String() + "/view/" + url.PathEscape(v.Name) + "/"}},
		}
		if desc := strings.TrimSpace(v.Description); desc != "" {
			asset.Description = &desc
		}
		d.result.Assets = append(d.result.Assets, asset)
	}
	return nil
}

func (d *discovery) discoverNodes(ctx context.Context) error {
	computers, err := d.client.listComputers(ctx)
	if err != nil {
		return fmt.Errorf("listing Jenkins nodes: %w", err)
	}
	sort.Slice(computers, func(i, j int) bool { return computers[i].DisplayName < computers[j].DisplayName })
	for _, c := range computers {
		kind := "agent"
		self := c.DisplayName
		if strings.HasSuffix(c.Class, "$MasterComputer") {
			kind = "built_in"
			self = "built-in"
		}
		var labels []string
		for _, l := range c.AssignedLabels {
			if l.Name != self && l.Name != c.DisplayName {
				labels = append(labels, l.Name)
			}
		}
		sort.Strings(labels)
		metadata := map[string]any{"node_kind": kind, "num_executors": c.NumExecutors}
		setString(metadata, "node_class", c.Class)
		if len(labels) > 0 {
			metadata["labels"] = labels
		}
		mrnValue := d.config.AssetMRN(nodeType, provider, c.DisplayName)
		name := c.DisplayName
		asset := pluginsdk.Asset{MRN: &mrnValue, Name: &name, Type: nodeType, Providers: []string{provider}, Metadata: metadata, Tags: d.config.Tags}
		if desc := strings.TrimSpace(c.Description); desc != "" {
			asset.Description = &desc
		}
		d.result.Assets = append(d.result.Assets, asset)
	}
	return nil
}

// link records an edge once.
func (d *discovery) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func setString(m map[string]any, key, value string) {
	if value = strings.TrimSpace(value); value != "" {
		m[key] = value
	}
}

func setBool(m map[string]any, key string, value *bool) {
	if value != nil {
		m[key] = *value
	}
}

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
