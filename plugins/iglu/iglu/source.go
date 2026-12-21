// Package iglu catalogues a Snowplow Iglu schema registry: each vendor, and each self-describing schema with its versions and the fields of its latest version. The registry can be an Iglu Server, a static Iglu repository or a local directory in Iglu's layout. When the config names the warehouse a Snowplow pipeline loads into, each schema feeds the table or columns Snowplow's loader creates for it. Example payloads in schemas are never read.
package iglu

import (
	"context"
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
	provider = "Iglu"

	vendorType = "Vendor"
	schemaType = "Schema"

	registryServer    = "server"
	registryStatic    = "static"
	registryDirectory = "directory"
)

// Config for the Iglu plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	RegistryType string `json:"registry_type,omitempty" label:"Registry type" description:"server for an Iglu Server, static for a static Iglu repository served over HTTP, such as Iglu Central, or directory for a local directory in Iglu's layout." default:"server" validate:"omitempty,oneof=server static directory"`
	URL          string `json:"url,omitempty" label:"Registry URL" description:"Base URL of the Iglu Server or static repository, such as https://iglucentral.com. Not used for a directory."`
	APIKey       string `json:"api_key,omitempty" label:"API key" description:"Iglu Server API key with read access, sent in the apikey header. Only needed to catalog private schemas; without it the server returns its public schemas." sensitive:"true"`
	Directory    string `json:"directory,omitempty" label:"Directory" description:"Path to a directory in Iglu's layout, schemas/vendor/name/jsonschema/1-0-0, where the pipeline runs. Only used when the registry type is directory."`

	SchemaKeys []string `json:"schema_keys,omitempty" group:"Discovery" label:"Schema keys" description:"Schema versions to read, such as iglu:com.acme/checkout/jsonschema/1-0-0. Needed for a static repository that publishes no /schemas index; for a directory, limits what is read."`

	Warehouse WarehouseConfig `json:"warehouse,omitempty" group:"Discovery" label:"Warehouse" description:"Where the Snowplow pipeline that uses this registry loads events, for lineage from each schema to the table or columns its loader creates."`

	// keys is SchemaKeys parsed.
	keys []schemaKey
}

