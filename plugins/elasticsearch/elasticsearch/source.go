// Package elasticsearch discovers indices, data streams, and aliases from
// Elasticsearch clusters.
package elasticsearch

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "elasticsearch",
		MarmotVersion: ">=0.17.0",
		Name:          "Elasticsearch",
		Description:   "Discover indices, data streams, and aliases from Elasticsearch clusters",
		Icon:          "elasticsearch",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(IndexFields{}, "Index",
				"Elasticsearch index metadata fields."),
			pluginsdk.AssetSchemaOf(DataStreamFields{}, "Data Stream",
				"Elasticsearch data stream metadata fields."),
			pluginsdk.AssetSchemaOf(AliasFields{}, "Alias",
				"Elasticsearch alias metadata fields."),
		},
	}
}

// Config for the Elasticsearch plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Addresses []string `json:"addresses" description:"List of Elasticsearch node URLs"`
	CloudID   string   `json:"cloud_id" label:"Cloud ID" description:"Elastic Cloud ID for connecting to Elastic Cloud"`

	Username string `json:"username" description:"Username for basic authentication"`
	Password string `json:"password" description:"Password for basic authentication" sensitive:"true"`
	APIKey   string `json:"api_key" group:"Authentication" label:"API Key" description:"API key for authentication (mutually exclusive with username/password)" sensitive:"true"`

	TLSSkipVerify bool   `json:"tls_skip_verify" group:"Authentication" label:"TLS Skip Verify" description:"Skip TLS certificate verification" default:"false"`
	CACertPath    string `json:"ca_cert_path" group:"Authentication" label:"CA Certificate Path" description:"Path to a custom CA certificate file"`

	IncludeDataStreams   bool `json:"include_data_streams" group:"Discovery" description:"Discover data streams" default:"true"`
	IncludeAliases       bool `json:"include_aliases" group:"Discovery" description:"Discover aliases" default:"true"`
	IncludeIndexStats    bool `json:"include_index_stats" group:"Advanced" description:"Collect document count and store size metrics" default:"true"`
	IncludeSystemIndices bool `json:"include_system_indices" group:"Discovery" description:"Include system indices (prefixed with .)" default:"false"`
}

// Example configuration for the plugin.
var _ = `
addresses:
  - "https://elasticsearch.company.com:9200"
username: "elastic"
password: "changeme"
tags:
  - "elasticsearch"
  - "search"
`

