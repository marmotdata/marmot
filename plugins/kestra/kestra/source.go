// Package kestra catalogues a Kestra instance: each namespace holding flows and each flow as a Pipeline, with lineage between flows that start each other through Subflow tasks and Flow triggers, and from the tables and buckets well-known tasks name outright. It also offers tools to read executions and their logs, start a flow with typed inputs, kill or restart an execution and disable or enable a flow, and a trigger that reports failed executions.
package kestra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider      = "Kestra"
	namespaceType = "Namespace"
	pipelineType  = "Pipeline"

	defaultTenant   = "main"
	defaultPageSize = 100
	maxPageSize     = 500
)

// Config for the Kestra plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL string `json:"url" label:"URL" description:"Base URL of the Kestra server, such as http://kestra:8080." validate:"required,url"`

	Username string `json:"username,omitempty" group:"Authentication" label:"Username" description:"User for basic authentication, the email address set in kestra.server.basic-auth."`
	Password string `json:"password,omitempty" group:"Authentication" label:"Password" description:"Password for basic authentication." sensitive:"true"`
	APIToken string `json:"api_token,omitempty" group:"Authentication" label:"API token" description:"An API token, sent as a bearer token in place of basic authentication. Kestra issues API tokens in its Enterprise Edition." sensitive:"true"`

	Namespaces      []string `json:"namespaces,omitempty" group:"Discovery" label:"Namespaces" description:"Only catalog flows in these namespaces and the namespaces below them. Leave empty for every namespace."`
	DiscoverLineage bool     `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link flows that start each other, and flows to the tables and buckets their tasks name." default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which flows tools may start, disable and enable, and whose executions they may kill and restart. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner"`

	Tenant   string `json:"tenant,omitempty" group:"Advanced" label:"Tenant" description:"Kestra tenant. The open-source edition has one, main." default:"main"`
	PageSize int    `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Flows asked for per page." default:"100" validate:"omitempty,min=1,max=500"`
}

