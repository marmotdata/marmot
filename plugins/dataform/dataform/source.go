// Package dataform catalogues Google Cloud Dataform: each repository, each workflow config and the tables, views and assertions of each repository's released compilation, with lineage between the tables, from workflow configs to the tables they build and from tables to the assertions that test them. Tables and views carry the bigquery plugin's MRNs, so Dataform describes the same assets BigQuery reports. Optionally it adds the table lineage Google Cloud's Data Lineage API recorded. It also offers tools to read workflow invocations, run a workflow config and cancel an invocation, and a trigger that reports failed invocations.
package dataform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"golang.org/x/oauth2"
)

// Config for the Dataform plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.GCPConfig  `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	ProjectID string `json:"project_id" label:"Project ID" description:"Google Cloud project that holds the Dataform repositories." validate:"required"`
	Location  string `json:"location" label:"Location" description:"Region the repositories are in, such as us-central1." validate:"required"`

	Repositories      []string `json:"repositories,omitempty" group:"Discovery" label:"Repositories" description:"Only catalog these repositories, by ID. Leave empty for every repository in the location."`
	ReleaseConfigs    []string `json:"release_configs,omitempty" group:"Discovery" label:"Release configs" description:"Only read the compiled actions of these release configs, by ID, and only catalog the workflow configs that run them. Leave empty for every release config."`
	IncludeWorkflows  bool     `json:"include_workflow_configs" group:"Discovery" label:"Workflow configs" description:"Catalog each workflow config, with lineage to the tables it builds." default:"true"`
	IncludeAssertions bool     `json:"include_assertions" group:"Discovery" label:"Assertions" description:"Catalog each assertion, with lineage from the tables it tests." default:"true"`
	IncludeColumns    bool     `json:"include_columns" group:"Discovery" label:"Columns" description:"Send the column descriptions written in Dataform as each table's columns." default:"true"`

	UseDataLineageAPI bool   `json:"use_data_lineage_api" group:"Discovery" label:"Data Lineage API" description:"Also read the table lineage Google Cloud's Data Lineage API recorded for the tables Dataform builds and reads, including jobs Dataform did not run. Needs the Data Lineage API enabled." default:"false"`
	LineageLocation   string `json:"lineage_location,omitempty" group:"Advanced" label:"Data Lineage location" description:"Location the Data Lineage API keeps BigQuery lineage in, such as us or eu, which is the location of the datasets. Defaults to the Dataform location."`
	MaxLineageLinks   int    `json:"max_lineage_links,omitempty" group:"Advanced" label:"Most Data Lineage links" description:"Stop reading Data Lineage links after this many in one run, with a warning in the log." default:"1000" validate:"omitempty,min=1,max=10000"`
	BigQueryZone      string `json:"bigquery_zone,omitempty" group:"Advanced" label:"BigQuery zone" description:"Zone of the BigQuery pipeline that catalogs the same tables, so both describe one asset. Leave empty when that pipeline has no zone."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"Which workflow configs tools may run and cancel. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
project_id: "analytics-prod"
location: "us-central1"
credentials:
  credentials_file: "/etc/marmot/gcp-service-account.json"
use_data_lineage_api: true
lineage_location: "us"
tags:
  - "dataform"
`

const defaultMaxLineageLinks = 1000

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "dataform",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		// Tables and views belong to BigQuery: the bigquery plugin's description, schema and metadata win where both describe one.
		Federates:   true,
		Name:        "Google Cloud Dataform",
		Description: "Discover Dataform repositories, workflow configs, tables and assertions, with lineage between BigQuery tables",
		Icon:        "dataform",
		Category:    "orchestration",
		Status:      "experimental",
		Features:    []string{"Assets", "Lineage"},
		ConfigSpec:  pluginsdk.DeriveSpec(Config{}),
		SignIn:      []pluginsdk.SignInMethod{pluginsdk.GCPIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(RepositoryFields{}, repositoryType, "Dataform repository metadata fields"),
			pluginsdk.AssetSchemaOf(WorkflowFields{}, workflowType, "Dataform workflow config metadata fields"),
			pluginsdk.AssetSchemaOf(TableFields{}, bigQueryTableType, "Metadata Dataform adds to the BigQuery tables and views it builds"),
			pluginsdk.AssetSchemaOf(AssertionFields{}, assertionType, "Dataform assertion metadata fields"),
			pluginsdk.AssetSchemaOf(ProcessFields{}, processType, "Data Lineage process metadata fields"),
		},
	}
}