type Source struct {
	config *Config
	client *elasticsearch.Client
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if _, ok := rawConfig["include_data_streams"]; !ok {
		config.IncludeDataStreams = true
	}
	if _, ok := rawConfig["include_aliases"]; !ok {
		config.IncludeAliases = true
	}
	if _, ok := rawConfig["include_index_stats"]; !ok {
		config.IncludeIndexStats = true
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if len(config.Addresses) == 0 && config.CloudID == "" {
		return nil, fmt.Errorf("either addresses or cloud_id is required")
	}

	if config.APIKey != "" && (config.Username != "" || config.Password != "") {
		return nil, fmt.Errorf("api_key and username/password are mutually exclusive")
	}

	s.config = config
	return rawConfig, nil
}

// answerTimeout is how long the cluster may take to start answering a request, which nothing else limits. It does not count the time the answer takes to arrive, and it is generous because the cluster works the whole answer out before it starts. Tests shorten it.
var answerTimeout = 60 * time.Second

func (s *Source) initClient() error {
	cfg := elasticsearch.Config{
		Addresses: s.config.Addresses,
		CloudID:   s.config.CloudID,
		Username:  s.config.Username,
		Password:  s.config.Password,
		APIKey:    s.config.APIKey,
		// The same node is not asked again once it has let the time run out, while another one may still answer.
		RetryOnError: func(_ *http.Request, err error) bool {
			var netErr net.Error
			return len(s.config.Addresses) > 1 || !errors.As(err, &netErr) || !netErr.Timeout()
		},
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = answerTimeout
	cfg.Transport = transport

	if s.config.TLSSkipVerify || s.config.CACertPath != "" {
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		transport.TLSClientConfig.InsecureSkipVerify = s.config.TLSSkipVerify //nolint:gosec // User-configured option

		if s.config.CACertPath != "" {
			cert, err := os.ReadFile(s.config.CACertPath)
			if err != nil {
				return fmt.Errorf("reading CA certificate: %w", err)
			}
			cfg.CACert = cert
		}
	}

	client, err := elasticsearch.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("creating elasticsearch client: %w", err)
	}

	s.client = client
	return nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	if err := s.initClient(); err != nil {
		return nil, fmt.Errorf("initializing client: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var statistics []pluginsdk.Statistic
	var notRead []pluginsdk.NotRead

	clusterName, err := s.getClusterName(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to get cluster info")
		clusterName = "unknown"
	}

	indexAssets, indexStats, err := s.discoverIndices(ctx, clusterName)
	if err != nil {
		return nil, fmt.Errorf("discovering indices: %w", err)
	}
	assets = append(assets, indexAssets...)
	statistics = append(statistics, indexStats...)
	log.Debug().Int("count", len(indexAssets)).Msg("Discovered indices")

	if s.config.IncludeDataStreams {
		dsAssets, dsLineages, err := s.discoverDataStreams(ctx, clusterName)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to discover data streams")
			notRead = append(notRead, notListed("", "Data Stream", "data streams"))
		} else {
			assets = append(assets, dsAssets...)
			lineages = append(lineages, dsLineages...)
			log.Debug().Int("count", len(dsAssets)).Msg("Discovered data streams")
		}
	}

	if s.config.IncludeAliases {
		aliasAssets, aliasLineages, err := s.discoverAliases(ctx, clusterName)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to discover aliases")
			notRead = append(notRead, notListed("", "Alias", "aliases"))
		} else {
			assets = append(assets, aliasAssets...)
			lineages = append(lineages, aliasLineages...)
			log.Debug().Int("count", len(aliasAssets)).Msg("Discovered aliases")
		}
	}

	log.Info().
		Int("assets", len(assets)).
		Int("lineages", len(lineages)).
		Int("statistics", len(statistics)).
		Msg("Elasticsearch discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:       assets,
		Lineage:      lineages,
		Statistics:   statistics,
		NotRead:      notRead,
		ZoneBindings: s.zoneBindings(),
	}, nil
}

// zoneBindings names the cluster's node addresses so other plugins can resolve them to this zone. An Elastic Cloud ID carries no address worth binding.
func (s *Source) zoneBindings() []pluginsdk.ZoneBinding {
	var bindings []pluginsdk.ZoneBinding
	seen := map[string]bool{}
	for _, address := range s.config.Addresses {
		host := addressHostPort(address)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		bindings = append(bindings, pluginsdk.ZoneBinding{Provider: "Elasticsearch", Host: host, Zone: s.config.Zone})
	}
	return bindings
}

// addressHostPort returns the lowercase host:port of a node URL, with the scheme's default port when none is given.
func addressHostPort(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

func (s *Source) getClusterName(ctx context.Context) (string, error) {
	res, err := s.client.Info(s.client.Info.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("getting cluster info: %w", err)
	}
	defer res.Body.Close()

	if res.IsError() {
		return "", fmt.Errorf("cluster info returned status %s", res.Status())
	}

	var info struct {
		ClusterName string `json:"cluster_name"`
	}
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		return "", fmt.Errorf("decoding cluster info: %w", err)
	}

	return info.ClusterName, nil
}

func (s *Source) discoverIndices(ctx context.Context, clusterName string) ([]pluginsdk.Asset, []pluginsdk.Statistic, error) {
	res, err := s.client.Cat.Indices(
		s.client.Cat.Indices.WithContext(ctx),
		s.client.Cat.Indices.WithFormat("json"),
		s.client.Cat.Indices.WithBytes("b"),
		s.client.Cat.Indices.WithH("index", "health", "status", "uuid", "pri", "rep", "docs.count", "store.size", "creation.date.string"),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("listing indices: %w", err)
	}
	defer res.Body.Close()

	if res.IsError() {
		return nil, nil, fmt.Errorf("cat indices returned status %s", res.Status())
	}

	var indices []map[string]interface{}
	if err := json.NewDecoder(res.Body).Decode(&indices); err != nil {
		return nil, nil, fmt.Errorf("decoding indices: %w", err)
	}

	mappings, err := s.getMappings(ctx, indices)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to get index mappings")
		mappings = make(map[string]map[string]interface{})
	}

	var assets []pluginsdk.Asset
	var statistics []pluginsdk.Statistic

	for _, idx := range indices {
		indexName, _ := idx["index"].(string)
		if indexName == "" {
			continue
		}

		if !s.config.IncludeSystemIndices && strings.HasPrefix(indexName, ".") {
			continue
		}

		metadata := map[string]interface{}{
			"cluster":       clusterName,
			"index_name":    indexName,
			"health":        getString(idx, "health"),
			"status":        getString(idx, "status"),
			"uuid":          getString(idx, "uuid"),
			"shards":        getInt(idx, "pri"),
			"replicas":      getInt(idx, "rep"),
			"docs_count":    getInt64(idx, "docs.count"),
			"creation_date": getString(idx, "creation.date.string"),
		}

		mrnValue := s.config.AssetMRN("Table", "elasticsearch", indexName)
		name := indexName
		description := fmt.Sprintf("Elasticsearch index %s in cluster %s", indexName, clusterName)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		a := pluginsdk.Asset{
			Name:        &name,
			Description: &description,
			Type:        "Table",
			Providers:   []string{"Elasticsearch"},
			MRN:         &mrnValue,
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "Elasticsearch",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		}

		for _, link := range s.config.ExternalLinks {
			a.ExternalLinks = append(a.ExternalLinks, pluginsdk.AssetExternalLink{
				Name: link.Name,
				Icon: link.Icon,
				URL:  link.URL,
			})
		}

		if mapping, ok := mappings[indexName]; ok {
			columns := flattenMappingProperties("", mapping)
			if len(columns) > 0 {
				jsonBytes, err := json.Marshal(columns)
				if err != nil {
					log.Warn().Err(err).Str("index", indexName).Msg("Failed to marshal schema columns")
				} else {
					a.Schema = map[string]string{
						"columns": string(jsonBytes),
					}
				}
			}
		}

		assets = append(assets, a)

		if s.config.IncludeIndexStats {
			docsCount := getInt64(idx, "docs.count")
			statistics = append(statistics, pluginsdk.Statistic{
				AssetMRN:   mrnValue,
				MetricName: "docs_count",
				Value:      float64(docsCount),
			})
			// The size is no metadata, because it moves as segments merge and would rewrite the asset every time. A closed index has none.
			if getString(idx, "store.size") != "" {
				statistics = append(statistics, pluginsdk.Statistic{AssetMRN: mrnValue, MetricName: "asset.size_bytes", Value: float64(getInt64(idx, "store.size"))})
			}
		}
	}

	return assets, statistics, nil
}

