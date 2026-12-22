// Package dbtcloud discovers dbt Cloud projects, environments and jobs, and the models, sources and seeds of each environment from the artifacts of its latest successful run, with the same assets and lineage plugins/dbt makes from those artifacts.
package dbtcloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// provider names dbt Cloud's own objects. The models, sources and seeds keep plugins/dbt's providers.
const provider = "dbt Cloud"

// defaultAccessURL is the multi-tenant North America host; other regions and cell-based accounts have their own access URL.
const defaultAccessURL = "https://cloud.getdbt.com"

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "dbtcloud",
		MarmotVersion: ">=0.13.0",
		Name:          "dbt Cloud",
		Description:   "Discover dbt Cloud projects, environments and jobs, and the models, sources and lineage in each environment's latest run artifacts",
		Icon:          "dbt",
		Category:      "transformation",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(DBTModelFields{}, "Model", "DBT model-specific metadata fields"),
			pluginsdk.AssetSchemaOf(DBTSourceFields{}, "Source", "DBT source-specific metadata fields"),
			pluginsdk.AssetSchemaOf(DBTSeedFields{}, "Seed", "DBT seed-specific metadata fields"),
			pluginsdk.AssetSchemaOf(DBTStatsFields{}, "Stats", "DBT catalog statistics fields Fields with stat_ prefix contain statistics from database catalog"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, "Project", "dbt Cloud project fields"),
			pluginsdk.AssetSchemaOf(EnvironmentFields{}, "Environment", "dbt Cloud environment fields"),
			pluginsdk.AssetSchemaOf(JobFields{}, "Job", "dbt Cloud job fields"),
		},
	}
}

// Config for the dbt Cloud plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	AccessURL string `json:"access_url,omitempty" label:"Access URL" description:"Your account's access URL from dbt Cloud account settings, such as https://cloud.getdbt.com or https://emea.dbt.com. It must use https, except for an address on the machine that runs the plugin." default:"https://cloud.getdbt.com"`
	AccountID int64  `json:"account_id" label:"Account ID" description:"The dbt Cloud account ID, the number after /accounts/ in dbt Cloud URLs." validate:"required,gt=0"`
	APIToken  string `json:"api_token" label:"Service token" group:"Authentication" description:"A dbt Cloud service token. Discovery needs the Job Viewer permission set; the job tools need Job Runner." sensitive:"true" validate:"required"`

	ProjectIDs     []string `json:"project_ids,omitempty" label:"Project IDs" group:"Discovery" description:"Only discover these projects, by ID. Leave empty to discover every project the token can read."`
	EnvironmentIDs []string `json:"environment_ids,omitempty" label:"Environment IDs" group:"Discovery" description:"Only discover these deployment environments, by ID. Leave empty to discover every deployment environment."`
	ArtifactJobIDs []string `json:"artifact_job_ids,omitempty" label:"Artifact job IDs" group:"Discovery" description:"Jobs, by ID, whose latest successful run supplies an environment's artifacts. Set it to your production build job when several jobs run in one environment; left empty, the project's documentation job is used, or else the non-CI job with the newest successful run."`

	IncludeCatalog    bool `json:"include_catalog" group:"Discovery" description:"Read catalog.json for column types and statistics, from a run that generated docs." default:"true"`
	IncludeRunResults bool `json:"include_run_results" group:"Discovery" description:"Read run_results.json for each model's last run status." default:"false"`
	DiscoverModels    bool `json:"discover_models" group:"Discovery" description:"Discover dbt models and the warehouse tables they build." default:"true"`
	DiscoverSources   bool `json:"discover_sources" group:"Discovery" description:"Discover dbt sources." default:"true"`
	DiscoverJobs      bool `json:"discover_jobs" group:"Discovery" description:"Discover projects, environments and jobs, with lineage from each job to the models it builds." default:"true"`

	TargetZone string `json:"target_zone,omitempty" group:"Advanced" description:"Marmot zone of the warehouse pipeline dbt builds into, such as prod-snowflake, so the tables merge with the ones that pipeline catalogs"`

	// Tools bounds what the job tools may change. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the jobs tools may act on. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`

	// Parsed forms of the ID lists, set by parseConfig.
	projectIDs     []int64
	environmentIDs []int64
	artifactJobIDs []int64
}