// Source implements the Dataform plugin.
type Source struct {
	// dataformURL and lineageURL are the API roots; empty is Google's. Tests point them at a fake.
	dataformURL string
	lineageURL  string
	// tokenSource replaces the configured credentials in tests.
	tokenSource oauth2.TokenSource
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// idPattern is the shape of a Dataform resource ID, so a value that passes it is one path segment.
const idPattern = `[A-Za-z0-9_-]+`

var idRegexp = regexp.MustCompile(`^` + idPattern + `$`)

// locationRegexp and projectRegexp keep the config's project and location to one path segment each.
var (
	locationRegexp = regexp.MustCompile(`^[a-z0-9-]+$`)
	projectRegexp  = regexp.MustCompile(`^[a-z0-9.:-]+$`)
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
	if config.MaxLineageLinks == 0 {
		config.MaxLineageLinks = defaultMaxLineageLinks
	}
	if config.LineageLocation == "" {
		config.LineageLocation = config.Location
	}
	if !projectRegexp.MatchString(config.ProjectID) {
		return nil, fmt.Errorf("project_id: %q is not a Google Cloud project ID", config.ProjectID)
	}
	for key, loc := range map[string]string{"location": config.Location, "lineage_location": config.LineageLocation} {
		if !locationRegexp.MatchString(loc) {
			return nil, fmt.Errorf("%s: %q is not a Google Cloud location", key, loc)
		}
	}
	for _, id := range append(slices.Clone(config.Repositories), config.ReleaseConfigs...) {
		if !idRegexp.MatchString(id) {
			return nil, fmt.Errorf("%q is not a Dataform repository or release config ID", id)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	if err := config.GCPConfig.Federate(rawConfig); err != nil {
		return nil, err
	}
	return config, nil
}

// Validate validates the plugin configuration without calling Google.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

func (s *Source) dataform(ctx context.Context, config *Config, scope string) (*dataformClient, error) {
	httpClient, err := s.newHTTPClient(ctx, config, scope)
	if err != nil {
		return nil, err
	}
	base := s.dataformURL
	if base == "" {
		base = defaultDataformURL
	}
	return &dataformClient{client: newClient(httpClient, base), project: config.ProjectID, location: config.Location}, nil
}

func (s *Source) lineage(ctx context.Context, config *Config) (*lineageClient, error) {
	httpClient, err := s.newHTTPClient(ctx, config, cloudPlatformReadOnly)
	if err != nil {
		return nil, err
	}
	base := s.lineageURL
	if base == "" {
		base = defaultLineageURL
	}
	return &lineageClient{client: newClient(httpClient, base), project: config.ProjectID, location: config.LineageLocation}, nil
}

// discovery collects one run's assets and edges.
type discovery struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	assets map[string]bool
	edges  map[string]int
	// tables maps a BigQuery table's Data Lineage name to the type and MRN this run gave it.
	tables map[string]tableRef
	// declared holds the Data Lineage names of the tables Dataform reads without building, for the Data Lineage search.
	declared map[string]bool
}

type tableRef struct {
	assetType string
	mrn       string
}

// Discover catalogues the location's repositories, their workflow configs and what their released compilations build.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.dataform(ctx, config, cloudPlatformReadOnly)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config:   config,
		result:   &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		assets:   map[string]bool{},
		edges:    map[string]int{},
		tables:   map[string]tableRef{},
		declared: map[string]bool{},
	}

	repos, err := c.listRepositories(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Dataform repositories in %s: %w", c.parent(), err)
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
	for _, want := range config.Repositories {
		if !slices.ContainsFunc(repos, func(r repository) bool { return lastSegment(r.Name) == want }) {
			log.Warn().Str("repository", want).Msg("Configured repository is not in the Dataform location, or the credentials cannot see it")
		}
	}
	for _, repo := range repos {
		if len(config.Repositories) > 0 && !slices.Contains(config.Repositories, lastSegment(repo.Name)) {
			continue
		}
		if err := d.discoverRepository(ctx, c, repo); err != nil {
			return nil, err
		}
	}

	if config.UseDataLineageAPI {
		lc, err := s.lineage(ctx, config)
		if err != nil {
			return nil, err
		}
		if err := d.discoverDataLineage(ctx, lc); err != nil {
			return nil, err
		}
	}

	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Dataform discovery completed")
	return d.result, nil
}

// compiled is the action list of one compilation result.
type compiled struct {
	name    string
	actions []action
	byKey   map[string]*action
}

func (d *discovery) discoverRepository(ctx context.Context, c *dataformClient, repo repository) error {
	repoID := lastSegment(repo.Name)
	releases, err := c.listReleaseConfigs(ctx, repo.Name)
	if err != nil {
		return fmt.Errorf("listing the release configs of Dataform repository %s: %w", repoID, err)
	}
	sort.Slice(releases, func(i, j int) bool { return releases[i].Name < releases[j].Name })
	var kept []releaseConfig
	for _, rc := range releases {
		if len(d.config.ReleaseConfigs) == 0 || slices.Contains(d.config.ReleaseConfigs, lastSegment(rc.Name)) {
			kept = append(kept, rc)
		}
	}

	// Each release config's current compilation is what its workflow configs run. A repository with no release falls back to its newest compilation outside a workspace.
	results := map[string]*compiled{}
	var order []*compiled
	load := func(name string) (*compiled, error) {
		if cr, ok := results[name]; ok {
			return cr, nil
		}
		actions, err := c.compilationActions(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("reading the actions of compilation result %s: %w", name, err)
		}
		cr := &compiled{name: name, actions: actions, byKey: map[string]*action{}}
		for i := range cr.actions {
			a := &cr.actions[i]
			if a.Target.Database == "" {
				a.Target.Database = d.config.ProjectID
			}
			cr.byKey[a.Target.String()] = a
		}
		results[name] = cr
		order = append(order, cr)
		return cr, nil
	}
	for _, rc := range kept {
		if rc.ReleaseCompilationResult == "" {
			continue
		}
		if _, err := load(rc.ReleaseCompilationResult); err != nil {
			return err
		}
	}
	if len(order) == 0 && len(d.config.ReleaseConfigs) == 0 {
		latest, err := c.latestCompilationResults(ctx, repo.Name)
		if err != nil {
			return fmt.Errorf("listing the compilation results of Dataform repository %s: %w", repoID, err)
		}
		for _, cr := range latest {
			if cr.Workspace == "" && len(cr.CompilationErrors) == 0 {
				if _, err := load(cr.Name); err != nil {
					return err
				}
				break
			}
		}
	}

	repoMRN := d.config.AssetMRN(repositoryType, provider, d.config.ProjectID, d.config.Location, repoID)
	name := repoID
	if repo.DisplayName != "" {
		name = repo.DisplayName
	}
	d.addAsset(pluginsdk.Asset{MRN: &repoMRN, Name: &name, Type: repositoryType, Providers: []string{provider}, Metadata: repositoryMetadata(d.config, repo, kept)})

	for _, cr := range order {
		d.addActions(repoID, repoMRN, cr)
	}

	if !d.config.IncludeWorkflows {
		return nil
	}
	workflows, err := c.listWorkflowConfigs(ctx, repo.Name)
	if err != nil {
		return fmt.Errorf("listing the workflow configs of Dataform repository %s: %w", repoID, err)
	}
	sort.Slice(workflows, func(i, j int) bool { return workflows[i].Name < workflows[j].Name })
	for _, wc := range workflows {
		i := slices.IndexFunc(kept, func(rc releaseConfig) bool { return rc.Name == wc.ReleaseConfig })
		if i < 0 {
			// Its release config is left out by release_configs, or gone.
			continue
		}
		rc := kept[i]
		wcMRN := d.config.AssetMRN(workflowType, provider, d.config.ProjectID, d.config.Location, repoID, lastSegment(wc.Name))
		wcName := lastSegment(wc.Name)
		d.addAsset(pluginsdk.Asset{MRN: &wcMRN, Name: &wcName, Type: workflowType, Providers: []string{provider}, Metadata: workflowMetadata(repoID, wc, rc), Tags: d.config.Tags})
		d.link(repoMRN, wcMRN, "CONTAINS", "")
		if cr, ok := results[rc.ReleaseCompilationResult]; ok && rc.ReleaseCompilationResult != "" {
			for _, a := range selectActions(cr, wc.InvocationConfig) {
				if ref, ok := d.tables[bigQueryFQN(a.Target)]; ok {
					d.link(wcMRN, ref.mrn, "PRODUCES", "")
				}
			}
		}
	}
	return nil
}

// outputDescriptor returns what an action builds in BigQuery, if it builds a table or view.
func outputDescriptor(a *action) (relationType string, desc *relationDescriptor, tags []string, ok bool) {
	switch {
	case a.Relation != nil:
		return a.Relation.RelationType, a.Relation.RelationDescriptor, a.Relation.Tags, true
	case a.Operations != nil && a.Operations.HasOutput:
		return "OPERATIONS", a.Operations.RelationDescriptor, a.Operations.Tags, true
	}
	return "", nil, nil, false
}

func (d *discovery) addActions(repoID, repoMRN string, cr *compiled) {
	for i := range cr.actions {
		a := &cr.actions[i]
		relationType, desc, tags, ok := outputDescriptor(a)
		if !ok {
			if a.Declaration != nil {
				d.declared[bigQueryFQN(a.Target)] = true
			}
			continue
		}
		fqn := bigQueryFQN(a.Target)
		if _, seen := d.tables[fqn]; seen {
			// An earlier release config built the same table.
			continue
		}
		assetType := bigQueryAssetType(relationType)
		mrnValue := bigQueryTableMRN(assetType, d.config.BigQueryZone, a.Target.Database, a.Target.Schema, a.Target.Name)
		d.tables[fqn] = tableRef{assetType: assetType, mrn: mrnValue}
		name := a.Target.Name
		asset := pluginsdk.Asset{
			MRN: &mrnValue, Name: &name, Type: assetType, Providers: []string{bigQueryProvider},
			Metadata: tableMetadata(repoID, a, relationType),
			Tags:     mergeTags(tags, d.config.Tags),
		}
		if desc != nil && desc.Description != "" {
			asset.Description = &desc.Description
		}
		if d.config.IncludeColumns && desc != nil {
			if cols := columns(desc); len(cols) > 0 {
				if err := pluginsdk.SetColumns(&asset, cols); err != nil {
					panic(fmt.Sprintf("encoding columns: %v", err))
				}
			}
		}
		d.addAsset(asset)
	}

	for i := range cr.actions {
		a := &cr.actions[i]
		if _, _, _, ok := outputDescriptor(a); ok {
			ref := d.tables[bigQueryFQN(a.Target)]
			for _, up := range d.upstream(cr, a) {
				d.link(up, ref.mrn, "DEPENDS_ON", "")
			}
		}
	}

	if !d.config.IncludeAssertions {
		return
	}
	for i := range cr.actions {
		a := &cr.actions[i]
		if a.Assertion == nil {
			continue
		}
		mrnValue := d.config.AssetMRN(assertionType, provider, a.Target.Database, a.Target.Schema, a.Target.Name)
		if d.assets[mrnValue] {
			continue
		}
		name := a.Target.Name
		asset := pluginsdk.Asset{
			MRN: &mrnValue, Name: &name, Type: assertionType, Providers: []string{provider},
			Metadata: assertionMetadata(repoID, a),
			Tags:     mergeTags(a.Assertion.Tags, d.config.Tags),
		}
		if desc := a.Assertion.RelationDescriptor; desc != nil && desc.Description != "" {
			asset.Description = &desc.Description
		}
		d.addAsset(asset)
		d.link(repoMRN, mrnValue, "CONTAINS", "")
		for _, tested := range testedTargets(a) {
			d.link(d.targetMRN(cr, tested), mrnValue, "DEPENDS_ON", "")
		}
	}
}

// upstream returns the MRNs of the tables an action reads, looking through operations that build nothing to what they depend on.
func (d *discovery) upstream(cr *compiled, a *action) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(deps []target)
	walk = func(deps []target) {
		for _, dep := range deps {
			if dep.Database == "" {
				dep.Database = d.config.ProjectID
			}
			key := dep.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			if da, ok := cr.byKey[key]; ok {
				switch {
				case da.Operations != nil && !da.Operations.HasOutput:
					walk(da.Operations.DependencyTargets)
					continue
				case da.Assertion != nil:
					// Depending on an assertion orders the run; no data flows from it.
					continue
				case da.Relation == nil && da.Operations == nil && da.Declaration == nil:
					// A notebook, data preparation or unit test, which Marmot does not catalog.
					continue
				}
			}
			out = append(out, d.targetMRN(cr, dep))
		}
	}
	walk(dependencies(a))
	return out
}

