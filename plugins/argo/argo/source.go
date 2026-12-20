// Package argo catalogues Argo Workflows and Argo CD over their REST APIs. From Argo Workflows it reads workflow templates, cluster workflow templates and cron workflows, with lineage between them from their template references and from recent workflows. From Argo CD it reads applications and projects, with lineage from each application's Git repository and to the Kubernetes namespace and workloads it deploys. It also offers typed tools to read and act on workflows, cron workflows and applications, and triggers for failed workflows and unhealthy applications.
package argo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	workflowsProvider = "Argo Workflows"
	argoCDProvider    = "Argo CD"

	workflowTemplateType        = "WorkflowTemplate"
	clusterWorkflowTemplateType = "ClusterWorkflowTemplate"
	cronWorkflowType            = "CronWorkflow"
	applicationType             = "Application"
	projectType                 = "AppProject"

	defaultRecentWorkflows = 100
	maxRecentWorkflows     = 500
	defaultPageSize        = 100
	maxPageSize            = 500
)

// Config for the Argo plugin. Argo Workflows and Argo CD are each optional, but at least one is needed.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	WorkflowsURL string `json:"workflows_url,omitempty" label:"Argo Workflows URL" description:"The Argo Workflows server, such as https://argo-workflows.example.com. Leave empty to skip Argo Workflows."`
	ArgoCDURL    string `json:"argocd_url,omitempty" label:"Argo CD URL" description:"The Argo CD server, such as https://argocd.example.com. Leave empty to skip Argo CD."`

	WorkflowsToken string `json:"workflows_token,omitempty" group:"Authentication" label:"Argo Workflows token" description:"A bearer token the Argo Workflows server accepts, such as a Kubernetes service account token. Leave empty for a server that needs no sign-in." sensitive:"true"`
	ArgoCDToken    string `json:"argocd_token,omitempty" group:"Authentication" label:"Argo CD token" description:"An Argo CD API token, from a local account with the apiKey capability or a project role." sensitive:"true"`
	CACert         string `json:"ca_cert,omitempty" group:"Authentication" label:"CA certificate" description:"PEM certificate of the authority that signed the servers' certificates, when it is not a public one."`

	Namespaces              []string `json:"namespaces,omitempty" group:"Discovery" label:"Workflow namespaces" description:"Namespaces to read workflow templates and cron workflows from. Leave empty for every namespace the token can see."`
	IncludeClusterTemplates bool     `json:"include_cluster_templates" group:"Discovery" label:"Cluster workflow templates" description:"Catalog cluster workflow templates. Turn it off when the token cannot list them." default:"true"`
	IncludeCronWorkflows    bool     `json:"include_cron_workflows" group:"Discovery" label:"Cron workflows" description:"Catalog cron workflows." default:"true"`
	WorkflowLineage         bool     `json:"workflow_lineage" group:"Discovery" label:"Lineage from recent workflows" description:"Read recent workflows to link the cron workflows and templates that started them. Nothing else from them is kept." default:"true"`
	Projects                []string `json:"projects,omitempty" group:"Discovery" label:"Argo CD projects" description:"Projects whose applications to catalog. Leave empty for every project the token can see."`
	IncludeProjects         bool     `json:"include_projects" group:"Discovery" label:"Argo CD projects as assets" description:"Catalog Argo CD projects and link them to their applications." default:"true"`
	DeploymentLineage       bool     `json:"deployment_lineage" group:"Discovery" label:"Deployment lineage" description:"Link applications to their Git repositories and to the Kubernetes namespace and workloads they deploy." default:"true"`

	ClusterZones map[string]string `json:"cluster_zones,omitempty" group:"Advanced" label:"Cluster zones" description:"Marmot zone of each Argo CD destination cluster, as destination server URL or name to zone. Without one, the server's host is sent for Marmot to resolve."`
	ClusterNames map[string]string `json:"cluster_names,omitempty" group:"Advanced" label:"Cluster names" description:"The cluster_name the Kubernetes pipeline of each destination sets, as destination server URL or name to cluster name."`
	GitProviders map[string]string `json:"git_providers,omitempty" group:"Advanced" label:"Git hosts" description:"Which plugin catalogs the repositories on each Git host, as host to GitHub or GitLab. github.com and gitlab.com need no entry."`
	GitZones     map[string]string `json:"git_zones,omitempty" group:"Advanced" label:"Git zones" description:"Marmot zone of each Git host's repositories, as host to zone."`

	RecentWorkflows int `json:"recent_workflows,omitempty" group:"Advanced" label:"Recent workflows" description:"How many recent workflows lineage is read from." default:"100" validate:"omitempty,min=1,max=500"`
	PageSize        int `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Items asked for per page when listing workflow templates and cron workflows." default:"100" validate:"omitempty,min=1,max=500"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"What tools may change. Empty allows no changes; reads need no entry."`
}