// ToolsConfig bounds what the write tools may change, on top of what the token may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	JobIDs []string `json:"job_ids,omitempty" label:"Job IDs" description:"Jobs, by ID, that tools may trigger, cancel and retry. Empty allows none; reads need no entry here."`

	jobIDs []int64
}

// Example configuration for the plugin
var _ = `
access_url: "https://cloud.getdbt.com"
account_id: 12345
api_token: "${DBT_CLOUD_API_TOKEN}"
project_ids: ["67890"]
target_zone: "prod-snowflake"
`

// parseConfig unmarshals the config and applies the defaults its tags document, since nothing reads those tags at runtime; Validate, Discover and the tools all go through it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.AccessURL == "" {
		config.AccessURL = defaultAccessURL
	}
	// Bools documented as true default to true only when their key is absent, since Go's zero value cannot tell unset from false.
	for key, field := range map[string]*bool{
		"include_catalog":  &config.IncludeCatalog,
		"discover_models":  &config.DiscoverModels,
		"discover_sources": &config.DiscoverSources,
		"discover_jobs":    &config.DiscoverJobs,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.AccessURL, err = accessURL(config.AccessURL); err != nil {
		return nil, err
	}
	for _, list := range []struct {
		name string
		in   []string
		out  *[]int64
	}{
		{"project_ids", config.ProjectIDs, &config.projectIDs},
		{"environment_ids", config.EnvironmentIDs, &config.environmentIDs},
		{"artifact_job_ids", config.ArtifactJobIDs, &config.artifactJobIDs},
		{"tools.job_ids", config.Tools.JobIDs, &config.Tools.jobIDs},
	} {
		if *list.out, err = parseIDs(list.name, list.in); err != nil {
			return nil, err
		}
	}
	return config, nil
}

// accessURL checks the access URL is a bare https origin, or http on this machine only, so the token is never sent in the clear across a network, and returns it without a trailing slash.
func accessURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("access_url %q must be a URL such as https://cloud.getdbt.com, with no path, query or user", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("access_url %q must use https; plain http is accepted only for this machine", raw)
		}
	default:
		return "", fmt.Errorf("access_url %q must use https", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

func parseIDs(name string, in []string) ([]int64, error) {
	out := make([]int64, 0, len(in))
	for _, s := range in {
		id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s: %q is not a dbt Cloud ID", name, s)
		}
		out = append(out, id)
	}
	return out, nil
}

// Validate checks the config.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Source is the dbt Cloud plugin.
type Source struct{}

// discovery collects one run's assets and lineage, dropping repeats: two environments can build the same relation, and the first one, by ID, describes it.
type discovery struct {
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	mrns    map[string]bool
	edges   map[[3]string]bool
}

func (d *discovery) addAsset(a pluginsdk.Asset) bool {
	if a.MRN == nil || d.mrns[*a.MRN] {
		return false
	}
	d.mrns[*a.MRN] = true
	d.assets = append(d.assets, a)
	return true
}

func (d *discovery) addEdge(e pluginsdk.LineageEdge) {
	key := [3]string{e.Source, e.Target, e.Type}
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.lineage = append(d.lineage, e)
}

// Discover reads the account's projects, environments and jobs and each environment's latest artifacts.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	cfg, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := pluginsdk.ValidateStruct(cfg); err != nil {
		return nil, err
	}
	c := newClient(ctx, cfg)
	d := &discovery{mrns: map[string]bool{}, edges: map[[3]string]bool{}}
	art := newArtifactCache(c)

	projects, err := c.listProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing projects: %w", err)
	}
	slices.SortFunc(projects, func(a, b project) int { return compareID(a.ID, b.ID) })
	for _, p := range projects {
		if !cfg.projectInScope(p.ID) || (p.State != 0 && p.State != 1) {
			continue
		}
		if err := discoverProject(ctx, cfg, c, art, d, p); err != nil {
			return nil, fmt.Errorf("project %d: %w", p.ID, err)
		}
	}

	log.Info().Int("assets", len(d.assets)).Int("lineages", len(d.lineage)).Msg("dbt Cloud discovery completed")
	return &pluginsdk.DiscoveryResult{Assets: d.assets, Lineage: d.lineage}, nil
}