func dependencies(a *action) []target {
	switch {
	case a.Relation != nil:
		return a.Relation.DependencyTargets
	case a.Operations != nil:
		return a.Operations.DependencyTargets
	case a.Assertion != nil:
		return a.Assertion.DependencyTargets
	}
	return nil
}

// targetMRN names a target as BigQuery does: with the type of the relation the compilation builds there, and as a table otherwise, which is what a declared source usually is.
func (d *discovery) targetMRN(cr *compiled, t target) string {
	if t.Database == "" {
		t.Database = d.config.ProjectID
	}
	if ref, ok := d.tables[bigQueryFQN(t)]; ok {
		return ref.mrn
	}
	assetType := bigQueryTableType
	if a, ok := cr.byKey[t.String()]; ok && a.Relation != nil {
		assetType = bigQueryAssetType(a.Relation.RelationType)
	}
	return bigQueryTableMRN(assetType, d.config.BigQueryZone, t.Database, t.Schema, t.Name)
}

// testedTargets is the table an assertion tests: its parent action when Dataform generated it from a table's config, otherwise what its query reads.
func testedTargets(a *action) []target {
	if a.Assertion.ParentAction != nil && a.Assertion.ParentAction.Name != "" {
		return []target{*a.Assertion.ParentAction}
	}
	return a.Assertion.DependencyTargets
}