func (s *Source) getMappings(ctx context.Context, indices []map[string]interface{}) (map[string]map[string]interface{}, error) {
	var indexNames []string
	for _, idx := range indices {
		name, _ := idx["index"].(string)
		if name == "" {
			continue
		}
		if !s.config.IncludeSystemIndices && strings.HasPrefix(name, ".") {
			continue
		}
		indexNames = append(indexNames, name)
	}

	if len(indexNames) == 0 {
		return nil, nil
	}

	res, err := s.client.Indices.GetMapping(
		s.client.Indices.GetMapping.WithContext(ctx),
		s.client.Indices.GetMapping.WithIndex(indexNames...),
	)
	if err != nil {
		return nil, fmt.Errorf("getting mappings: %w", err)
	}
	defer res.Body.Close()

	if res.IsError() {
		return nil, fmt.Errorf("get mappings returned status %s", res.Status())
	}

	var raw map[string]json.RawMessage
	if err := json.NewDecoder(res.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decoding mappings: %w", err)
	}

	result := make(map[string]map[string]interface{})
	for indexName, mappingJSON := range raw {
		var indexMapping struct {
			Mappings struct {
				Properties map[string]interface{} `json:"properties"`
			} `json:"mappings"`
		}
		if err := json.Unmarshal(mappingJSON, &indexMapping); err != nil {
			log.Warn().Err(err).Str("index", indexName).Msg("Failed to unmarshal mapping")
			continue
		}
		if indexMapping.Mappings.Properties != nil {
			result[indexName] = indexMapping.Mappings.Properties
		}
	}

	return result, nil
}

