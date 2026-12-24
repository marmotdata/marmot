// Package bigquery discovers datasets and tables from Google BigQuery
// projects.
package bigquery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"cloud.google.com/go/bigquery"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "bigquery",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Google BigQuery",
		Description:   "Discover datasets and tables from Google BigQuery projects",
		Icon:          "bigquery",
		Category:      "data-warehouse",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Statistics", "Query", "Data Preview", "Tools", "Triggers", "Unread Parts"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.GCPIdentitySignInAt("")},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(BigQueryDatasetFields{}, "Dataset",
				""),
			pluginsdk.AssetSchemaOf(BigQueryTableFields{}, "Table",
				""),
			pluginsdk.AssetSchemaOf(BigQueryColumnFields{}, "Column",
				""),
		},
	}
}

type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	ProjectID             string `json:"project_id" label:"Project ID" description:"Google Cloud Project ID" validate:"required"`
	CredentialsPath       string `json:"credentials_path,omitempty" description:"Path to service account credentials JSON file"`
	CredentialsJSON       string `json:"credentials_json,omitempty" description:"Service account credentials JSON content" sensitive:"true"`
	UseDefaultCredentials bool   `json:"use_default_credentials" group:"Authentication" description:"Use default Google Cloud credentials" default:"false"`
	// Federation: the pipeline presents a Marmot identity token and no
	// key exists anywhere. Requires Marmot Cloud or Marmot Enterprise.
	WorkloadIdentityProvider string `json:"workload_identity_provider,omitempty" group:"Authentication" label:"Workload Identity Provider" description:"Workload Identity Federation provider to exchange the Marmot identity token at, projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>. Setting it federates: no key is needed; grant the pipeline's subject roles/bigquery.metadataViewer on the project"`
	ServiceAccount           string `json:"service_account,omitempty" group:"Authentication" label:"Then impersonate service account" description:"Optional. A service account to act as after signing in; empty acts as the federated principal directly"`

	IncludeDatasets       bool `json:"include_datasets" group:"Discovery" description:"Whether to discover datasets" default:"true"`
	IncludeTableStats     bool `json:"include_table_stats" group:"Advanced" description:"Whether to include table statistics (row count, size)" default:"true"`
	IncludeViews          bool `json:"include_views" group:"Discovery" description:"Whether to discover views" default:"true"`
	IncludeExternalTables bool `json:"include_external_tables" group:"Discovery" description:"Whether to discover external tables" default:"true"`
	ExcludeSystemDatasets bool `json:"exclude_system_datasets" group:"Discovery" description:"Whether to exclude system datasets (_script, _analytics, etc.)" default:"true"`
	MaxConcurrentRequests int  `json:"max_concurrent_requests" group:"Advanced" description:"Maximum number of concurrent API requests" default:"10" validate:"omitempty,min=1,max=100"`

	IncludeJobLineage      bool `json:"include_job_lineage" group:"Discovery" label:"Lineage from job history" description:"Read lineage from the query jobs in INFORMATION_SCHEMA.JOBS: a FEEDS edge from each table a job read to the table it wrote. Needs bigquery.jobs.listAll on the project, which roles/bigquery.resourceViewer grants; without it the run fails" default:"false"`
	JobLineageLookbackDays int  `json:"job_lineage_lookback_days,omitempty" group:"Discovery" label:"Job lineage lookback in days" description:"How many days of job history to read lineage from, up to the 180 days BigQuery keeps" default:"7" validate:"omitempty,min=1,max=180"`

	MaxBytesBilled int64 `json:"max_bytes_billed,omitempty" group:"Advanced" label:"Max Bytes Billed" description:"Caps the bytes any query the plugin runs may bill for: data queries, previews of views and external tables, job lineage and materialized view refreshes. BigQuery fails a query rather than exceed it, and a data query whose dry run already estimates more is refused before it runs. Defaults to 10GiB (10737418240); 0 also means the default" default:"10737418240" validate:"omitempty,min=0"`

	// Tools bounds what tools may change. It is set with the pipeline, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which datasets tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// ToolsConfig bounds what the write tools may change, on top of what the service account may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Datasets []string `json:"datasets,omitempty" label:"Datasets" description:"Datasets in the project whose tables, materialized views and jobs the write tools may change. Empty allows no changes; reads need no entry here."`
}