// selectActions returns the actions a workflow config runs that build a table or view: all of them when it names no targets or tags, otherwise those it names, with their dependencies or dependents when it includes them. Disabled actions do not run.
func selectActions(cr *compiled, ic *invocationConfig) []*action {
	var out []*action
	if ic == nil || (len(ic.IncludedTargets) == 0 && len(ic.IncludedTags) == 0) {
		for i := range cr.actions {
			a := &cr.actions[i]
			if _, _, _, ok := outputDescriptor(a); ok && !disabled(a) {
				out = append(out, a)
			}
		}
		return out
	}
	picked := map[string]bool{}
	for i := range cr.actions {
		a := &cr.actions[i]
		if matchesTarget(a.Target, ic.IncludedTargets) || hasTag(a, ic.IncludedTags) {
			picked[a.Target.String()] = true
		}
	}
	if ic.TransitiveDependenciesIncluded {
		queue := slices.Collect(func(yield func(string) bool) {
			for k := range picked {
				if !yield(k) {
					return
				}
			}
		})
		for len(queue) > 0 {
			key := queue[0]
			queue = queue[1:]
			a, ok := cr.byKey[key]
			if !ok {
				continue
			}
			for _, dep := range dependencies(a) {
				if dep.Database == "" {
					dep.Database = a.Target.Database
				}
				if k := dep.String(); !picked[k] {
					picked[k] = true
					queue = append(queue, k)
				}
			}
		}
	}
	if ic.TransitiveDependentsIncluded {
		for changed := true; changed; {
			changed = false
			for i := range cr.actions {
				a := &cr.actions[i]
				if picked[a.Target.String()] {
					continue
				}
				for _, dep := range dependencies(a) {
					if dep.Database == "" {
						dep.Database = a.Target.Database
					}
					if picked[dep.String()] {
						picked[a.Target.String()] = true
						changed = true
						break
					}
				}
			}
		}
	}
	for i := range cr.actions {
		a := &cr.actions[i]
		if _, _, _, ok := outputDescriptor(a); ok && picked[a.Target.String()] && !disabled(a) {
			out = append(out, a)
		}
	}
	return out
}

