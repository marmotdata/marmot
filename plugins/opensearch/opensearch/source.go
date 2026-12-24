// Package opensearch discovers indices, data streams, and aliases from
// OpenSearch clusters.
package opensearch

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	opensearchgo "github.com/opensearch-project/opensearch-go/v5"
	"github.com/opensearch-project/opensearch-go/v5/errmask"
	"github.com/opensearch-project/opensearch-go/v5/opensearchapi"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "opensearch",
		MarmotVersion: ">=0.17.0",
		Name:          "OpenSearch",
		Description:   "Discover indices, data streams, and aliases from OpenSearch clusters",
		Icon:          "opensearch",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(OpenSearchIndexFields{}, "Index",
				""),
			pluginsdk.AssetSchemaOf(OpenSearchDataStreamFields{}, "Data Stream",
				""),
			pluginsdk.AssetSchemaOf(OpenSearchAliasFields{}, "Alias",
				""),
		},
	}
}

type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Addresses []string `json:"addresses" description:"List of OpenSearch node URLs" validate:"required"`
	Username  string   `json:"username" description:"Username for basic authentication"`
	Password  string   `json:"password" description:"Password for basic authentication" sensitive:"true"`

	TLSSkipVerify bool   `json:"tls_skip_verify" group:"Authentication" label:"TLS Skip Verify" description:"Skip TLS certificate verification" default:"false"`
	CACertPath    string `json:"ca_cert_path" group:"Authentication" label:"CA Certificate Path" description:"Path to a custom CA certificate file"`

	IncludeDataStreams   bool `json:"include_data_streams" group:"Discovery" description:"Discover data streams" default:"true"`
	IncludeAliases       bool `json:"include_aliases" group:"Discovery" description:"Discover aliases" default:"true"`
	IncludeIndexStats    bool `json:"include_index_stats" group:"Advanced" description:"Collect document count and store size metrics" default:"true"`
	IncludeSystemIndices bool `json:"include_system_indices" group:"Discovery" description:"Include system indices (prefixed with .)" default:"false"`
}

// Example configuration for the plugin
var _ = `
addresses:
  - "https://opensearch.company.com:9200"
username: "admin"
password: "admin"
tags:
  - "opensearch"
  - "search"
`

type Source struct {
	config *Config
	client *opensearchapi.Client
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

	s.config = config
	return rawConfig, nil
}

// answerTimeout is how long the cluster may take to start answering a request, which nothing else limits. It does not count the time the answer takes to arrive, and it is generous because the cluster works the whole answer out before it starts. Tests shorten it.
var answerTimeout = 60 * time.Second

func (s *Source) initClient() error {
	// The plugin talks only to the configured addresses, as the v4 client did: node discovery would swap them for the nodes' published addresses, which a cluster behind a load balancer, proxy or managed endpoint does not expose, and the client-side DNS cache would keep a stale address after a managed endpoint moves.
	cfg := opensearchgo.Config{
		Addresses:             s.config.Addresses,
		Username:              s.config.Username,
		Password:              s.config.Password,
		DiscoverNodesOnStart:  new(false),
		DiscoverNodesInterval: -1,
		DNSCacheRefresh:       -1,
		// The same node is not asked again once it has let the time run out, while another one may still answer.
		EnableRetryOnTimeout: len(s.config.Addresses) > 1,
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

	// The default request router can only be turned off through the environment; the plugin runs as its own process per call, so setting it here affects nothing else.
	if err := os.Setenv("OPENSEARCH_GO_ROUTER", "false"); err != nil {
		return fmt.Errorf("disabling the request router: %w", err)
	}

	// The plugin makes no bulk, search or write calls, so masking every partial-failure category only keeps the v4 behaviour should one be added.
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: cfg, Errors: errmask.New(errmask.All)})
	if err != nil {
		return fmt.Errorf("creating opensearch client: %w", err)
	}

	s.client = client
	return nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover
	// cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(pluginConfig); err != nil {
		return nil, err
	}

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
		Msg("OpenSearch discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:       assets,
		Lineage:      lineages,
		Statistics:   statistics,
		NotRead:      notRead,
		ZoneBindings: s.zoneBindings(),
	}, nil
}