func flattenMappingProperties(prefix string, properties map[string]interface{}) []map[string]interface{} {
	var columns []map[string]interface{}

	// Fields go in name order, as the mapping API lists them, rather than Go's random map order, so an unchanged mapping gives the same schema on every run.
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, fieldName := range names {
		fieldDef := properties[fieldName]
		fullName := fieldName
		if prefix != "" {
			fullName = prefix + "." + fieldName
		}

		fieldMap, ok := fieldDef.(map[string]interface{})
		if !ok {
			continue
		}

		if nestedProps, ok := fieldMap["properties"].(map[string]interface{}); ok {
			columns = append(columns, flattenMappingProperties(fullName, nestedProps)...)
			continue
		}

		fieldType, _ := fieldMap["type"].(string)
		if fieldType == "" {
			continue
		}

		col := map[string]interface{}{
			"name": fullName,
			"type": fieldType,
		}

		if analyzer, ok := fieldMap["analyzer"].(string); ok {
			col["analyzer"] = analyzer
		}

		if index, ok := fieldMap["index"]; ok {
			col["index"] = fmt.Sprintf("%v", index)
		}

		columns = append(columns, col)
	}

	return columns
}

func (s *Source) discoverDataStreams(ctx context.Context, clusterName string) ([]pluginsdk.Asset, []pluginsdk.LineageEdge, error) {
	res, err := s.client.Indices.GetDataStream(
		s.client.Indices.GetDataStream.WithContext(ctx),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("listing data streams: %w", err)
	}
	defer res.Body.Close()

	if res.IsError() {
		return nil, nil, fmt.Errorf("get data streams returned status %s", res.Status())
	}

	var dsResponse struct {
		DataStreams []struct {
			Name           string `json:"name"`
			TimestampField struct {
				Name string `json:"name"`
			} `json:"timestamp_field"`
			Indices []struct {
				IndexName string `json:"index_name"`
			} `json:"indices"`
			Generation int    `json:"generation"`
			Status     string `json:"status"`
			ILMPolicy  string `json:"ilm_policy"`
			Template   string `json:"template"`
		} `json:"data_streams"`
	}
	if err := json.NewDecoder(res.Body).Decode(&dsResponse); err != nil {
		return nil, nil, fmt.Errorf("decoding data streams: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	for _, ds := range dsResponse.DataStreams {
		if !s.config.IncludeSystemIndices && strings.HasPrefix(ds.Name, ".") {
			continue
		}

		metadata := map[string]interface{}{
			"cluster":          clusterName,
			"data_stream_name": ds.Name,
			"timestamp_field":  ds.TimestampField.Name,
			"backing_indices":  len(ds.Indices),
			"generation":       ds.Generation,
			"status":           ds.Status,
			"ilm_policy":       ds.ILMPolicy,
			"template":         ds.Template,
		}

		mrnValue := s.config.AssetMRN("Data Stream", "elasticsearch", ds.Name)
		name := ds.Name
		description := fmt.Sprintf("Elasticsearch data stream %s in cluster %s", ds.Name, clusterName)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:        &name,
			Description: &description,
			Type:        "Data Stream",
			Providers:   []string{"Elasticsearch"},
			MRN:         &mrnValue,
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "Elasticsearch",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})

		for _, backingIndex := range ds.Indices {
			if !s.config.IncludeSystemIndices && strings.HasPrefix(backingIndex.IndexName, ".") {
				continue
			}
			indexMRN := s.config.AssetMRN("Table", "elasticsearch", backingIndex.IndexName)
			lineages = append(lineages, pluginsdk.LineageEdge{
				Source: mrnValue,
				Target: indexMRN,
				Type:   "CONTAINS",
			})
		}
	}

	return assets, lineages, nil
}