func matchesTarget(t target, wants []target) bool {
	for _, w := range wants {
		if w.Name == t.Name && (w.Schema == "" || w.Schema == t.Schema) && (w.Database == "" || w.Database == t.Database) {
			return true
		}
	}
	return false
}

func hasTag(a *action, tags []string) bool {
	if len(tags) == 0 {
		return false
	}
	_, _, actionTags, _ := outputDescriptor(a)
	if a.Assertion != nil {
		actionTags = a.Assertion.Tags
	}
	for _, t := range actionTags {
		if slices.Contains(tags, t) {
			return true
		}
	}
	return false
}

func disabled(a *action) bool {
	switch {
	case a.Relation != nil:
		return a.Relation.Disabled
	case a.Operations != nil:
		return a.Operations.Disabled
	case a.Assertion != nil:
		return a.Assertion.Disabled
	}
	return false
}

// column is a column Dataform documents. Dataform knows a column's description but not its type, so the type is unknown and BigQuery's own schema wins where both describe the table.
type column struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Description string `json:"description,omitempty"`
}

func columns(desc *relationDescriptor) []column {
	var out []column
	for _, c := range desc.Columns {
		if len(c.Path) == 0 {
			continue
		}
		out = append(out, column{Name: strings.Join(c.Path, "."), DataType: "unknown", Description: c.Description})
	}
	return out
}