// Example configuration for the plugin
var _ = `
project_id: "company-data-warehouse"
# Keyless, on Marmot Cloud or Enterprise: the pipeline's identity is
# exchanged at this provider. Or use credentials_path / credentials_json.
workload_identity_provider: "projects/123456789/locations/global/workloadIdentityPools/marmot/providers/marmot"
tags:
  - "bigquery"
  - "data-warehouse"
`

// gcpCredentials is the plugin's flat credential fields in the SDK's
// shape, which knows how to federate.
func (c *Config) gcpCredentials() *pluginsdk.GCPCredentials {
	return &pluginsdk.GCPCredentials{
		CredentialsJSON:          c.CredentialsJSON,
		CredentialsFile:          c.CredentialsPath,
		WorkloadIdentityProvider: c.WorkloadIdentityProvider,
		ServiceAccount:           c.ServiceAccount,
	}
}

type Source struct {
	config *Config
	client *bigquery.Client

	// query is the client data queries share across calls.
	query queryClients

	// connectTimeout bounds the connection check before discovery. Zero means defaultConnectTimeout; tests shorten it.
	connectTimeout time.Duration

	// now is the watch's clock; tests set it.
	now func() time.Time
}

// bigqueryReadOnlyScope is all discovery needs; the IAM role bound to
// the pipeline's subject decides what it may read.
const bigqueryReadOnlyScope = "https://www.googleapis.com/auth/bigquery.readonly"

// datasetMRN names a dataset by project and dataset id.
func (s *Source) datasetMRN(datasetID string) string {
	return s.config.AssetMRN("Dataset", "BigQuery", s.config.ProjectID, datasetID)
}

// tableMRN names a table, view or external table by project, dataset and table id.
func (s *Source) tableMRN(assetType, datasetID, tableID string) string {
	return s.config.AssetMRN(assetType, "BigQuery", s.config.ProjectID, datasetID, tableID)
}

type TableType string

const (
	TableTypeTable    TableType = "TABLE"
	TableTypeView     TableType = "VIEW"
	TableTypeExternal TableType = "EXTERNAL"
)

func (c *Config) ApplyDefaults(rawConfig pluginsdk.RawConfig) {
	if c.MaxConcurrentRequests == 0 {
		c.MaxConcurrentRequests = 10
	}

	if _, exists := rawConfig["include_datasets"]; !exists {
		c.IncludeDatasets = true
	}
	if _, exists := rawConfig["include_table_stats"]; !exists {
		c.IncludeTableStats = true
	}
	if _, exists := rawConfig["include_views"]; !exists {
		c.IncludeViews = true
	}
	if _, exists := rawConfig["include_external_tables"]; !exists {
		c.IncludeExternalTables = true
	}
	if _, exists := rawConfig["exclude_system_datasets"]; !exists {
		c.ExcludeSystemDatasets = true
	}
	// Every query the plugin runs carries a cap, so an unset or zero cap is the default rather than none.
	if c.MaxBytesBilled <= 0 {
		c.MaxBytesBilled = defaultMaxBytesBilled
	}
	if c.JobLineageLookbackDays == 0 {
		c.JobLineageLookbackDays = defaultJobLineageLookbackDays
	}
}