// Example configuration for the plugin
var _ = `
url: "http://kestra:8080"
username: "admin@example.com"
password: "${KESTRA_PASSWORD}"
namespaces:
  - "company.team"
tools:
  flows:
    - "company.team/nightly_load"
    - "company.team.sandbox/*"
tags:
  - "kestra"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "kestra",
		MarmotVersion: ">=0.13.0",
		Name:          "Kestra",
		Description:   "Discover namespaces and flows from Kestra, with lineage between flows and to the tables their tasks write",
		Icon:          "kestra",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(NamespaceFields{}, namespaceType, "Kestra namespace metadata fields"),
			pluginsdk.AssetSchemaOf(FlowFields{}, pipelineType, "Kestra flow metadata fields"),
		},
	}
}

// Source implements the Kestra plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

var tenantPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if _, set := rawConfig["discover_lineage"]; !set {
		config.DiscoverLineage = true
	}
	if config.Tenant == "" {
		config.Tenant = defaultTenant
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	u, err := url.Parse(config.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("url must be an http or https URL")
	}
	if u.User != nil || u.RawQuery != "" {
		return nil, errors.New("url must not carry credentials or a query; use username and password")
	}
	if !tenantPattern.MatchString(config.Tenant) {
		return nil, fmt.Errorf("tenant %q is not a Kestra tenant ID", config.Tenant)
	}
	if config.PageSize < 1 || config.PageSize > maxPageSize {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPageSize)
	}
	switch {
	case config.APIToken != "" && (config.Username != "" || config.Password != ""):
		return nil, errors.New("set either api_token or username and password, not both")
	case (config.Username == "") != (config.Password == ""):
		return nil, errors.New("username and password go together")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	for i, ns := range config.Namespaces {
		config.Namespaces[i] = strings.TrimSpace(ns)
	}
	return config, nil
}

func (s *Source) client(ctx context.Context, config *Config) *client {
	c := newClient(pluginsdk.HTTPClient(ctx), config)
	c.writable = config.Tools.Flows
	return c
}

// Validate validates the plugin configuration without calling Kestra.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// inNamespaces reports whether a namespace is one of the configured ones or below one.
func inNamespaces(ns string, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		if ns == w || strings.HasPrefix(ns, w+".") {
			return true
		}
	}
	return false
}

// Discover catalogues the namespaces and flows in scope.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := s.client(ctx, config)
	flows, err := c.listFlows(ctx, config.PageSize)
	if err != nil {
		return nil, fmt.Errorf("listing Kestra flows: %w", err)
	}

	var kept []flow
	for _, f := range flows {
		if f.Deleted || !inNamespaces(f.Namespace, config.Namespaces) {
			continue
		}
		if config.Filter != nil && !pluginsdk.ShouldIncludeResource(f.ID, *config.Filter) {
			continue
		}
		kept = append(kept, f)
	}
	sort.Slice(kept, func(i, j int) bool {
		if kept[i].Namespace != kept[j].Namespace {
			return kept[i].Namespace < kept[j].Namespace
		}
		return kept[i].ID < kept[j].ID
	})
	return discover(config, kept), nil
}

func discover(config *Config, flows []flow) *pluginsdk.DiscoveryResult {
	result := &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}}
	edges := map[string]bool{}
	link := func(source, target, edgeType string) {
		key := source + "|" + target + "|" + edgeType
		if source == target || edges[key] {
			return
		}
		edges[key] = true
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
	}

	known := map[string]string{}
	counts := map[string]int{}
	var namespaces []string
	for _, f := range flows {
		known[flowRef{f.Namespace, f.ID}.key()] = flowMRN(config, f.Namespace, f.ID)
		if counts[f.Namespace] == 0 {
			namespaces = append(namespaces, f.Namespace)
		}
		counts[f.Namespace]++
	}

	for _, ns := range namespaces {
		m := namespaceMRN(config, ns)
		name := ns
		result.Assets = append(result.Assets, pluginsdk.Asset{
			MRN: &m, Name: &name, Type: namespaceType, Providers: []string{provider}, Tags: config.Tags,
			Metadata: map[string]any{"namespace": ns, "flow_count": counts[ns]},
		})
	}

	for _, f := range flows {
		tasks := flowTasks(f)
		m := flowMRN(config, f.Namespace, f.ID)
		name := f.ID
		asset := pluginsdk.Asset{
			MRN: &m, Name: &name, Type: pipelineType, Providers: []string{provider}, Tags: config.Tags,
			Metadata: flowMetadata(config, f, tasks),
		}
		if d := strings.TrimSpace(f.Description); d != "" {
			asset.Description = &d
		}
		result.Assets = append(result.Assets, asset)
		link(namespaceMRN(config, f.Namespace), m, "CONTAINS")

		if !config.DiscoverLineage {
			continue
		}
		// Flow-to-flow edges run from the flow that runs first to the one it starts, and only between flows this run catalogues.
		for _, child := range subflowCalls(tasks) {
			if target, ok := known[child.key()]; ok {
				link(m, target, "DEPENDS_ON")
			}
		}
		for _, up := range upstreamFlows(f) {
			if source, ok := known[up.key()]; ok {
				link(source, m, "DEPENDS_ON")
			}
		}
		for _, d := range dataLineage(f, tasks) {
			if d.Write {
				link(m, d.MRN, "PRODUCES")
			} else {
				link(d.MRN, m, "FEEDS")
			}
		}
	}
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Msg("Kestra discovery completed")
	return result
}

func namespaceMRN(config *Config, ns string) string {
	return config.AssetMRN(namespaceType, provider, ns)
}

// flowMRN names a flow by its namespace and ID. A namespace holds dots, so it is quoted as one level.
func flowMRN(config *Config, ns, id string) string {
	return config.AssetMRN(pipelineType, provider, ns, id)
}

func flowMetadata(config *Config, f flow, tasks []task) map[string]any {
	m := map[string]any{
		"namespace": f.Namespace,
		"flow_id":   f.ID,
		"revision":  f.Revision,
		"disabled":  f.Disabled,
		"url":       strings.TrimRight(config.URL, "/") + "/ui/" + url.PathEscape(config.Tenant) + "/flows/edit/" + url.PathEscape(f.Namespace) + "/" + url.PathEscape(f.ID),
	}
	if f.Updated != "" {
		m["updated"] = f.Updated
	}
	if len(f.Labels) > 0 {
		l := map[string]any{}
		for _, kv := range f.Labels {
			l[kv.Key] = kv.Value
		}
		m["labels"] = l
	}
	if len(f.Inputs) > 0 {
		var inputs []any
		for _, in := range f.Inputs {
			inputs = append(inputs, map[string]any{"id": in.ID, "type": in.Type, "required": in.required()})
		}
		m["inputs"] = inputs
	}
	if len(tasks) > 0 {
		ids := make([]any, 0, len(tasks))
		types := map[string]bool{}
		for _, t := range tasks {
			ids = append(ids, t.ID)
			types[t.Type] = true
		}
		m["tasks"] = ids
		m["task_types"] = toAny(sortedKeys(types))
	}
	var triggers, schedules []any
	for _, t := range f.Triggers {
		id, _ := t["id"].(string)
		typ, _ := t["type"].(string)
		if id == "" {
			continue
		}
		triggers = append(triggers, id)
		disabled, _ := t["disabled"].(bool)
		if cron, ok := t["cron"].(string); ok && cron != "" && shortType(typ) == "Schedule" && !disabled {
			schedules = append(schedules, cron)
		}
	}
	if len(triggers) > 0 {
		m["triggers"] = triggers
	}
	if len(schedules) > 0 {
		m["schedules"] = schedules
	}
	return m
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