func repositoryMetadata(config *Config, repo repository, releases []releaseConfig) map[string]any {
	m := map[string]any{
		"repository_id": lastSegment(repo.Name),
		"project_id":    config.ProjectID,
		"location":      config.Location,
	}
	setString(m, "display_name", repo.DisplayName)
	setString(m, "service_account", repo.ServiceAccount)
	setString(m, "created_at", repo.CreateTime)
	if repo.GitRemoteSettings != nil {
		setString(m, "git_remote_url", cleanAddress(repo.GitRemoteSettings.URL, true))
		setString(m, "default_branch", repo.GitRemoteSettings.DefaultBranch)
	}
	if len(repo.Labels) > 0 {
		m["labels"] = repo.Labels
	}
	var ids []string
	for _, rc := range releases {
		ids = append(ids, lastSegment(rc.Name))
	}
	if len(ids) > 0 {
		m["release_configs"] = ids
	}
	return m
}

func workflowMetadata(repoID string, wc workflowConfig, rc releaseConfig) map[string]any {
	m := map[string]any{
		"workflow_config_id": lastSegment(wc.Name),
		"repository":         repoID,
		"release_config":     lastSegment(rc.Name),
	}
	setString(m, "cron_schedule", wc.CronSchedule)
	setString(m, "time_zone", wc.TimeZone)
	setString(m, "git_commitish", rc.GitCommitish)
	setString(m, "created_at", wc.CreateTime)
	if wc.Disabled {
		m["disabled"] = true
	}
	if ic := wc.InvocationConfig; ic != nil {
		if len(ic.IncludedTags) > 0 {
			m["included_tags"] = ic.IncludedTags
		}
		if len(ic.IncludedTargets) > 0 {
			var ts []string
			for _, t := range ic.IncludedTargets {
				ts = append(ts, t.String())
			}
			m["included_targets"] = ts
		}
		if ic.TransitiveDependenciesIncluded {
			m["include_dependencies"] = true
		}
		if ic.TransitiveDependentsIncluded {
			m["include_dependents"] = true
		}
		if ic.FullyRefreshIncrementalTablesEnabled {
			m["full_refresh"] = true
		}
		setString(m, "service_account", ic.ServiceAccount)
	}
	return m
}

func tableMetadata(repoID string, a *action, relationType string) map[string]any {
	m := map[string]any{
		"dataform_repository":  repoID,
		"dataform_action_type": strings.ToLower(relationType),
	}
	setString(m, "dataform_file_path", a.FilePath)
	if r := a.Relation; r != nil {
		if r.Disabled {
			m["dataform_disabled"] = true
		}
		setString(m, "partition_expression", r.PartitionExpression)
		if len(r.ClusterExpressions) > 0 {
			m["cluster_expressions"] = r.ClusterExpressions
		}
		if r.TableFormat != "" && r.TableFormat != "TABLE_FORMAT_UNSPECIFIED" {
			m["table_format"] = r.TableFormat
		}
		if ic := r.IncrementalTableConfig; ic != nil && len(ic.UniqueKeyParts) > 0 {
			m["unique_key"] = ic.UniqueKeyParts
		}
	}
	if o := a.Operations; o != nil && o.Disabled {
		m["dataform_disabled"] = true
	}
	return m
}

func assertionMetadata(repoID string, a *action) map[string]any {
	m := map[string]any{
		"repository": repoID,
		"dataset":    a.Target.Database + "." + a.Target.Schema,
	}
	setString(m, "file_path", a.FilePath)
	if a.Assertion.Disabled {
		m["disabled"] = true
	}
	var tested []string
	for _, t := range testedTargets(a) {
		tested = append(tested, t.String())
	}
	if len(tested) > 0 {
		m["tested_tables"] = tested
	}
	return m
}

func mergeTags(actionTags, configTags []string) []string {
	var out []string
	for _, t := range append(slices.Clone(actionTags), configTags...) {
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func (d *discovery) addAsset(a pluginsdk.Asset) {
	if d.assets[*a.MRN] {
		return
	}
	d.assets[*a.MRN] = true
	if a.Tags == nil {
		a.Tags = d.config.Tags
	}
	d.result.Assets = append(d.result.Assets, a)
}

// link records an edge once. A job seen later fills in an edge that had none.
func (d *discovery) link(source, target, edgeType, job string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if i, ok := d.edges[key]; ok {
		if d.result.Lineage[i].JobMRN == "" {
			d.result.Lineage[i].JobMRN = job
		}
		return
	}
	d.edges[key] = len(d.result.Lineage)
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType, JobMRN: job})
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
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

// statusOf is the HTTP status of a failed call, or zero.
func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}