func compareID(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (c *Config) projectInScope(id int64) bool {
	return len(c.projectIDs) == 0 || slices.Contains(c.projectIDs, id)
}

func (c *Config) environmentInScope(id int64) bool {
	return len(c.environmentIDs) == 0 || slices.Contains(c.environmentIDs, id)
}

// discoverProject adds a project, its deployment environments and their jobs, and the models each environment's artifacts describe.
func discoverProject(ctx context.Context, cfg *Config, c *client, art *artifactCache, d *discovery, p project) error {
	envs, err := c.listEnvironments(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("listing environments: %w", err)
	}
	// Development environments have no jobs and no runs, so they hold nothing to read.
	envs = slices.DeleteFunc(envs, func(e environment) bool {
		return e.Type != "deployment" || (e.State != 0 && e.State != 1) || !cfg.environmentInScope(e.ID)
	})
	slices.SortFunc(envs, func(a, b environment) int { return compareID(a.ID, b.ID) })

	jobs, err := c.listJobs(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("listing jobs: %w", err)
	}
	jobs = slices.DeleteFunc(jobs, func(j job) bool { return j.State != 0 && j.State != 1 })
	slices.SortFunc(jobs, func(a, b job) int { return compareID(a.ID, b.ID) })

	if cfg.DiscoverJobs {
		projectAsset := cfg.projectAsset(p)
		d.addAsset(projectAsset)
		for _, e := range envs {
			envAsset := cfg.environmentAsset(e)
			d.addAsset(envAsset)
			d.addEdge(pluginsdk.LineageEdge{Source: *projectAsset.MRN, Target: *envAsset.MRN, Type: "CONTAINS"})
		}
	}

	for _, e := range envs {
		var envJobs []job
		for _, j := range jobs {
			if j.EnvironmentID == e.ID {
				envJobs = append(envJobs, j)
			}
		}
		if cfg.DiscoverJobs {
			envMRN := cfg.AssetMRN("Environment", provider, id(cfg.AccountID), id(e.ID))
			for _, j := range envJobs {
				jobAsset := cfg.jobAsset(j)
				d.addAsset(jobAsset)
				d.addEdge(pluginsdk.LineageEdge{Source: envMRN, Target: *jobAsset.MRN, Type: "CONTAINS"})
			}
		}
		if err := discoverEnvironment(ctx, cfg, c, art, d, p, e, envJobs); err != nil {
			return fmt.Errorf("environment %d: %w", e.ID, err)
		}
	}
	return nil
}

// buildsModels reports whether a job's runs build into the environment's own schemas. CI jobs build each pull request into a schema of its own, so their artifacts and results describe relations that do not last.
func buildsModels(j job) bool {
	return j.JobType != "ci"
}

// discoverEnvironment reads one environment's artifacts and adds what plugins/dbt would make of them, then each job's lineage to the models its latest successful run built.
func discoverEnvironment(ctx context.Context, cfg *Config, c *client, art *artifactCache, d *discovery, p project, e environment, jobs []job) error {
	latest := map[int64]run{}
	for _, j := range jobs {
		if !buildsModels(j) && !slices.Contains(cfg.artifactJobIDs, j.ID) {
			continue
		}
		runs, err := c.latestRuns(ctx, j.ID, runSuccess, 1)
		if err != nil {
			return fmt.Errorf("reading the latest successful run of job %d: %w", j.ID, err)
		}
		if len(runs) > 0 {
			latest[j.ID] = runs[0]
		}
	}

	artifactRun, ok := pickArtifactRun(cfg.artifactJobIDs, p.DocsJobID, jobs, latest)
	if !ok {
		log.Info().Int64("environment", e.ID).Msg("no successful run to read artifacts from")
		return nil
	}

	manifestData, err := art.get(ctx, artifactRun.ID, "manifest.json")
	if err != nil {
		return fmt.Errorf("reading manifest.json of run %d: %w", artifactRun.ID, err)
	}
	var catalogData, runResultsData []byte
	if cfg.IncludeCatalog {
		if docsRun, ok := pickDocsRun(artifactRun, jobs, latest); ok {
			if catalogData, err = art.get(ctx, docsRun.ID, "catalog.json"); err != nil {
				return fmt.Errorf("reading catalog.json of run %d: %w", docsRun.ID, err)
			}
		}
	}
	if cfg.IncludeRunResults {
		if runResultsData, err = art.optional(ctx, artifactRun.ID, "run_results.json"); err != nil {
			return fmt.Errorf("reading run_results.json of run %d: %w", artifactRun.ID, err)
		}
	}
	manifest, catalog, runResults, err := parseArtifacts(manifestData, catalogData, runResultsData)
	if err != nil {
		return fmt.Errorf("run %d: %w", artifactRun.ID, err)
	}

	src := &artifactSource{
		config: &artifactConfig{
			BaseConfig:      cfg.BaseConfig,
			TargetZone:      cfg.TargetZone,
			ProjectName:     p.Name,
			Environment:     e.Name,
			DiscoverModels:  cfg.DiscoverModels,
			DiscoverSources: cfg.DiscoverSources,
		},
		manifest:   manifest,
		catalog:    catalog,
		runResults: runResults,
	}
	assets, edges := src.discover(ctx)
	envModels := map[string]bool{}
	for _, a := range assets {
		if d.addAsset(a) && a.Type == "Model" {
			envModels[*a.MRN] = true
		}
	}
	for _, edge := range edges {
		d.addEdge(edge)
	}

	if !cfg.DiscoverJobs || !cfg.DiscoverModels {
		return nil
	}
	for _, j := range jobs {
		r, ok := latest[j.ID]
		if !ok || !buildsModels(j) {
			continue
		}
		data, err := art.optional(ctx, r.ID, "run_results.json")
		if err != nil {
			return fmt.Errorf("reading run_results.json of run %d: %w", r.ID, err)
		}
		if data == nil {
			continue
		}
		built, err := builtModels(data)
		if err != nil {
			return fmt.Errorf("run %d: %w", r.ID, err)
		}
		jobMRN := cfg.AssetMRN("Job", provider, id(cfg.AccountID), id(j.ID))
		for _, uid := range built {
			node, ok := manifest.Nodes[uid]
			if !ok || node.ResourceType != "model" {
				continue
			}
			modelMRN := src.modelMRN(node.Database, node.Schema, cmpOr(node.Alias, node.Name))
			if envModels[modelMRN] {
				d.addEdge(pluginsdk.LineageEdge{Source: jobMRN, Target: modelMRN, Type: "PRODUCES"})
			}
		}
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// pickArtifactRun chooses the run an environment's manifest is read from: the first configured artifact job with a successful run, else the project's documentation job, else the newest successful run of any job that builds models.
func pickArtifactRun(configured []int64, docsJobID *int64, jobs []job, latest map[int64]run) (run, bool) {
	for _, jid := range configured {
		if r, ok := latest[jid]; ok {
			return r, true
		}
	}
	if docsJobID != nil {
		if r, ok := latest[*docsJobID]; ok {
			return r, true
		}
	}
	var best run
	found := false
	for _, j := range jobs {
		r, ok := latest[j.ID]
		if !ok || !buildsModels(j) {
			continue
		}
		if !found || r.ID > best.ID {
			best, found = r, true
		}
	}
	return best, found
}

// pickDocsRun chooses the run catalog.json is read from: the artifact run when it generated docs, else the newest latest successful run that did.
func pickDocsRun(artifactRun run, jobs []job, latest map[int64]run) (run, bool) {
	if artifactRun.HasDocsGenerated {
		return artifactRun, true
	}
	var best run
	found := false
	for _, j := range jobs {
		r, ok := latest[j.ID]
		if ok && r.HasDocsGenerated && (!found || r.ID > best.ID) {
			best, found = r, true
		}
	}
	return best, found
}

// builtModels lists the models a run_results.json records as built successfully.
func builtModels(data []byte) ([]string, error) {
	var results DBTRunResults
	if err := json.Unmarshal(data, &results); err != nil {
		return nil, fmt.Errorf("parsing run_results.json: %w", err)
	}
	var out []string
	for _, r := range results.Results {
		if strings.HasPrefix(r.UniqueID, "model.") && r.Status == "success" {
			out = append(out, r.UniqueID)
		}
	}
	return out, nil
}

// artifactCache downloads each artifact of a run once per discovery.
type artifactCache struct {
	c    *client
	data map[string][]byte
}

func newArtifactCache(c *client) *artifactCache {
	return &artifactCache{c: c, data: map[string][]byte{}}
}

// get downloads an artifact the run must have written.
func (a *artifactCache) get(ctx context.Context, runID int64, name string) ([]byte, error) {
	data, err := a.optional(ctx, runID, name)
	if err == nil && data == nil {
		return nil, fmt.Errorf("the run has no %s", name)
	}
	return data, err
}

// optional downloads an artifact the run may not have written, returning nil for one it did not.
func (a *artifactCache) optional(ctx context.Context, runID int64, name string) ([]byte, error) {
	key := strconv.FormatInt(runID, 10) + "/" + name
	if data, ok := a.data[key]; ok {
		return data, nil
	}
	data, err := a.c.artifact(ctx, runID, name)
	if errors.Is(err, errNotFound) {
		data, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.data[key] = data
	return data, nil
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func (c *Config) objectAsset(assetType, name, description string, mrnValue string, metadata map[string]any) pluginsdk.Asset {
	for k, v := range metadata {
		if s, ok := v.(string); ok && s == "" {
			delete(metadata, k)
		}
	}
	var desc *string
	if description != "" {
		desc = &description
	}
	return pluginsdk.Asset{
		Name:        &name,
		MRN:         &mrnValue,
		Type:        assetType,
		Providers:   []string{provider},
		Description: desc,
		Metadata:    metadata,
		Tags:        append([]string{}, c.Tags...),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}

func optionalID(n *int64) string {
	if n == nil {
		return ""
	}
	return id(*n)
}

func (c *Config) projectAsset(p project) pluginsdk.Asset {
	return c.objectAsset("Project", p.Name, p.Description, c.AssetMRN("Project", provider, id(c.AccountID), id(p.ID)), map[string]any{
		"project_id":               id(p.ID),
		"account_id":               id(c.AccountID),
		"dbt_project_subdirectory": p.DBTProjectSubdirectory,
		"docs_job_id":              optionalID(p.DocsJobID),
		"freshness_job_id":         optionalID(p.FreshnessJobID),
	})
}

func (c *Config) environmentAsset(e environment) pluginsdk.Asset {
	branch := ""
	if e.UseCustomBranch {
		branch = e.CustomBranch
	}
	return c.objectAsset("Environment", e.Name, "", c.AssetMRN("Environment", provider, id(c.AccountID), id(e.ID)), map[string]any{
		"environment_id":   id(e.ID),
		"project_id":       id(e.ProjectID),
		"account_id":       id(c.AccountID),
		"environment_type": e.Type,
		"deployment_type":  e.DeploymentType,
		"dbt_version":      e.DBTVersion,
		"custom_branch":    branch,
	})
}

func (c *Config) jobAsset(j job) pluginsdk.Asset {
	metadata := map[string]any{
		"job_id":               id(j.ID),
		"environment_id":       id(j.EnvironmentID),
		"project_id":           id(j.ProjectID),
		"account_id":           id(c.AccountID),
		"job_type":             j.JobType,
		"generate_docs":        j.GenerateDocs,
		"run_generate_sources": j.RunGenerateSources,
		"dbt_version":          j.DBTVersion,
		"target_name":          j.Settings.TargetName,
	}
	if len(j.ExecuteSteps) > 0 {
		steps := make([]any, len(j.ExecuteSteps))
		for i, s := range j.ExecuteSteps {
			steps[i] = s
		}
		metadata["execute_steps"] = steps
	}
	if j.Settings.Threads > 0 {
		metadata["threads"] = j.Settings.Threads
	}
	if j.Triggers.Schedule {
		metadata["schedule_cron"] = j.Schedule.Cron
		metadata["schedule_timezone"] = j.Schedule.Timezone
	}
	return c.objectAsset("Job", j.Name, j.Description, c.AssetMRN("Job", provider, id(c.AccountID), id(j.ID)), metadata)
}