// parseConfig decodes, defaults and validates a raw config without touching the Source, so a query call can build its own copy independently of whatever Validate or Discover last stored.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	config.ApplyDefaults(rawConfig)

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	return config, nil
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}

	// Derives the token audience into rawConfig when a provider is set,
	// so the host knows to mint; refuses a provider next to a key.
	creds := config.gcpCredentials()
	if err := creds.Federate(rawConfig); err != nil {
		return nil, err
	}
	config.WorkloadIdentityProvider = creds.WorkloadIdentityProvider

	authMethods := 0
	if config.CredentialsPath != "" {
		authMethods++
	}
	if config.CredentialsJSON != "" {
		authMethods++
	}
	if config.UseDefaultCredentials {
		authMethods++
	}
	if config.WorkloadIdentityProvider != "" {
		authMethods++
	}

	if authMethods == 0 {
		return nil, fmt.Errorf("at least one authentication method must be provided: credentials_path, credentials_json, use_default_credentials, or workload_identity_provider")
	}
	if authMethods > 1 {
		return nil, fmt.Errorf("only one authentication method should be provided")
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover
	// cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(pluginConfig); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	if err := s.initClient(ctx); err != nil {
		return nil, fmt.Errorf("initializing BigQuery client: %w", err)
	}
	defer s.closeClient()

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var statistics []pluginsdk.Statistic

	// Discover datasets
	log.Debug().Msg("Starting dataset discovery")
	// A failed dataset listing fails the run, because a run without datasets would withdraw the whole project.
	datasetAssets, err := s.discoverDatasets(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering datasets: %w", err)
	}
	if s.config.IncludeDatasets {
		assets = append(assets, datasetAssets...)
		log.Debug().Int("count", len(datasetAssets)).Msg("Discovered datasets")
	}

	// Discover tables in all datasets
	for _, datasetAsset := range datasetAssets {
		if datasetAsset.Type != "Dataset" {
			continue
		}

		datasetID := *datasetAsset.Name

		log.Debug().Str("dataset", datasetID).Msg("Starting table discovery")
		// A dataset whose tables cannot be read fails the run, because its tables would otherwise be withdrawn.
		tableAssets, tableStats, err := s.discoverTables(ctx, datasetID)
		if err != nil {
			return nil, fmt.Errorf("discovering tables: %w", err)
		}
		statistics = append(statistics, tableStats...)

		assets = append(assets, tableAssets...)
		log.Debug().Int("count", len(tableAssets)).Str("dataset", datasetID).Msg("Discovered tables")

		// Only create lineage if datasets are included
		if s.config.IncludeDatasets {
			for _, tableAsset := range tableAssets {
				lineages = append(lineages, pluginsdk.LineageEdge{
					Source: *datasetAsset.MRN,
					Target: *tableAsset.MRN,
					Type:   "CONTAINS",
				})
			}
		}
	}

	// Views can read any dataset, so their lineage waits for every table.
	lineages = append(lineages, s.discoverViewLineage(ctx, assets)...)

	if s.config.IncludeJobLineage {
		edges, err := s.discoverJobLineage(ctx, datasetAssets, assets, s.readJobPairs)
		if err != nil {
			return nil, fmt.Errorf("reading job lineage: %w", err)
		}
		lineages = append(lineages, edges...)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:     assets,
		Lineage:    lineages,
		Statistics: statistics,
	}, nil
}

// newClient builds a BigQuery client for config, authenticated for scope.
// BIGQUERY_EMULATOR_HOST takes over from every other auth field when set, so
// discovery, sample data and data queries alike run unauthenticated against
// an emulator in tests.
func newClient(ctx context.Context, config *Config, scope string) (*bigquery.Client, error) {
	var opts []option.ClientOption

	emulatorHost := os.Getenv("BIGQUERY_EMULATOR_HOST")
	switch {
	case emulatorHost != "":
		if !strings.HasPrefix(emulatorHost, "http://") {
			emulatorHost = "http://" + emulatorHost
		}
		opts = append(opts, option.WithEndpoint(emulatorHost))
		opts = append(opts, option.WithoutAuthentication())
	case config.WorkloadIdentityProvider != "":
		// The Marmot identity token the host minted for this run is
		// exchanged at Google STS; the SDK reads it from the file the
		// host keeps fresh, so a long run follows the refreshes.
		creds := config.gcpCredentials()
		ts, err := creds.TokenSource(ctx, scope)
		if err != nil {
			return nil, fmt.Errorf("configuring workload identity federation: %w", err)
		}
		opts = append(opts, option.WithTokenSource(ts))
	case config.CredentialsPath != "":
		opts = append(opts, option.WithCredentialsFile(config.CredentialsPath))
	case config.CredentialsJSON != "":
		opts = append(opts, option.WithCredentialsJSON([]byte(config.CredentialsJSON)))
	}

	client, err := bigquery.NewClient(ctx, config.ProjectID, opts...)
	if err != nil {
		return nil, fmt.Errorf("creating BigQuery client: %w", err)
	}
	return client, nil
}

// defaultConnectTimeout bounds the connection check before discovery.
const defaultConnectTimeout = 30 * time.Second