// Example configuration for the plugin
var _ = `
workflows_url: "https://argo-workflows.example.com"
workflows_token: "${ARGO_WORKFLOWS_TOKEN}"
argocd_url: "https://argocd.example.com"
argocd_token: "${ARGOCD_TOKEN}"
namespaces:
  - "data"
cluster_zones:
  "https://kubernetes.default.svc": "prod"
tools:
  workflow_templates: ["data/nightly-etl"]
  applications: ["orders"]
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "argo",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeNetwork,
		Name:          "Argo",
		Description:   "Discover workflow templates and cron workflows from Argo Workflows and applications from Argo CD, with lineage to Git and Kubernetes",
		Icon:          "argo",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkflowTemplateFields{}, workflowTemplateType, "Argo Workflows workflow template metadata fields"),
			pluginsdk.AssetSchemaOf(WorkflowTemplateFields{}, clusterWorkflowTemplateType, "Argo Workflows cluster workflow template metadata fields"),
			pluginsdk.AssetSchemaOf(CronWorkflowFields{}, cronWorkflowType, "Argo Workflows cron workflow metadata fields"),
			pluginsdk.AssetSchemaOf(ApplicationFields{}, applicationType, "Argo CD application metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Argo CD project metadata fields"),
		},
	}
}

// Source implements the Argo plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// dnsLabel is the shape of a Kubernetes namespace.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.WorkflowsURL == "" && config.ArgoCDURL == "" {
		return nil, errors.New("set workflows_url, argocd_url or both")
	}
	if config.WorkflowsURL != "" {
		if config.WorkflowsURL, err = parseServerURL("workflows_url", config.WorkflowsURL); err != nil {
			return nil, err
		}
	}
	if config.ArgoCDURL != "" {
		if config.ArgoCDURL, err = parseServerURL("argocd_url", config.ArgoCDURL); err != nil {
			return nil, err
		}
		if config.ArgoCDToken == "" {
			return nil, errors.New("argocd_token is required with argocd_url")
		}
	}
	for _, ns := range config.Namespaces {
		if !dnsLabel.MatchString(ns) || len(ns) > 63 {
			return nil, fmt.Errorf("namespaces: %q is not a Kubernetes namespace", ns)
		}
	}
	for host, p := range config.GitProviders {
		if _, ok := gitProvider(p); !ok {
			return nil, fmt.Errorf("git_providers: %s must be GitHub or GitLab, not %q", host, p)
		}
	}
	if config.RecentWorkflows == 0 {
		config.RecentWorkflows = defaultRecentWorkflows
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if config.RecentWorkflows < 1 || config.RecentWorkflows > maxRecentWorkflows {
		return nil, fmt.Errorf("recent_workflows must be between 1 and %d", maxRecentWorkflows)
	}
	if config.PageSize < 1 || config.PageSize > maxPageSize {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPageSize)
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// Validate validates the plugin configuration without calling either server.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

func workflowsClient(ctx context.Context, config *Config) (*client, error) {
	if config.WorkflowsURL == "" {
		return nil, errors.New("workflows_url is not set")
	}
	return newClient(ctx, "Argo Workflows", config.WorkflowsURL, config.WorkflowsToken, config.CACert)
}

func argoCDClient(ctx context.Context, config *Config) (*client, error) {
	if config.ArgoCDURL == "" {
		return nil, errors.New("argocd_url is not set")
	}
	return newClient(ctx, "Argo CD", config.ArgoCDURL, config.ArgoCDToken, config.CACert)
}

type discovery struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	assets map[string]bool
	edges  map[string]bool
}

// Discover catalogues what each configured server holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config: config,
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		assets: map[string]bool{},
		edges:  map[string]bool{},
	}
	if config.WorkflowsURL != "" {
		c, err := workflowsClient(ctx, config)
		if err != nil {
			return nil, err
		}
		if err := d.discoverWorkflows(ctx, c); err != nil {
			return nil, err
		}
	}
	if config.ArgoCDURL != "" {
		c, err := argoCDClient(ctx, config)
		if err != nil {
			return nil, err
		}
		if err := d.discoverArgoCD(ctx, c); err != nil {
			return nil, err
		}
	}
	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Argo discovery completed")
	return d.result, nil
}

func (d *discovery) addAsset(mrnValue, assetType, name, description string, providers []string, metadata map[string]any) {
	if d.assets[mrnValue] {
		return
	}
	d.assets[mrnValue] = true
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: providers,
		Metadata:  metadata,
		Tags:      d.config.Tags,
	}
	if description != "" {
		asset.Description = &description
	}
	d.result.Assets = append(d.result.Assets, asset)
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
	if value != "" {
		m[key] = value
	}
}

func setList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// lookup finds a key in a map, exactly or ignoring case and a trailing slash.
func lookup(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if v, ok := m[k]; ok {
			return strings.TrimSpace(v)
		}
		norm := strings.TrimRight(strings.ToLower(k), "/")
		for mk, v := range m {
			if strings.TrimRight(strings.ToLower(mk), "/") == norm {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
