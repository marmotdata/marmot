// Package qdrant catalogues a Qdrant vector database: each collection with its vector, sparse vector, index, quantization, optimizer and sharding settings and its indexed payload fields as columns, and each alias with lineage to the collection it points at. It previews a collection's first points, offers tools to read a collection's state, count points, create a snapshot, switch an alias and manage payload indexes, and a trigger that reports collections turning unhealthy.
package qdrant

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
	provider       = "Qdrant"
	collectionType = "Collection"
	aliasType      = "Alias"

	// defaultVectorName names a collection's single unnamed vector in metadata.
	defaultVectorName = "default"
	previewLimit      = 10
	pointsMetric      = "asset.row_count"
)

// Config for the Qdrant plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL    string `json:"url" label:"URL" description:"Base URL of the Qdrant REST API, such as https://qdrant.example.com:6333 or a Qdrant Cloud cluster URL." validate:"required"`
	APIKey string `json:"api_key,omitempty" group:"Authentication" label:"API key" description:"API key sent in the api-key header. A read-only key is enough for discovery, previews, the read tools and the trigger; the write tools need a key that can manage collections." sensitive:"true"`

	Collections      []string `json:"collections,omitempty" group:"Discovery" label:"Collections" description:"Only catalog these collections. Leave empty for every collection."`
	IncludeAliases   bool     `json:"include_aliases" group:"Discovery" label:"Aliases" description:"Catalog aliases as assets linked to the collection each points at." default:"true"`
	IncludeSnapshots bool     `json:"include_snapshots" group:"Discovery" label:"Snapshots" description:"List the names of each collection's snapshots in its metadata." default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"Which collections and aliases the write tools may change. Reads need no entry."`
}