func (s *Source) discoverAliases(ctx context.Context, clusterName string) ([]pluginsdk.Asset, []pluginsdk.LineageEdge, error) {
	res, err := s.client.Cat.Aliases(
		s.client.Cat.Aliases.WithContext(ctx),
		s.client.Cat.Aliases.WithFormat("json"),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("listing aliases: %w", err)
	}
	defer res.Body.Close()

	if res.IsError() {
		return nil, nil, fmt.Errorf("cat aliases returned status %s", res.Status())
	}

	var aliasEntries []struct {
		Alias        string `json:"alias"`
		Index        string `json:"index"`
		Filter       string `json:"filter"`
		IsWriteIndex string `json:"is_write_index"`
	}
	if err := json.NewDecoder(res.Body).Decode(&aliasEntries); err != nil {
		return nil, nil, fmt.Errorf("decoding aliases: %w", err)
	}

	type aliasInfo struct {
		indices      []string
		isWriteIndex string
		hasFilter    bool
	}
	aliasMap := make(map[string]*aliasInfo)

	for _, entry := range aliasEntries {
		if !s.config.IncludeSystemIndices && strings.HasPrefix(entry.Alias, ".") {
			continue
		}
		info, ok := aliasMap[entry.Alias]
		if !ok {
			info = &aliasInfo{}
			aliasMap[entry.Alias] = info
		}
		info.indices = append(info.indices, entry.Index)
		if entry.IsWriteIndex == "true" {
			info.isWriteIndex = "true"
		}
		if entry.Filter != "-" && entry.Filter != "" {
			info.hasFilter = true
		}
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	for aliasName, info := range aliasMap {
		filterDefined := "false"
		if info.hasFilter {
			filterDefined = "true"
		}
		isWriteIndex := info.isWriteIndex
		if isWriteIndex == "" {
			isWriteIndex = "false"
		}

		metadata := map[string]interface{}{
			"cluster":        clusterName,
			"alias_name":     aliasName,
			"indices":        strings.Join(info.indices, ","),
			"is_write_index": isWriteIndex,
			"filter_defined": filterDefined,
		}

		mrnValue := s.config.AssetMRN("Alias", "elasticsearch", aliasName)
		name := aliasName
		description := fmt.Sprintf("Elasticsearch alias %s in cluster %s", aliasName, clusterName)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:        &name,
			Description: &description,
			Type:        "Alias",
			Providers:   []string{"Elasticsearch"},
			MRN:         &mrnValue,
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "Elasticsearch",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})

		for _, indexName := range info.indices {
			// An alias can point at a system index that discoverIndices
			// skipped, which would leave this edge referencing an MRN the run
			// never creates. Same filter as index and data stream discovery.
			if !s.config.IncludeSystemIndices && strings.HasPrefix(indexName, ".") {
				continue
			}
			indexMRN := s.config.AssetMRN("Table", "elasticsearch", indexName)
			lineages = append(lineages, pluginsdk.LineageEdge{
				Source: mrnValue,
				Target: indexMRN,
				Type:   "REFERENCES",
			})
		}
	}

	return assets, lineages, nil
}

func getString(m map[string]interface{}, key string) string {
	v, _ := m[key].(string)
	return v
}

func getInt(m map[string]interface{}, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case string:
		i, _ := strconv.Atoi(v)
		return i
	default:
		return 0
	}
}

func getInt64(m map[string]interface{}, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case string:
		i, _ := strconv.ParseInt(v, 10, 64)
		return i
	default:
		return 0
	}
}