// Example configuration for the plugin
var _ = `
registry_type: "server"
url: "https://iglu.example.com"
api_key: "${IGLU_API_KEY}"
warehouse:
  technology: "snowflake"
  database: "SNOWPLOW"
  schema: "ATOMIC"
tags:
  - "snowplow"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "iglu",
		MarmotVersion: ">=0.13.0",
		// Warehouse tables belong to the warehouse: its own plugin's description, schema and metadata win.
		Federates:   true,
		Name:        "Snowplow Iglu",
		Description: "Discover vendors and self-describing JSON schemas with their versions and fields from an Iglu Server or static repository, with lineage to the warehouse tables and columns Snowplow loads them into",
		Icon:        "snowplow",
		Category:    "catalog",
		Status:      "experimental",
		Features:    []string{"Assets", "Lineage"},
		ConfigSpec:  pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(VendorFields{}, vendorType, "Iglu vendor metadata fields"),
			pluginsdk.AssetSchemaOf(SchemaFields{}, schemaType, "Iglu schema metadata fields"),
			pluginsdk.AssetSchemaOf(WarehouseTableFields{}, "Table", "Warehouse table Snowplow loads Iglu schemas into"),
		},
	}
}

// Source implements the Iglu plugin.
type Source struct{}

var _ pluginsdk.Source = (*Source)(nil)

// loadConfig decodes, defaults and checks a raw config without calling the registry.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	config.RegistryType = strings.ToLower(strings.TrimSpace(config.RegistryType))
	if config.RegistryType == "" {
		config.RegistryType = registryServer
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	config.URL = strings.TrimSpace(config.URL)
	config.APIKey = strings.TrimSpace(config.APIKey)
	config.Directory = strings.TrimSpace(config.Directory)
	switch config.RegistryType {
	case registryServer, registryStatic:
		if config.URL == "" {
			return nil, fmt.Errorf("url: needed for an Iglu %s", map[string]string{registryServer: "Server", registryStatic: "static repository"}[config.RegistryType])
		}
		u, err := url.Parse(config.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.User != nil {
			return nil, fmt.Errorf("url: %q is not an http or https URL", config.URL)
		}
		config.URL = strings.TrimSuffix(config.URL, "/")
		if config.RegistryType == registryServer {
			// An Iglu Server's schemas live under /api; a URL that already ends there is accepted.
			config.URL = strings.TrimSuffix(config.URL, "/api")
		}
		if config.Directory != "" {
			return nil, errors.New("directory: only used when registry_type is directory")
		}
		if config.APIKey != "" && config.RegistryType != registryServer {
			return nil, errors.New("api_key: only used for an Iglu Server")
		}
	case registryDirectory:
		if config.Directory == "" {
			return nil, errors.New("directory: needed when registry_type is directory")
		}
		if config.URL != "" || config.APIKey != "" {
			return nil, errors.New("url and api_key are not used for a directory")
		}
	}
	if len(config.SchemaKeys) > 0 && config.RegistryType == registryServer {
		return nil, errors.New("schema_keys: an Iglu Server lists its own schemas; use filter to narrow them")
	}
	for _, s := range config.SchemaKeys {
		k, err := parseSchemaKey(s)
		if err != nil {
			return nil, fmt.Errorf("schema_keys: %w", err)
		}
		if !slices.Contains(config.keys, k) {
			config.keys = append(config.keys, k)
		}
	}
	if err := config.Warehouse.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// wants reports whether the filter keeps a schema, matched on vendor/name.
func (c *Config) wants(f schemaFamily) bool {
	if c.Filter == nil {
		return true
	}
	return pluginsdk.ShouldIncludeResource(f.filterName(), *c.Filter)
}

// Validate validates the plugin configuration without calling the registry.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the registry's vendors and schemas. A read that fails fails the run, so an unreachable registry or a lost permission never empties what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	var versions []version
	switch config.RegistryType {
	case registryServer:
		versions, err = readServer(ctx, httpClient(ctx), config)
	case registryStatic:
		versions, err = readStatic(ctx, httpClient(ctx), config)
	case registryDirectory:
		versions, err = readDirectory(config)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the Iglu registry: %w", err)
	}
	result, err := build(config, versions)
	if err != nil {
		return nil, err
	}
	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Msg("Iglu discovery completed")
	return result, nil
}

// build turns the versions a registry returned into vendor, schema and warehouse table assets with their lineage.
func build(config *Config, versions []version) (*pluginsdk.DiscoveryResult, error) {
	families := map[schemaFamily][]version{}
	for _, v := range versions {
		f := v.Key.family()
		if !slices.ContainsFunc(families[f], func(o version) bool { return o.Key == v.Key }) {
			families[f] = append(families[f], v)
		}
	}
	ordered := make([]schemaFamily, 0, len(families))
	vendors := map[string]int{}
	for f := range families {
		ordered = append(ordered, f)
		vendors[f.Vendor]++
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.Vendor != b.Vendor {
			return a.Vendor < b.Vendor
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Format < b.Format
	})

	result := &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}}
	vendorNames := make([]string, 0, len(vendors))
	for v := range vendors {
		vendorNames = append(vendorNames, v)
	}
	sort.Strings(vendorNames)
	for _, v := range vendorNames {
		result.Assets = append(result.Assets, newAsset(config, config.AssetMRN(vendorType, provider, v), vendorType, v, "", map[string]any{"vendor": v, "schema_count": vendors[v]}))
	}

	tables := map[string]bool{}
	for _, f := range ordered {
		vs := families[f]
		sort.Slice(vs, func(i, j int) bool { return vs[i].Key.Version.less(vs[j].Key.Version) })
		latest := vs[len(vs)-1]
		names := make([]string, len(vs))
		sv := make([]schemaVer, len(vs))
		for i, v := range vs {
			names[i], sv[i] = v.Key.Version.String(), v.Key.Version
		}
		m := map[string]any{
			"vendor": f.Vendor, "schema_name": f.Name, "format": f.Format,
			"latest_version": latest.Key.Version.String(), "versions": names, "iglu_uri": latest.Key.String(),
		}
		if latest.Public != nil {
			m["is_public"] = *latest.Public
		}
		created, updated := "", ""
		for _, v := range vs {
			if v.CreatedAt != "" && (created == "" || v.CreatedAt < created) {
				created = v.CreatedAt
			}
			if v.UpdatedAt > updated {
				updated = v.UpdatedAt
			}
		}
		setString(m, "created_at", created)
		setString(m, "updated_at", updated)

		schemaMRN := config.AssetMRN(schemaType, provider, f.Vendor, f.Name, f.Format)
		asset := newAsset(config, schemaMRN, schemaType, f.Vendor+"/"+f.Name, description(latest.Body), m)
		var cols []column
		if f.Format == "jsonschema" {
			var err error
			if cols, err = flattenColumns(latest.Body); err != nil {
				return nil, fmt.Errorf("reading %s: %w", latest.Key, err)
			}
			if len(cols) > 0 {
				if err := pluginsdk.SetColumns(&asset, cols); err != nil {
					return nil, fmt.Errorf("encoding the fields of %s: %w", latest.Key, err)
				}
			}
		}
		result.Assets = append(result.Assets, asset)
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: config.AssetMRN(vendorType, provider, f.Vendor), Target: schemaMRN, Type: "CONTAINS"})

		for _, t := range warehouseTargets(config.Warehouse, f, sv) {
			if !tables[t.MRN] {
				tables[t.MRN] = true
				table := newAsset(config, t.MRN, "Table", t.Table, "", map[string]any{"snowplow_loader": config.Warehouse.Technology})
				table.Providers = []string{t.Provider}
				result.Assets = append(result.Assets, table)
			}
			edge := pluginsdk.LineageEdge{Source: schemaMRN, Target: t.MRN, Type: "FEEDS"}
			for _, c := range t.Columns {
				edge.ColumnLineage = append(edge.ColumnLineage, pluginsdk.ColumnEdge{FromColumns: topLevelNames(cols), ToColumn: c})
			}
			result.Lineage = append(result.Lineage, edge)
		}
	}
	return result, nil
}

func newAsset(config *Config, mrnValue, assetType, name, description string, metadata map[string]any) pluginsdk.Asset {
	a := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      config.Tags,
	}
	if description != "" {
		a.Description = &description
	}
	return a
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