func (s *Source) initClient(ctx context.Context) error {
	// Job lineage runs a query, which the read-only scope does not allow.
	scope := bigqueryReadOnlyScope
	if s.config.IncludeJobLineage {
		scope = bigquery.Scope
	}
	client, err := newClient(ctx, s.config, scope)
	if err != nil {
		return err
	}
	s.client = client

	// The client retries a refused connection for as long as the context allows, so the check gets a short deadline of its own and an unreachable API fails the run in seconds.
	timeout := s.connectTimeout
	if timeout <= 0 {
		timeout = defaultConnectTimeout
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	it := client.Datasets(checkCtx)
	it.PageInfo().MaxSize = 1
	_, err = it.Next()
	if err != nil && err != iterator.Done {
		return fmt.Errorf("testing BigQuery connection: %w", err)
	}

	log.Debug().Str("project_id", s.config.ProjectID).Msg("Successfully connected to BigQuery")
	return nil
}

func (s *Source) closeClient() {
	if s.client != nil {
		s.client.Close()
		s.client = nil
	}
}

func (s *Source) discoverDatasets(ctx context.Context) ([]pluginsdk.Asset, error) {
	log.Debug().Str("project_id", s.config.ProjectID).Msg("Discovering datasets")

	it := s.client.Datasets(ctx)
	var assets []pluginsdk.Asset

	for {
		dataset, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("listing datasets: %w", err)
		}

		datasetID := dataset.DatasetID

		if s.config.ExcludeSystemDatasets && s.isSystemDataset(datasetID) {
			log.Debug().Str("dataset", datasetID).Msg("Skipping system dataset")
			continue
		}

		datasetRef := s.client.Dataset(datasetID)
		metadata, err := datasetRef.Metadata(ctx)
		if isNotFound(err) {
			log.Debug().Str("dataset", datasetID).Msg("Dataset deleted since it was listed")
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading metadata of dataset %s: %w", datasetID, err)
		}

		log.Debug().
			Str("dataset", datasetID).
			Str("location", metadata.Location).
			Time("created", metadata.CreationTime).
			Msg("Found dataset")

		assetMetadata := make(map[string]interface{})
		assetMetadata["project_id"] = s.config.ProjectID
		assetMetadata["dataset_id"] = datasetID
		assetMetadata["location"] = metadata.Location
		assetMetadata["creation_time"] = metadata.CreationTime.Format(time.RFC3339)
		assetMetadata["last_modified"] = metadata.LastModifiedTime.Format(time.RFC3339)

		if metadata.Description != "" {
			assetMetadata["description"] = metadata.Description
		}

		if metadata.DefaultTableExpiration > 0 {
			assetMetadata["default_table_expiration"] = metadata.DefaultTableExpiration.String()
		}

		if metadata.DefaultPartitionExpiration > 0 {
			assetMetadata["default_partition_expiration"] = metadata.DefaultPartitionExpiration.String()
		}

		if len(metadata.Labels) > 0 {
			assetMetadata["labels"] = metadata.Labels
		}

		if len(metadata.Access) > 0 {
			assetMetadata["access_entries_count"] = len(metadata.Access)
		}

		mrnValue := s.datasetMRN(datasetID)

		processedTags := pluginsdk.InterpolateTags(s.config.Tags, assetMetadata)

		assets = append(assets, pluginsdk.Asset{
			Name:      &datasetID,
			MRN:       &mrnValue,
			Type:      "Dataset",
			Providers: []string{"BigQuery"},
			Metadata:  assetMetadata,
			Tags:      processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "BigQuery",
				LastSyncAt: time.Now(),
				Properties: assetMetadata,
				Priority:   1,
			}},
		})
	}

	log.Debug().Int("count", len(assets)).Msg("Discovered datasets")
	return assets, nil
}

// isNotFound reports whether BigQuery answered 404, which for an object just listed means it was deleted since.
func isNotFound(err error) bool {
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound
}