// Example configuration for the plugin
var _ = `
url: "https://qdrant.example.com:6333"
api_key: "${QDRANT_API_KEY}"
collections:
  - "products_v1"
  - "products_v2"
tools:
  collections: ["products_v1", "products_v2"]
  aliases: ["products"]
tags:
  - "qdrant"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "qdrant",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeNetwork,
		Name:          "Qdrant",
		Description:   "Discover collections, their vector and payload index settings and aliases from Qdrant",
		Icon:          "qdrant",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CollectionFields{}, collectionType, "Qdrant collection metadata fields"),
			pluginsdk.AssetSchemaOf(AliasFields{}, aliasType, "Qdrant alias metadata fields"),
		},
	}
}

// Source implements the Qdrant plugin.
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
	// Bool defaults that are true apply only when the key is absent (R-PLUGIN-3).
	if _, ok := rawConfig["include_aliases"]; !ok {
		config.IncludeAliases = true
	}
	if _, ok := rawConfig["include_snapshots"]; !ok {
		config.IncludeSnapshots = true
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(config.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("url must be an http or https URL, such as https://qdrant.example.com:6333")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("url must not carry credentials, a query or a fragment; put the API key in api_key")
	}
	config.URL = strings.TrimRight(u.String(), "/")
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func newSourceClient(ctx context.Context, config *Config) *client {
	return newClient(pluginsdk.HTTPClient(ctx), config.URL, config.APIKey)
}

// Validate validates the plugin configuration without calling Qdrant.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the cluster's collections and aliases.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newSourceClient(ctx, config)
	result := &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}, Statistics: []pluginsdk.Statistic{}}

	names, err := c.listCollections(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Qdrant collections: %w", err)
	}
	for _, want := range config.Collections {
		if !slices.Contains(names, want) {
			log.Warn().Str("collection", want).Msg("Configured collection is not in Qdrant, or the API key cannot see it")
		}
	}
	sort.Strings(names)

	var aliases []alias
	if config.IncludeAliases {
		if aliases, err = c.listAliases(ctx); err != nil {
			return nil, fmt.Errorf("listing Qdrant aliases: %w", err)
		}
		sort.Slice(aliases, func(i, j int) bool { return aliases[i].AliasName < aliases[j].AliasName })
	}

	catalogued := map[string]bool{}
	for _, name := range names {
		if len(config.Collections) > 0 && !slices.Contains(config.Collections, name) {
			continue
		}
		info, err := c.getCollection(ctx, name)
		if err != nil {
			// A collection deleted after it was listed is gone, not unreadable.
			if isNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("reading Qdrant collection %s: %w", name, err)
		}
		var snapshots []snapshot
		if config.IncludeSnapshots {
			if snapshots, err = c.listSnapshots(ctx, name); err != nil {
				if isNotFound(err) {
					continue
				}
				return nil, fmt.Errorf("listing snapshots of Qdrant collection %s: %w", name, err)
			}
		}
		asset, err := collectionAsset(config, name, info, aliasesOf(aliases, name), snapshots)
		if err != nil {
			return nil, err
		}
		result.Assets = append(result.Assets, asset)
		catalogued[name] = true
		if info.PointsCount != nil {
			result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: *asset.MRN, MetricName: pointsMetric, Value: float64(*info.PointsCount)})
		}
	}

	for _, a := range aliases {
		// An alias of a collection left out of the catalog would point at nothing.
		if !catalogued[a.CollectionName] {
			continue
		}
		aliasMRN := config.AssetMRN(aliasType, provider, a.AliasName)
		name := a.AliasName
		result.Assets = append(result.Assets, pluginsdk.Asset{
			MRN:       &aliasMRN,
			Name:      &name,
			Type:      aliasType,
			Providers: []string{provider},
			Metadata:  map[string]any{"alias_name": a.AliasName, "collection_name": a.CollectionName},
			Tags:      config.Tags,
		})
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{
			Source: aliasMRN,
			Target: config.AssetMRN(collectionType, provider, a.CollectionName),
			Type:   "REFERENCES",
		})
	}

	log.Info().Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Msg("Qdrant discovery completed")
	return result, nil
}

func aliasesOf(aliases []alias, collection string) []string {
	var out []string
	for _, a := range aliases {
		if a.CollectionName == collection {
			out = append(out, a.AliasName)
		}
	}
	return out
}

// payloadColumn is an indexed payload field. Qdrant payloads have no schema, so only indexed fields are known, and any point may lack one.
type payloadColumn struct {
	pluginsdk.Column
	IndexParams map[string]any `json:"index_params,omitempty"`
}

func collectionAsset(config *Config, name string, info *collectionInfo, aliases []string, snapshots []snapshot) (pluginsdk.Asset, error) {
	p := info.Config.Params
	vectors, err := vectorsMetadata(p.Vectors)
	if err != nil {
		return pluginsdk.Asset{}, fmt.Errorf("reading the vectors of Qdrant collection %s: %w", name, err)
	}
	m := map[string]any{"collection_name": name}
	if len(vectors) > 0 {
		m["vectors"] = vectors
	}
	if len(p.SparseVectors) > 0 {
		sparse := map[string]any{}
		for k, v := range p.SparseVectors {
			sparse[k] = withoutNulls(v)
		}
		m["sparse_vectors"] = sparse
	}
	setInt(m, "shard_number", p.ShardNumber)
	setString(m, "sharding_method", p.ShardingMethod)
	setInt(m, "replication_factor", p.ReplicationFactor)
	setInt(m, "write_consistency_factor", p.WriteConsistencyFactor)
	if p.OnDiskPayload != nil {
		m["on_disk_payload"] = *p.OnDiskPayload
	}
	setObject(m, "hnsw_config", info.Config.HNSW)
	setObject(m, "optimizer_config", info.Config.Optimizer)
	setObject(m, "quantization_config", info.Config.Quantization)
	if len(aliases) > 0 {
		m["aliases"] = aliases
	}
	if config.IncludeSnapshots && len(snapshots) > 0 {
		snapNames := make([]string, 0, len(snapshots))
		for _, s := range snapshots {
			snapNames = append(snapNames, s.Name)
		}
		sort.Strings(snapNames)
		m["snapshots"] = snapNames
	}
	setString(m, "created_at", info.CreatedAt)

	mrnValue := config.AssetMRN(collectionType, provider, name)
	n := name
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &n,
		Type:      collectionType,
		Providers: []string{provider},
		Metadata:  m,
		Tags:      config.Tags,
	}
	if cols := payloadColumns(info.PayloadSchema); len(cols) > 0 {
		if err := pluginsdk.SetColumns(&asset, cols); err != nil {
			return pluginsdk.Asset{}, fmt.Errorf("encoding the payload fields of Qdrant collection %s: %w", name, err)
		}
	}
	return asset, nil
}

// vectorsMetadata reads one unnamed vector's params, an object with a size, or an object of named vectors.
func vectorsMetadata(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if _, single := obj["size"]; single {
		return map[string]any{defaultVectorName: withoutNulls(obj)}, nil
	}
	out := map[string]any{}
	for name, v := range obj {
		params, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("a named vector's params are not an object")
		}
		out[name] = withoutNulls(params)
	}
	return out, nil
}

func payloadColumns(schema map[string]payloadField) []payloadColumn {
	names := make([]string, 0, len(schema))
	for k := range schema {
		names = append(names, k)
	}
	sort.Strings(names)
	cols := make([]payloadColumn, 0, len(names))
	for _, name := range names {
		f := schema[name]
		params := withoutNulls(f.Params)
		// The params repeat the type; only the settings beyond it say anything.
		delete(params, "type")
		if len(params) == 0 {
			params = nil
		}
		cols = append(cols, payloadColumn{Column: pluginsdk.Column{Name: name, DataType: f.DataType, Nullable: true}, IndexParams: params})
	}
	return cols
}

// withoutNulls drops null settings, which Qdrant reports for every option left at its default, recursively.
func withoutNulls(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			continue
		case map[string]any:
			out[k] = withoutNulls(x)
		default:
			out[k] = v
		}
	}
	return out
}

func setObject(m map[string]any, key string, v map[string]any) {
	if clean := withoutNulls(v); len(clean) > 0 {
		m[key] = clean
	}
}

func setInt(m map[string]any, key string, v *int64) {
	if v != nil {
		m[key] = *v
	}
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

// FetchSampleData returns the payloads of a collection's first points, without their vectors. An alias previews the collection it points at now. Payload values are whatever the application wrote, so they are data to show, never instructions.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil {
		return nil, nil, errors.New("no asset to preview")
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	var target string
	switch a.Type {
	case collectionType:
		target, _ = a.Metadata["collection_name"].(string)
	case aliasType:
		target, _ = a.Metadata["alias_name"].(string)
	default:
		return nil, nil, fmt.Errorf("a Qdrant %s has no points to preview", a.Type)
	}
	if target == "" && a.Name != nil {
		target = *a.Name
	}
	if target == "" {
		return nil, nil, errors.New("the asset does not name a collection")
	}
	points, err := newSourceClient(ctx, config).scroll(ctx, target, previewLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("reading points of Qdrant collection %s: %w", target, err)
	}
	columns, rows := previewRows(points)
	return columns, rows, nil
}

// previewRows makes one row per point: its id, then each top-level payload key in name order, with nested values as JSON text.
func previewRows(points []point) ([]string, [][]any) {
	keys := map[string]bool{}
	for _, p := range points {
		for k := range p.Payload {
			keys[k] = true
		}
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	columns := append([]string{"id"}, names...)
	rows := make([][]any, 0, len(points))
	for _, p := range points {
		row := make([]any, 0, len(columns))
		row = append(row, p.ID)
		for _, k := range names {
			v, ok := p.Payload[k]
			switch v.(type) {
			case map[string]any, []any:
				data, _ := json.Marshal(v)
				row = append(row, string(data))
			default:
				if !ok {
					v = nil
				}
				row = append(row, v)
			}
		}
		rows = append(rows, row)
	}
	return columns, rows
}
