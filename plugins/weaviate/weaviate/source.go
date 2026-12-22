// Package weaviate catalogues a Weaviate vector database: each collection with its properties as columns, its vectorizer, vector index, named vectors, multi-tenancy, tenants, replication and sharding settings, each alias, and cross-references between collections as lineage. It previews a collection's first objects without their vectors, offers tools to read shard status and count objects and to back up collections, mark shards read-only, set tenant activity and switch aliases, and a trigger that reports read-only shards and unhealthy nodes.
package weaviate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider       = "Weaviate"
	collectionType = "Collection"
	aliasType      = "Alias"

	defaultMaxTenants = 100
	maxMaxTenants     = 10000
)

// Config for the Weaviate plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL string `json:"url" label:"URL" description:"Address of the Weaviate instance, such as https://my-cluster.weaviate.cloud or http://localhost:8080." validate:"required"`

	APIKey string `json:"api_key,omitempty" group:"Authentication" label:"API key" description:"A Weaviate API key. Weaviate Cloud shows them under the cluster's API keys." sensitive:"true"`

	OIDCClientID     string   `json:"oidc_client_id,omitempty" group:"Authentication" label:"OIDC client ID" description:"Client ID of an OIDC client allowed to sign in to Weaviate with the client credentials flow."`
	OIDCClientSecret string   `json:"oidc_client_secret,omitempty" group:"Authentication" label:"OIDC client secret" description:"Secret of the OIDC client." sensitive:"true"`
	OIDCScopes       []string `json:"oidc_scopes,omitempty" group:"Authentication" label:"OIDC scopes" description:"Scopes to ask the identity provider for, such as <client-id>/.default on Microsoft Entra ID. Leave empty for the scopes Weaviate advertises."`
	OIDCTokenURL     string   `json:"oidc_token_url,omitempty" group:"Authentication" label:"OIDC token URL" description:"Token endpoint of the identity provider. Leave empty to find it from Weaviate's OIDC settings."`

	IncludeAliases bool `json:"include_aliases" group:"Discovery" label:"Aliases" description:"Catalog aliases, each linked to the collection it points at." default:"true"`
	IncludeTenants bool `json:"include_tenants" group:"Discovery" label:"Tenants" description:"List the tenants of multi-tenant collections in their metadata, with each one's activity status unless the collection activates tenants automatically, since a read would change it." default:"true"`
	MaxTenants     int  `json:"max_tenants,omitempty" group:"Discovery" label:"Tenants listed" description:"Most tenants listed per collection, in name order." default:"100" validate:"omitempty,min=1,max=10000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"Which collections and aliases tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
url: "https://my-cluster.weaviate.cloud"
api_key: "${WEAVIATE_API_KEY}"
tags:
  - "weaviate"
`

// signInMethods are the ways to sign in to Weaviate.
func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		{ID: "api_key", Label: "API key", Description: "Paste a Weaviate API key.", Fields: []string{"api_key"}, Required: []string{"api_key"}, Recommended: 1},
		{
			ID: "oidc", Label: "OIDC client credentials", Description: "Enter an OIDC client that Weaviate trusts.",
			Fields:   []string{"oidc_client_id", "oidc_client_secret", "oidc_scopes", "oidc_token_url"},
			Required: []string{"oidc_client_id", "oidc_client_secret"},
		},
		{ID: "anonymous", Label: "Anonymous access", Description: "Connect to an instance that allows anonymous access."},
	}
}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "weaviate",
		MarmotVersion: ">=0.13.0",
		Name:          "Weaviate",
		Description:   "Discover collections, their properties, vector settings, tenants and aliases from Weaviate, with cross-references as lineage",
		Icon:          "weaviate",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CollectionFields{}, collectionType, "Weaviate collection metadata fields"),
			pluginsdk.AssetSchemaOf(AliasFields{}, aliasType, "Weaviate alias metadata fields"),
		},
	}
}

// Source implements the Weaviate plugin.
type Source struct{}