func (s *Source) discoverTables(ctx context.Context, datasetID string) ([]pluginsdk.Asset, []pluginsdk.Statistic, error) {
	dataset := s.client.Dataset(datasetID)
	it := dataset.Tables(ctx)

	var assets []pluginsdk.Asset
	var stats []pluginsdk.Statistic

	for {
		table, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("listing tables in dataset %s: %w", datasetID, err)
		}

		tableID := table.TableID

		metadata, err := table.Metadata(ctx)
		if isNotFound(err) {
			log.Debug().Str("table", tableID).Str("dataset", datasetID).Msg("Table deleted since it was listed")
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading metadata of table %s.%s: %w", datasetID, tableID, err)
		}

		tableType := s.getTableType(metadata)

		if tableType == TableTypeView && !s.config.IncludeViews {
			continue
		}

		if tableType == TableTypeExternal && !s.config.IncludeExternalTables {
			continue
		}

		log.Debug().
			Str("table", tableID).
			Str("dataset", datasetID).
			Str("type", string(tableType)).
			Msg("Found table")

		assetMetadata := make(map[string]interface{})
		assetMetadata["project_id"] = s.config.ProjectID
		assetMetadata["dataset_id"] = datasetID
		assetMetadata["table_id"] = tableID
		assetMetadata["table_type"] = string(tableType)
		assetMetadata["creation_time"] = metadata.CreationTime.Format(time.RFC3339)
		assetMetadata["last_modified"] = metadata.LastModifiedTime.Format(time.RFC3339)

		if metadata.Description != "" {
			assetMetadata["description"] = metadata.Description
		}

		if !metadata.ExpirationTime.IsZero() {
			assetMetadata["expiration_time"] = metadata.ExpirationTime.Format(time.RFC3339)
		}

		if len(metadata.Labels) > 0 {
			assetMetadata["labels"] = metadata.Labels
		}

		if s.config.IncludeTableStats && tableType == TableTypeTable {
			if metadata.NumRows > 0 {
				assetMetadata["num_rows"] = metadata.NumRows
			}
			if metadata.NumBytes > 0 {
				assetMetadata["num_bytes"] = metadata.NumBytes
			}
		}

		if metadata.TimePartitioning != nil {
			assetMetadata["time_partitioning_type"] = string(metadata.TimePartitioning.Type)
			if metadata.TimePartitioning.Field != "" {
				assetMetadata["time_partitioning_field"] = metadata.TimePartitioning.Field
			}
			if metadata.TimePartitioning.Expiration > 0 {
				assetMetadata["partition_expiration"] = metadata.TimePartitioning.Expiration.String()
			}
		}

		if metadata.RangePartitioning != nil {
			assetMetadata["range_partitioning_field"] = metadata.RangePartitioning.Field
		}

		if metadata.Clustering != nil && len(metadata.Clustering.Fields) > 0 {
			assetMetadata["clustering_fields"] = metadata.Clustering.Fields
		}

		if tableType == TableTypeView && metadata.ViewQuery != "" {
			assetMetadata["view_query"] = metadata.ViewQuery
			if metadata.UseLegacySQL {
				assetMetadata["use_legacy_sql"] = true
			}
		}

		if metadata.MaterializedView != nil && metadata.MaterializedView.Query != "" {
			assetMetadata["materialized_view_query"] = metadata.MaterializedView.Query
		}

		if tableType == TableTypeExternal && metadata.ExternalDataConfig != nil {
			externalConfig := make(map[string]interface{})
			externalConfig["source_format"] = string(metadata.ExternalDataConfig.SourceFormat)
			if len(metadata.ExternalDataConfig.SourceURIs) > 0 {
				externalConfig["source_uris"] = metadata.ExternalDataConfig.SourceURIs
			}
			assetMetadata["external_data_config"] = externalConfig
		}

		if metadata.TableConstraints != nil {
			setForeignKeys(assetMetadata, s.tableKeys(metadata.TableConstraints.ForeignKeys))
		}

		var assetType string
		var assetDesc string

		switch tableType {
		case TableTypeTable:
			assetType = "Table"
			assetDesc = fmt.Sprintf("BigQuery table %s.%s in project %s", datasetID, tableID, s.config.ProjectID)
		case TableTypeView:
			assetType = "View"
			assetDesc = fmt.Sprintf("BigQuery view %s.%s in project %s", datasetID, tableID, s.config.ProjectID)
		case TableTypeExternal:
			assetType = "ExternalTable"
			assetDesc = fmt.Sprintf("BigQuery external table %s.%s in project %s", datasetID, tableID, s.config.ProjectID)
		default:
			continue
		}

		mrnValue := s.tableMRN(assetType, datasetID, tableID)

		if s.config.IncludeTableStats && tableType == TableTypeTable {
			stats = append(stats,
				pluginsdk.Statistic{AssetMRN: mrnValue, MetricName: "asset.row_count", Value: float64(metadata.NumRows)},
				pluginsdk.Statistic{AssetMRN: mrnValue, MetricName: "asset.size_bytes", Value: float64(metadata.NumBytes)},
			)
		}

		processedTags := pluginsdk.InterpolateTags(s.config.Tags, assetMetadata)

		var schema map[string]string
		if metadata.Schema != nil && (tableType == TableTypeTable || tableType == TableTypeView) {
			jsonSchema := s.generateJSONSchema(metadata.Schema, tableID)
			schemaBytes, _ := json.Marshal(jsonSchema)
			schema = map[string]string{"json_schema": string(schemaBytes)}
		}

		assets = append(assets, pluginsdk.Asset{
			Name:        &tableID,
			MRN:         &mrnValue,
			Type:        assetType,
			Providers:   []string{"BigQuery"},
			Description: &assetDesc,
			Metadata:    assetMetadata,
			Schema:      schema,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "BigQuery",
				LastSyncAt: time.Now(),
				Properties: assetMetadata,
				Priority:   1,
			}},
		})
		addViewSQL(&assets[len(assets)-1])
	}

	return assets, stats, nil
}