// zoneBindings names the cluster's node addresses so other plugins can resolve them to this zone.
func (s *Source) zoneBindings() []pluginsdk.ZoneBinding {
	var bindings []pluginsdk.ZoneBinding
	seen := map[string]bool{}
	for _, address := range s.config.Addresses {
		host := addressHostPort(address)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		bindings = append(bindings, pluginsdk.ZoneBinding{Provider: "OpenSearch", Host: host, Zone: s.config.Zone})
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
	resp, err := s.client.Info(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("getting cluster info: %w", err)
	}
	return resp.ClusterName, nil
}

func (s *Source) discoverIndices(ctx context.Context, clusterName string) ([]pluginsdk.Asset, []pluginsdk.Statistic, error) {
	// _cat/indices answers only its default columns unless h names them, and creation.date.string is not one of the defaults; the typed v5 request has no h parameter, so this one is sent raw.
	var indices []catIndex
	err := getJSON(ctx, s.client, "/_cat/indices", url.Values{
		"format": {"json"},
		"bytes":  {"b"},
		"h":      {"health,status,index,uuid,pri,rep,docs.count,store.size,creation.date.string"},
	}, &indices)
	if err != nil {
		return nil, nil, fmt.Errorf("listing indices: %w", err)
	}

	var indexNames []string
	for _, idx := range indices {
		if idx.Index == "" {
			continue
		}
		if !s.config.IncludeSystemIndices && strings.HasPrefix(idx.Index, ".") {
			continue
		}
		indexNames = append(indexNames, idx.Index)
	}

	mappings, err := s.getMappings(ctx, indexNames)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to get index mappings")
		mappings = make(map[string]map[string]interface{})
	}

	var assets []pluginsdk.Asset
	var statistics []pluginsdk.Statistic

	for _, idx := range indices {
		if idx.Index == "" {
			continue
		}
		if !s.config.IncludeSystemIndices && strings.HasPrefix(idx.Index, ".") {
			continue
		}

		var shards, replicas int
		if idx.Primary != nil {
			shards = *idx.Primary
		}
		if idx.Replica != nil {
			replicas = *idx.Replica
		}
		var docsCount int64
		if idx.DocsCount != nil {
			docsCount = int64(*idx.DocsCount)
		}

		metadata := map[string]interface{}{
			"cluster":       clusterName,
			"index_name":    idx.Index,
			"health":        idx.Health,
			"status":        idx.Status,
			"uuid":          idx.UUID,
			"shards":        shards,
			"replicas":      replicas,
			"docs_count":    docsCount,
			"creation_date": idx.CreationDateString,
		}

		mrnValue := s.config.AssetMRN("Table", "opensearch", idx.Index)
		name := idx.Index
		description := fmt.Sprintf("OpenSearch index %s in cluster %s", idx.Index, clusterName)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		a := pluginsdk.Asset{
			Name:        &name,
			Description: &description,
			Type:        "Table",
			Providers:   []string{"OpenSearch"},
			MRN:         &mrnValue,
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "OpenSearch",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		}

		if len(s.config.ExternalLinks) > 0 {
			for _, link := range s.config.ExternalLinks {
				a.ExternalLinks = append(a.ExternalLinks, pluginsdk.AssetExternalLink{
					Name: link.Name,
					Icon: link.Icon,
					URL:  link.URL,
				})
			}
		}

		if mapping, ok := mappings[idx.Index]; ok {
			columns := flattenMappingProperties("", mapping)
			if len(columns) > 0 {
				jsonBytes, err := json.Marshal(columns)
				if err != nil {
					log.Warn().Err(err).Str("index", idx.Index).Msg("Failed to marshal schema columns")
				} else {
					a.Schema = map[string]string{
						"columns": string(jsonBytes),
					}
				}
			}
		}

		assets = append(assets, a)

		if s.config.IncludeIndexStats {
			statistics = append(statistics, pluginsdk.Statistic{
				AssetMRN:   mrnValue,
				MetricName: "docs_count",
				Value:      float64(docsCount),
			})
			// The size is no metadata, because it moves as segments merge and would rewrite the asset every time. A closed index has none.
			if idx.StoreSize != nil {
				statistics = append(statistics, pluginsdk.Statistic{AssetMRN: mrnValue, MetricName: "asset.size_bytes", Value: float64(*idx.StoreSize)})
			}
		}
	}

	return assets, statistics, nil
}