var (
	_ pluginsdk.Source      = (*Source)(nil)
	_ pluginsdk.DataFetcher = (*Source)(nil)
	_ pluginsdk.Toolset     = (*Source)(nil)
	_ pluginsdk.Watcher     = (*Source)(nil)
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
	u, err := url.Parse(strings.TrimSpace(config.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("url must be an http or https address, such as http://localhost:8080")
	}
	if u.User != nil {
		return nil, errors.New("url must not hold credentials; use api_key or the OIDC settings")
	}
	if config.APIKey != "" && config.OIDCClientID != "" {
		return nil, errors.New("set either api_key or the OIDC client settings, not both")
	}
	if config.OIDCClientID != "" && config.OIDCClientSecret == "" {
		return nil, errors.New("oidc_client_secret is required with oidc_client_id")
	}
	if config.OIDCClientID == "" && (config.OIDCClientSecret != "" || config.OIDCTokenURL != "" || len(config.OIDCScopes) > 0) {
		return nil, errors.New("the OIDC settings need oidc_client_id")
	}
	if config.MaxTenants == 0 {
		config.MaxTenants = defaultMaxTenants
	}
	if config.MaxTenants < 1 || config.MaxTenants > maxMaxTenants {
		return nil, fmt.Errorf("max_tenants must be between 1 and %d", maxMaxTenants)
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func newConfigClient(ctx context.Context, config *Config) *client {
	return newClient(pluginsdk.HTTPClient(ctx), strings.TrimSpace(config.URL), auth{
		apiKey:       config.APIKey,
		clientID:     config.OIDCClientID,
		clientSecret: config.OIDCClientSecret,
		scopes:       config.OIDCScopes,
		tokenURL:     config.OIDCTokenURL,
	})
}

// Validate validates the plugin configuration without calling Weaviate.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config *Config
	result *pluginsdk.DiscoveryResult
}

// Discover catalogues the instance's collections and aliases.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newConfigClient(ctx, config)
	d := &discovery{config: config, result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}}}

	classes, err := c.schema(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Weaviate schema: %w", err)
	}
	sort.Slice(classes, func(i, j int) bool { return classes[i].Class < classes[j].Class })

	var aliases []alias
	if config.IncludeAliases {
		var ok bool
		if aliases, ok, err = c.aliases(ctx); err != nil {
			return nil, fmt.Errorf("listing Weaviate aliases: %w", err)
		} else if !ok {
			log.Debug().Msg("This Weaviate has no aliases API (it arrived in 1.32); no aliases are catalogued")
		}
		sort.Slice(aliases, func(i, j int) bool { return aliases[i].Alias < aliases[j].Alias })
	}
	aliasesOf := map[string][]string{}
	for _, a := range aliases {
		aliasesOf[a.Class] = append(aliasesOf[a.Class], a.Alias)
	}

	for _, cl := range classes {
		var tenants []tenant
		if cl.multiTenant() && config.IncludeTenants {
			if tenants, err = c.tenants(ctx, cl.Class); err != nil {
				return nil, fmt.Errorf("listing the tenants of Weaviate collection %s: %w", cl.Class, err)
			}
		}
		d.addCollection(cl, tenants, aliasesOf[cl.Class])
	}
	for _, a := range aliases {
		d.addAlias(a)
	}

	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Weaviate discovery completed")
	return d.result, nil
}

func (d *discovery) collectionMRN(name string) string {
	return d.config.AssetMRN(collectionType, provider, name)
}

func (d *discovery) addCollection(cl class, tenants []tenant, aliases []string) {
	refs := referencedClasses(cl.Properties)
	m := collectionMetadata(cl, tenants, aliases, refs, d.config.MaxTenants)
	m["collection_name"] = cl.Class
	mrnValue := d.collectionMRN(cl.Class)
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      ptr(cl.Class),
		Type:      collectionType,
		Providers: []string{provider},
		Metadata:  m,
		Tags:      d.config.Tags,
	}
	if cl.Description != "" {
		asset.Description = ptr(cl.Description)
	}
	if cols := columns(cl.Properties, ""); len(cols) > 0 {
		if err := pluginsdk.SetColumns(&asset, cols); err != nil {
			// Only strings, bools and string lists go in.
			panic(fmt.Sprintf("encoding columns: %v", err))
		}
	}
	d.result.Assets = append(d.result.Assets, asset)

	// A cross-reference reads objects of the referenced collection, so the referencing collection depends on it.
	for _, ref := range refs {
		if ref == cl.Class {
			continue
		}
		d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: d.collectionMRN(ref), Target: mrnValue, Type: "DEPENDS_ON"})
	}
}