func (s *Source) getTableType(metadata *bigquery.TableMetadata) TableType {
	if metadata.ViewQuery != "" {
		return TableTypeView
	}
	if metadata.ExternalDataConfig != nil {
		return TableTypeExternal
	}
	return TableTypeTable
}

func (s *Source) isSystemDataset(datasetID string) bool {
	systemPrefixes := []string{
		"_script",
		"_analytics",
		"_bqmetadata",
		"_vt",
		"__REALTIME",
		"_usage",
	}

	for _, prefix := range systemPrefixes {
		if strings.HasPrefix(datasetID, prefix) {
			return true
		}
	}

	return false
}

func (s *Source) generateJSONSchema(bqSchema bigquery.Schema, tableName string) map[string]interface{} {
	schema := map[string]interface{}{
		"$schema":    "http://json-schema.org/draft-07/schema#",
		"type":       "object",
		"title":      tableName,
		"properties": s.convertFieldsToProperties(bqSchema),
		"required":   s.extractRequiredFields(bqSchema),
	}
	return schema
}

func (s *Source) convertFieldsToProperties(fields bigquery.Schema) map[string]interface{} {
	properties := make(map[string]interface{})

	for _, field := range fields {
		properties[field.Name] = s.convertFieldToProperty(field)
	}

	return properties
}

func (s *Source) convertFieldToProperty(field *bigquery.FieldSchema) map[string]interface{} {
	property := s.convertBigQueryTypeToJSONType(field.Type, field.Schema)
	// JSON has one type for NUMERIC, TIMESTAMP, DATETIME and STRING, and a column's own description replaces the note that would tell them apart.
	property["bigQueryType"] = string(field.Type)
	if field.Repeated {
		property = map[string]interface{}{
			"type":  "array",
			"items": property,
		}
	}

	if field.Description != "" {
		property["description"] = field.Description
	}
	return property
}

func (s *Source) convertBigQueryTypeToJSONType(bqType bigquery.FieldType, schema bigquery.Schema) map[string]interface{} {
	switch bqType {
	case bigquery.StringFieldType:
		return map[string]interface{}{"type": "string"}
	case bigquery.IntegerFieldType:
		return map[string]interface{}{"type": "integer"}
	case bigquery.FloatFieldType:
		return map[string]interface{}{"type": "number"}
	case bigquery.BooleanFieldType:
		return map[string]interface{}{"type": "boolean"}
	case bigquery.TimestampFieldType:
		return map[string]interface{}{
			"type":   "string",
			"format": "date-time",
		}
	case bigquery.DateFieldType:
		return map[string]interface{}{
			"type":   "string",
			"format": "date",
		}
	case bigquery.TimeFieldType:
		return map[string]interface{}{
			"type":   "string",
			"format": "time",
		}
	case bigquery.DateTimeFieldType:
		return map[string]interface{}{
			"type":   "string",
			"format": "date-time",
		}
	case bigquery.NumericFieldType, bigquery.BigNumericFieldType:
		return map[string]interface{}{
			"type":        "string",
			"description": "Numeric value as string to preserve precision",
		}
	case bigquery.BytesFieldType:
		return map[string]interface{}{
			"type":            "string",
			"contentEncoding": "base64",
		}
	case bigquery.RecordFieldType:
		return map[string]interface{}{
			"type":       "object",
			"properties": s.convertFieldsToProperties(schema),
			"required":   s.extractRequiredFields(schema),
		}
	case bigquery.GeographyFieldType:
		return map[string]interface{}{
			"type":        "string",
			"description": "Geography in WKT format",
		}
	case bigquery.JSONFieldType:
		return map[string]interface{}{
			"type": "object",
		}
	default:
		return map[string]interface{}{
			"type":        "string",
			"description": fmt.Sprintf("BigQuery type: %s", bqType),
		}
	}
}

func (s *Source) extractRequiredFields(fields bigquery.Schema) []string {
	var required []string
	for _, field := range fields {
		if field.Required {
			required = append(required, field.Name)
		}
	}
	return required
}