func (s *Source) getMappings(ctx context.Context, indexNames []string) (map[string]map[string]interface{}, error) {
	if len(indexNames) == 0 {
		return nil, nil
	}

	// Read raw rather than through the typed v5 response, which fails the whole decode on a field type its API specification does not know and would lose every index's schema.
	var resp map[string]struct {
		Mappings json.RawMessage `json:"mappings"`
	}
	if err := getJSON(ctx, s.client, "/"+strings.Join(indexNames, ",")+"/_mapping", nil, &resp); err != nil {
		return nil, fmt.Errorf("getting mappings: %w", err)
	}

	result := make(map[string]map[string]interface{})
	for indexName, indexMapping := range resp {
		var parsed struct {
			Properties map[string]interface{} `json:"properties"`
		}
		if err := json.Unmarshal(indexMapping.Mappings, &parsed); err != nil {
			log.Warn().Err(err).Str("index", indexName).Msg("Failed to unmarshal mapping")
			continue
		}
		if parsed.Properties != nil {
			result[indexName] = parsed.Properties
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
	resp, err := s.client.Indices.GetDataStream(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("listing data streams: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	for _, ds := range resp.DataStreams {
		if !s.config.IncludeSystemIndices && strings.HasPrefix(ds.Name, ".") {
			continue
		}

		metadata := map[string]interface{}{
			"cluster":          clusterName,
			"data_stream_name": ds.Name,
			"timestamp_field":  ds.TimestampField.Name,
			"backing_indices":  len(ds.Indices),
			"generation":       int(ds.Generation),
			"status":           ds.Status,
			"template":         ds.Template,
		}

		mrnValue := s.config.AssetMRN("Data Stream", "opensearch", ds.Name)
		name := ds.Name
		description := fmt.Sprintf("OpenSearch data stream %s in cluster %s", ds.Name, clusterName)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:        &name,
			Description: &description,
			Type:        "Data Stream",
			Providers:   []string{"OpenSearch"},
			MRN:         &mrnValue,
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "OpenSearch",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})

		for _, backingIndex := range ds.Indices {
			if !s.config.IncludeSystemIndices && strings.HasPrefix(backingIndex.IndexName, ".") {
				continue
			}
			indexMRN := s.config.AssetMRN("Table", "opensearch", backingIndex.IndexName)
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
	resp, err := s.client.Cat.Aliases(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("listing aliases: %w", err)
	}

	type aliasInfo struct {
		indices      []string
		isWriteIndex string
		hasFilter    bool
	}
	aliasMap := make(map[string]*aliasInfo)

	for _, record := range resp.Records {
		alias, index := deref(record.Alias), deref(record.Index)
		if !s.config.IncludeSystemIndices && strings.HasPrefix(alias, ".") {
			continue
		}
		info, ok := aliasMap[alias]
		if !ok {
			info = &aliasInfo{}
			aliasMap[alias] = info
		}
		info.indices = append(info.indices, index)
		if deref(record.IsWriteIndex) == "true" {
			info.isWriteIndex = "true"
		}
		if filter := deref(record.Filter); filter != "-" && filter != "" {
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

		mrnValue := s.config.AssetMRN("Alias", "opensearch", aliasName)
		name := aliasName
		description := fmt.Sprintf("OpenSearch alias %s in cluster %s", aliasName, clusterName)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:        &name,
			Description: &description,
			Type:        "Alias",
			Providers:   []string{"OpenSearch"},
			MRN:         &mrnValue,
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "OpenSearch",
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
			indexMRN := s.config.AssetMRN("Table", "opensearch", indexName)
			lineages = append(lineages, pluginsdk.LineageEdge{
				Source: mrnValue,
				Target: indexMRN,
				Type:   "REFERENCES",
			})
		}
	}

	return assets, lineages, nil
}

// catIndex is one row of _cat/indices in JSON format, which gives every column as a string or null.
type catIndex struct {
	Health             string `json:"health"`
	Status             string `json:"status"`
	Index              string `json:"index"`
	UUID               string `json:"uuid"`
	Primary            *int   `json:"pri,string"`
	Replica            *int   `json:"rep,string"`
	DocsCount          *int   `json:"docs.count,string"`
	CreationDateString string `json:"creation.date.string"`
	StoreSize          *int64 `json:"store.size,string"`
}

// rawRequest is a GET the typed client cannot express, sent through the same client so it keeps the configured addresses, credentials, TLS and retries.
type rawRequest struct {
	path  string
	query url.Values
}

func (r rawRequest) GetRequest(method string) (*http.Request, error) {
	u := url.URL{Path: r.path, RawQuery: r.query.Encode()}
	return http.NewRequest(method, u.String(), nil)
}

// getJSON sends a raw GET and decodes the JSON answer into dest, failing on an error status as the typed calls do.
func getJSON[T any](ctx context.Context, client *opensearchapi.Client, path string, query url.Values, dest *T) error {
	resp, err := opensearchgo.Execute(ctx, client.Client, http.MethodGet, rawRequest{path: path, query: query}, dest)
	if err != nil {
		return err
	}
	if resp.IsError() {
		body := resp.RawBody()
		const maxErrorBody = 512
		if len(body) > maxErrorBody {
			body = body[:maxErrorBody]
		}
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