func (d *discovery) addAlias(a alias) {
	mrnValue := d.config.AssetMRN(aliasType, provider, a.Alias)
	d.result.Assets = append(d.result.Assets, pluginsdk.Asset{
		MRN:         &mrnValue,
		Name:        ptr(a.Alias),
		Type:        aliasType,
		Providers:   []string{provider},
		Description: ptr(fmt.Sprintf("Weaviate alias of collection %s", a.Class)),
		Metadata:    map[string]any{"alias_name": a.Alias, "collection_name": a.Class},
		Tags:        d.config.Tags,
	})
	// The same edge the qdrant and elasticsearch plugins draw from an alias to what it points at.
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: mrnValue, Target: d.collectionMRN(a.Class), Type: "REFERENCES"})
}

func collectionMetadata(cl class, tenants []tenant, aliases, refs []string, maxTenants int) map[string]any {
	m := map[string]any{}
	if len(cl.VectorConfig) > 0 {
		named := map[string]any{}
		for name, vc := range cl.VectorConfig {
			entry := vectorIndex(vc.VectorIndexType, vc.VectorIndexConfig)
			if mod, settings := vectorizerOf(vc.Vectorizer); mod != "" {
				entry["vectorizer"] = mod
				if len(settings) > 0 {
					entry["vectorizer_settings"] = settings
				}
			}
			named[name] = entry
		}
		m["named_vectors"] = named
	}
	if cl.Vectorizer != "" || (len(cl.VectorConfig) == 0 && cl.VectorIndexType != "") {
		setString(m, "vectorizer", cl.Vectorizer)
		m["vector_index"] = vectorIndex(cl.VectorIndexType, cl.VectorIndexConfig)
	}
	if mods := moduleSettings(cl.ModuleConfig); len(mods) > 0 {
		m["modules"] = mods
	}

	mt := cl.multiTenant()
	m["multi_tenancy"] = mt
	if mt {
		m["auto_tenant_creation"] = cl.MultiTenancyConfig.AutoTenantCreation
		m["auto_tenant_activation"] = cl.MultiTenancyConfig.AutoTenantActivation
		if len(tenants) > 0 {
			sort.Slice(tenants, func(i, j int) bool { return tenants[i].Name < tenants[j].Name })
			if len(tenants) > maxTenants {
				tenants = tenants[:maxTenants]
			}
			names := make([]string, 0, len(tenants))
			activity := map[string]any{}
			for _, t := range tenants {
				names = append(names, t.Name)
				activity[t.Name] = t.ActivityStatus
			}
			m["tenants"] = names
			// With automatic activation, reading a cold tenant makes it hot, so its status would change between identical runs.
			if !cl.MultiTenancyConfig.AutoTenantActivation {
				m["tenant_activity"] = activity
			}
		}
	} else if sc := cl.ShardingConfig; sc != nil && sc.DesiredCount > 0 {
		m["shard_count"] = sc.DesiredCount
		setString(m, "sharding_key", sc.Key)
		setString(m, "sharding_strategy", sc.Strategy)
	}
	if rc := cl.ReplicationConfig; rc != nil {
		if rc.Factor > 0 {
			m["replication_factor"] = rc.Factor
		}
		m["async_replication"] = rc.AsyncEnabled
		setString(m, "deletion_strategy", rc.DeletionStrategy)
	}
	if len(aliases) > 0 {
		m["aliases"] = aliases
	}
	if len(refs) > 0 {
		m["references"] = refs
	}
	return m
}

// vectorIndex summarises a vector index: its type, distance, quantization and the HNSW settings that shape recall.
func vectorIndex(indexType string, cfg map[string]any) map[string]any {
	m := map[string]any{}
	setString(m, "index_type", indexType)
	if indexType == "dynamic" {
		// A dynamic index starts flat and becomes HNSW; its distance is the HNSW one.
		if h, ok := cfg["hnsw"].(map[string]any); ok {
			cfg = h
		}
	}
	setString(m, "distance", str(cfg, "distance"))
	quantization := "none"
	for _, q := range []string{"pq", "bq", "sq", "rq"} {
		if sub, ok := cfg[q].(map[string]any); ok && sub["enabled"] == true {
			quantization = q
			break
		}
	}
	m["quantization"] = quantization
	if indexType == "hnsw" || indexType == "dynamic" {
		for key, name := range map[string]string{"maxConnections": "max_connections", "efConstruction": "ef_construction", "ef": "ef"} {
			if v, ok := cfg[key].(float64); ok {
				m[name] = int64(v)
			}
		}
	}
	if mv, ok := cfg["multivector"].(map[string]any); ok && mv["enabled"] == true {
		m["multivector"] = true
	}
	return m
}

// vectorizerOf returns the module of a named vector's vectorizer and its safe settings.
func vectorizerOf(v map[string]any) (string, map[string]any) {
	for _, mod := range sortedKeys(v) {
		settings, _ := v[mod].(map[string]any)
		return mod, safeSettings(settings)
	}
	return "", nil
}

// safeModuleKeys are the module settings kept in metadata. Everything else is dropped, since modules take base URLs, endpoints and other values that can hold a credential.
var safeModuleKeys = map[string]bool{
	"model": true, "modelId": true, "modelVersion": true, "dimensions": true, "type": true,
	"vectorizeClassName": true, "poolingStrategy": true, "region": true, "service": true,
	"truncate": true, "truncation": true, "sourceProperties": true, "properties": true,
}

func safeSettings(settings map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range settings {
		if !safeModuleKeys[k] {
			continue
		}
		switch v.(type) {
		case string, bool, float64, []any:
			out[k] = v
		}
	}
	return out
}

// moduleSettings keeps each module the collection configures with its safe settings.
func moduleSettings(cfg map[string]any) map[string]any {
	out := map[string]any{}
	for mod, raw := range cfg {
		settings, _ := raw.(map[string]any)
		out[mod] = safeSettings(settings)
	}
	return out
}

// column is one property, with Weaviate's index and tokenization settings.
type column struct {
	pluginsdk.Column
	Tokenization      string   `json:"tokenization,omitempty"`
	IndexFilterable   bool     `json:"index_filterable"`
	IndexSearchable   bool     `json:"index_searchable"`
	IndexRangeFilters bool     `json:"index_range_filters"`
	References        []string `json:"references,omitempty"`
}

// columns flattens properties, joining nested object properties to their parent with a dot.
func columns(props []property, prefix string) []column {
	var out []column
	for _, p := range props {
		name := prefix + p.Name
		col := column{
			Column: pluginsdk.Column{
				Name: name,
				// Weaviate has no required properties: any object may leave one out.
				Nullable:    true,
				Description: p.Description,
			},
			Tokenization:      p.Tokenization,
			IndexFilterable:   deref(p.IndexFilterable),
			IndexSearchable:   deref(p.IndexSearchable),
			IndexRangeFilters: deref(p.IndexRangeFilters),
		}
		if refs := propertyReferences(p); len(refs) > 0 {
			col.DataType = "cross-reference"
			col.References = refs
		} else {
			col.DataType = strings.Join(p.DataType, ", ")
		}
		out = append(out, col)
		if len(p.NestedProperties) > 0 {
			out = append(out, columns(p.NestedProperties, name+".")...)
		}
	}
	return out
}

// propertyReferences returns the collections a cross-reference property points at. Weaviate's own data types start with a lower-case letter, and collection names with a capital.
func propertyReferences(p property) []string {
	var refs []string
	for _, dt := range p.DataType {
		if dt != "" && dt[0] >= 'A' && dt[0] <= 'Z' {
			refs = append(refs, dt)
		}
	}
	return refs
}

// referencedClasses lists, sorted and once each, the collections any top-level property references. Nested properties cannot be cross-references.
func referencedClasses(props []property) []string {
	var out []string
	for _, p := range props {
		for _, r := range propertyReferences(p) {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	sort.Strings(out)
	return out
}

func ptr[T any](v T) *T { return &v }

func deref(b *bool) bool { return b != nil && *b }

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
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

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
