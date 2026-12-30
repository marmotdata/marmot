// Package dbt discovers models, sources, seeds and lineage from a DBT
// (Data Build Tool) project's target artifacts.
package dbt

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "dbt",
		MarmotVersion: ">=0.13.0",
		Name:          "dbt",
		Description:   "Ingest metadata from DBT (Data Build Tool) projects including models, tests, and lineage",
		Icon:          "dbt",
		Category:      "transformation",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(DBTModelFields{}, "Model",
				"DBT model-specific metadata fields"),
			pluginsdk.AssetSchemaOf(DBTSourceFields{}, "Source",
				"DBT source-specific metadata fields"),
			pluginsdk.AssetSchemaOf(DBTSeedFields{}, "Seed",
				"DBT seed-specific metadata fields"),
			pluginsdk.AssetSchemaOf(DBTTableFields{}, "Table",
				"What the project's tests, metrics, exposures and owners say of a warehouse table"),
			pluginsdk.AssetSchemaOf(DBTColumnFields{}, "Column",
				"DBT column-specific metadata fields"),
			pluginsdk.AssetSchemaOf(DBTConfigFields{}, "Config",
				"DBT config-specific metadata fields Fields with config_ prefix contain DBT model configuration"),
			pluginsdk.AssetSchemaOf(DBTStatsFields{}, "Stats",
				"DBT catalog statistics fields Fields with stat_ prefix contain statistics from database catalog"),
		},
	}
}

// Config for DBT plugin
type Config struct {
	pluginsdk.BaseConfig         `json:",inline"`
	*filesource.FileSourceConfig `json:",inline"`

	TargetZone string `json:"target_zone,omitempty" group:"Advanced" description:"Zone of the warehouse dbt builds into"`

	TargetPath string `json:"target_path" description:"Path to DBT target directory containing manifest.json, catalog.json, etc. (local path, s3://bucket/prefix or git::url)" validate:"required"`

	ProjectName string `json:"project_name" description:"DBT project name" validate:"required"`
	Environment string `json:"environment,omitempty" group:"Advanced" description:"Environment name (e.g., production, staging)" default:"production"`

	IncludeManifest    bool `json:"include_manifest" group:"Discovery" description:"Include manifest.json for model definitions" default:"true"`
	IncludeCatalog     bool `json:"include_catalog" group:"Discovery" description:"Include catalog.json for table/column descriptions" default:"true"`
	IncludeRunResults  bool `json:"include_run_results" group:"Discovery" description:"Include run_results.json for test results" default:"false"`
	IncludeSourcesJSON bool `json:"include_sources_json" group:"Discovery" description:"Include sources.json for source definitions" default:"false"`

	DiscoverModels  bool `json:"discover_models" group:"Discovery" description:"Discover DBT models" default:"true"`
	DiscoverSources bool `json:"discover_sources" group:"Discovery" description:"Discover DBT sources" default:"true"`
	IncludeFacts    bool `json:"include_facts" group:"Discovery" label:"Facts about tables" description:"Add what the project's tests, metrics, exposures and owners say of each table: its unique columns, what they join to, the values they accept, who uses the table and who owns it" default:"true"`
	DiscoverTests   bool `json:"discover_tests" group:"Discovery" description:"Discover DBT tests" default:"false"`
}

// Example configuration for the plugin
var _ = `
target_path: "/path/to/dbt/project/target"
project_name: "analytics"
environment: "production"
tags:
  - "dbt"
  - "analytics"
`

// DBT artifact structures
type DBTManifest struct {
	Metadata       ManifestMetadata                  `json:"metadata"`
	Nodes          map[string]ManifestNode           `json:"nodes"`
	Sources        map[string]ManifestNode           `json:"sources"`
	Macros         map[string]interface{}            `json:"macros"`
	ChildMap       map[string][]string               `json:"child_map"`
	ParentMap      map[string][]string               `json:"parent_map"`
	Exposures      map[string]json.RawMessage        `json:"exposures"`
	Metrics        map[string]json.RawMessage        `json:"metrics"`
	SemanticModels loose[map[string]json.RawMessage] `json:"semantic_models"`
	Groups         loose[map[string]json.RawMessage] `json:"groups"`
	Dependencies   map[string]interface{}            `json:"dependencies"`

	// Disabled holds what is switched off, by id, with a node for each version of it.
	Disabled loose[map[string]json.RawMessage] `json:"disabled"`
}

type ManifestMetadata struct {
	DBTVersion   string    `json:"dbt_version"`
	GeneratedAt  time.Time `json:"generated_at"`
	AdapterType  string    `json:"adapter_type"`
	ProjectName  string    `json:"project_name"`
	InvocationID string    `json:"invocation_id"`
}

type ManifestNode struct {
	UniqueID     string                 `json:"unique_id"`
	Name         string                 `json:"name"`
	ResourceType string                 `json:"resource_type"`
	PackageName  string                 `json:"package_name"`
	Path         string                 `json:"path"`
	OriginalPath string                 `json:"original_file_path"`
	Database     string                 `json:"database"`
	Schema       string                 `json:"schema"`
	Alias        string                 `json:"alias"`
	Identifier   string                 `json:"identifier"`
	Description  string                 `json:"description"`
	Columns      map[string]NodeColumn  `json:"columns"`
	Tags         []string               `json:"tags"`
	Meta         map[string]interface{} `json:"meta"`
	DependsOn    NodeDependency         `json:"depends_on"`
	Config       map[string]interface{} `json:"config"`
	CompiledSQL  string                 `json:"compiled_sql"`
	CompiledCode string                 `json:"compiled_code"`
	RawSQL       string                 `json:"raw_sql"`
	RawCode      string                 `json:"raw_code"`
	Materialized string                 `json:"materialized"`
	Group        loose[string]          `json:"group"`

	Constraints loose[[]constraint] `json:"constraints"`

	// SourceName and SourceMeta are what a source table's own source is called and says.
	SourceName loose[string]                 `json:"source_name"`
	SourceMeta loose[map[string]interface{}] `json:"source_meta"`

	// Version and LatestVersion are a number or text, on versioned models only.
	Version       interface{} `json:"version"`
	LatestVersion interface{} `json:"latest_version"`

	// TestMetadata is set on generic tests, AttachedNode on those of a model and ColumnName on those of a column.
	TestMetadata loose[*TestMetadata] `json:"test_metadata"`
	AttachedNode loose[string]        `json:"attached_node"`
	ColumnName   loose[string]        `json:"column_name"`
}

// constraint is what a model's contract says of a column, or of the columns it names.
type constraint struct {
	Type    string   `json:"type"`
	Columns []string `json:"columns"`

	To         loose[string]   `json:"to"`
	ToColumns  loose[[]string] `json:"to_columns"`
	Expression loose[string]   `json:"expression"`
}

// loose is a field that stays empty when it has a form nobody knows, so that reading more of the artifacts never fails a run.
type loose[T any] struct{ V T }

func (l *loose[T]) UnmarshalJSON(raw []byte) error {
	var v T
	if json.Unmarshal(raw, &v) == nil {
		l.V = v
	}
	return nil
}

// TestMetadata names a generic test and its arguments.
type TestMetadata struct {
	Name      string    `json:"name"`
	Namespace string    `json:"namespace"`
	Kwargs    arguments `json:"kwargs"`
}

// arguments are a test's arguments, with numbers as they are written.
type arguments map[string]interface{}

func (a *arguments) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode((*map[string]interface{})(a))
}

type NodeColumn struct {
	Quote       loose[bool]            `json:"quote"`
	Constraints loose[[]constraint]    `json:"constraints"`
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Meta        map[string]interface{} `json:"meta"`
	Tags        []string               `json:"tags"`
	DataType    string                 `json:"data_type"`
}

type NodeDependency struct {
	Nodes  []string `json:"nodes"`
	Macros []string `json:"macros"`
}

type DBTCatalog struct {
	Metadata ManifestMetadata         `json:"metadata"`
	Sources  map[string]CatalogNode   `json:"sources"`
	Nodes    map[string]CatalogNode   `json:"nodes"`
	Errors   []map[string]interface{} `json:"errors"`
}

type CatalogNode struct {
	Metadata     CatalogMetadata          `json:"metadata"`
	Columns      map[string]CatalogColumn `json:"columns"`
	Stats        map[string]CatalogStat   `json:"stats"`
	UniqueID     string                   `json:"unique_id"`
	ResourceType string                   `json:"resource_type"`
}

type CatalogMetadata struct {
	Type     string `json:"type"`
	Database string `json:"database"`
	Schema   string `json:"schema"`
	Name     string `json:"name"`
	Owner    string `json:"owner"`
	Comment  string `json:"comment"`
}

type CatalogColumn struct {
	Type    string `json:"type"`
	Comment string `json:"comment"`
	Index   int    `json:"index"`
	Name    string `json:"name"`
}

type CatalogStat struct {
	ID          string      `json:"id"`
	Label       string      `json:"label"`
	Value       interface{} `json:"value"`
	Description string      `json:"description"`
	Include     bool        `json:"include"`
}

// DbtSchemaColumn represents a column in the dbt schema format
type DbtSchemaColumn struct {
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
}

type DBTRunResults struct {
	Metadata      ManifestMetadata `json:"metadata"`
	Results       []RunResult      `json:"results"`
	ElapsedTime   float64          `json:"elapsed_time"`
	Args          interface{}      `json:"args"`
	GeneratedAt   time.Time        `json:"generated_at"`
	SuccessStatus string           `json:"success"`
}

type RunResult struct {
	UniqueID        string                 `json:"unique_id"`
	Status          string                 `json:"status"`
	ExecutionTime   float64                `json:"execution_time"`
	Message         string                 `json:"message"`
	Failures        int                    `json:"failures"`
	AdapterResponse map[string]interface{} `json:"adapter_response"`
	Thread          string                 `json:"thread_id"`
	Timing          loose[[]RunTiming]     `json:"timing"`
}

// RunTiming is when a step of a result ended.
type RunTiming struct {
	Name        string `json:"name"`
	CompletedAt string `json:"completed_at"`
}

type Source struct {
	config     *Config
	manifest   *DBTManifest
	catalog    *DBTCatalog
	runResults *DBTRunResults

	// testResults are the results in run_results.json by node, read for facts also when include_run_results is off, and testsAt is when the file was written.
	testResults map[string]RunResult
	testsAt     time.Time
	// testsUnknown is whether the file is there and can't be read, and testsPartial whether its run built no rows or a sample of them.
	testsUnknown, testsPartial bool

	metrics        map[string]metric
	semanticModels map[string]semanticModel
	disabled       map[string][]ManifestNode
	columnNames    map[string]map[string][]string
	// tables are the ids of the tables tablesNamed finds, by name.
	tables map[string][]string
}

// parseConfig unmarshals the config and applies the defaults its tags document, since nothing reads those tags at runtime; Validate and Discover both go through it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if config.Environment == "" {
		config.Environment = "production"
	}
	// Bools documented as true default to true only when their key is absent, since Go's zero value cannot tell unset from false.
	for key, field := range map[string]*bool{
		"include_manifest": &config.IncludeManifest,
		"include_catalog":  &config.IncludeCatalog,
		"discover_models":  &config.DiscoverModels,
		"discover_sources": &config.DiscoverSources,
		"include_facts":    &config.IncludeFacts,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	return config, nil
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(pluginConfig)
	if err != nil {
		return nil, err
	}
	s.config = config

	localPath, cleanup, err := filesource.ResolveFilePath(ctx, config.FileSourceConfig, config.TargetPath)
	if err != nil {
		return nil, fmt.Errorf("resolving file path: %w", err)
	}
	defer cleanup()

	origPath := s.config.TargetPath
	s.config.TargetPath = localPath
	defer func() { s.config.TargetPath = origPath }()

	if err := s.loadArtifacts(ctx); err != nil {
		return nil, fmt.Errorf("loading DBT artifacts: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	// Discover models
	if config.DiscoverModels && s.manifest != nil {
		modelAssets, modelLineages := s.discoverModels(ctx)
		assets = append(assets, modelAssets...)
		lineages = append(lineages, modelLineages...)
	}

	// Discover sources
	if config.DiscoverSources && s.manifest != nil {
		sourceAssets := s.discoverSources()
		assets = append(assets, sourceAssets...)
	}

	// Discover seeds
	if s.manifest != nil {
		seedAssets := s.discoverSeeds()
		assets = append(assets, seedAssets...)
	}

	assets = onePerTable(assets)
	if config.IncludeFacts && s.manifest != nil {
		facts := s.facts()
		for _, a := range assets {
			maps.Copy(a.Metadata, facts[*a.MRN])
		}
	}

	log.Info().
		Int("assets", len(assets)).
		Int("lineages", len(lineages)).
		Msg("DBT discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
	}, nil
}

func (s *Source) loadArtifacts(ctx context.Context) error {
	*s = Source{config: s.config}

	// Load manifest.json
	if s.config.IncludeManifest {
		manifestData, err := s.readArtifact(ctx, "manifest.json")
		if err != nil {
			return fmt.Errorf("reading manifest.json: %w", err)
		}

		var manifest DBTManifest
		if err := json.Unmarshal(manifestData, &manifest); err != nil {
			return fmt.Errorf("parsing manifest.json: %w", err)
		}
		s.manifest = &manifest
		log.Debug().Int("nodes", len(manifest.Nodes)).Msg("Loaded manifest.json")
	}

	// Load catalog.json
	if s.config.IncludeCatalog {
		catalogData, err := s.readArtifact(ctx, "catalog.json")
		if err != nil {
			log.Warn().Err(err).Msg("Failed to read catalog.json, continuing without it")
		} else {
			var catalog DBTCatalog
			if err := json.Unmarshal(catalogData, &catalog); err != nil {
				log.Warn().Err(err).Msg("Failed to parse catalog.json")
			} else {
				s.catalog = &catalog
				log.Debug().Int("nodes", len(catalog.Nodes)).Msg("Loaded catalog.json")
			}
		}
	}

	// Load run_results.json
	if s.config.IncludeRunResults || s.config.IncludeFacts {
		runResultsData, err := s.readArtifact(ctx, "run_results.json")
		if err != nil {
			s.testsUnknown = !errors.Is(err, os.ErrNotExist)
			if s.config.IncludeRunResults || s.testsUnknown {
				log.Warn().Err(err).Msg("Failed to read run_results.json, continuing without it")
			}
		} else {
			var runResults DBTRunResults
			if err := json.Unmarshal(runResultsData, &runResults); err != nil {
				s.testsUnknown = true
				log.Warn().Err(err).Msg("Failed to parse run_results.json")
			} else {
				if s.config.IncludeRunResults {
					s.runResults = &runResults
				}
				s.testsAt = runResults.Metadata.GeneratedAt
				args, _ := runResults.Args.(map[string]any)
				s.testsPartial = args["empty"] == true || args["sample"] != nil && args["sample"] != false
				s.testResults = make(map[string]RunResult, len(runResults.Results))
				for _, result := range runResults.Results {
					s.testResults[result.UniqueID] = result
				}
				log.Debug().Int("results", len(runResults.Results)).Msg("Loaded run_results.json")
			}
		}
	}

	return nil
}

func (s *Source) readArtifact(ctx context.Context, filename string) ([]byte, error) {
	path := filepath.Join(s.config.TargetPath, filename)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return withoutNUL(data), nil
}

var jsonEscape = regexp.MustCompile(`\\(?:u0000|.)`)

// withoutNUL takes the NUL character out of a JSON document's texts, as a catalog can't store a text with one.
func withoutNUL(document []byte) []byte {
	if !bytes.Contains(document, []byte(`\u0000`)) {
		return document
	}
	return jsonEscape.ReplaceAllFunc(document, func(escape []byte) []byte {
		if string(escape) == `\u0000` {
			return nil
		}
		return escape
	})
}

// getAdapter returns the appropriate adapter for the current manifest
func (s *Source) getAdapter() Adapter {
	if s.manifest == nil || s.manifest.Metadata.AdapterType == "" {
		return &GenericAdapter{}
	}
	return GetAdapter(strings.ToLower(s.manifest.Metadata.AdapterType))
}

func (s *Source) getProviderName() string {
	return s.getAdapter().Name()
}

func (s *Source) getMaterialization(node ManifestNode) string {
	if node.Materialized != "" {
		return node.Materialized
	}
	if node.Config != nil {
		if mat, ok := node.Config["materialized"].(string); ok {
			return mat
		}
	}
	return ""
}

func (s *Source) discoverModels(ctx context.Context) ([]pluginsdk.Asset, []pluginsdk.LineageEdge) {
	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	for _, nodeID := range slices.Sorted(maps.Keys(s.manifest.Nodes)) {
		node := s.manifest.Nodes[nodeID]
		if node.ResourceType == "snapshot" && namesItsTable(node) {
			snapshot := s.createMaterializedTableAsset(node, nodeID)
			assets = append(assets, snapshot)
			lineages = append(lineages, s.dependsOn(ctx, node, nodeID, *snapshot.MRN)...)
			continue
		}
		if node.ResourceType != "model" {
			continue
		}

		modelAsset := s.createModelAsset(node, nodeID)
		if modelAsset.MRN != nil {
			assets = append(assets, modelAsset)
		}

		materializedAsset := s.createMaterializedTableAsset(node, nodeID)
		if materializedAsset.MRN != nil {
			assets = append(assets, materializedAsset)
		}

		modelLineages := s.createModelLineage(ctx, node, nodeID)
		lineages = append(lineages, modelLineages...)
	}

	// Without its sources a run still catalogues the ones that name a table the project builds.
	if !s.config.DiscoverSources {
		catalogued := map[string]bool{}
		for _, a := range slices.Concat(assets, s.discoverSeeds()) {
			catalogued[*a.MRN] = true
		}
		lineages = slices.DeleteFunc(lineages, func(e pluginsdk.LineageEdge) bool {
			return e.Type == "DEPENDS_ON" && !catalogued[e.Source]
		})
	}

	return assets, lineages
}

func (s *Source) createModelAsset(node ManifestNode, nodeID string) pluginsdk.Asset {
	modelName := node.Name
	tableName := modelName
	if node.Alias != "" {
		tableName = node.Alias
	}

	fqn := fmt.Sprintf("%s.%s.%s", node.Database, node.Schema, tableName)

	materialization := s.getMaterialization(node)
	if materialization == "" {
		materialization = "table"
	}

	if materialization == "ephemeral" {
		return pluginsdk.Asset{}
	}

	metadata := make(map[string]interface{})
	metadata["dbt_unique_id"] = node.UniqueID
	metadata["dbt_package"] = node.PackageName
	metadata["dbt_path"] = node.Path
	metadata["dbt_original_path"] = node.OriginalPath
	metadata["dbt_materialized"] = materialization
	metadata["database"] = node.Database
	metadata["schema"] = node.Schema
	metadata["model_name"] = modelName
	metadata["table_name"] = tableName
	metadata["fully_qualified_name"] = fqn
	metadata["project_name"] = s.config.ProjectName
	metadata["environment"] = s.config.Environment

	if node.Alias != "" {
		metadata["alias"] = node.Alias
	}

	if s.manifest.Metadata.AdapterType != "" {
		metadata["adapter_type"] = s.manifest.Metadata.AdapterType
	}
	if s.manifest.Metadata.DBTVersion != "" {
		metadata["dbt_version"] = s.manifest.Metadata.DBTVersion
	}

	for k, v := range node.Meta {
		metadata[fmt.Sprintf("meta_%s", k)] = v
	}

	if s.runResults != nil {
		for _, result := range s.runResults.Results {
			if result.UniqueID == node.UniqueID {
				metadata["last_run_status"] = result.Status
				metadata["last_run_execution_time"] = result.ExecutionTime
				if result.Message != "" {
					metadata["last_run_message"] = result.Message
				}
				if result.Failures > 0 {
					metadata["last_run_failures"] = result.Failures
				}
				break
			}
		}
	}

	if s.catalog != nil {
		if catalogNode, exists := s.catalog.Nodes[nodeID]; exists {
			if catalogNode.Metadata.Owner != "" {
				metadata["owner"] = catalogNode.Metadata.Owner
			}
			if catalogNode.Metadata.Comment != "" {
				metadata["catalog_comment"] = catalogNode.Metadata.Comment
			}

			for statKey, stat := range catalogNode.Stats {
				if stat.Include {
					metadata[fmt.Sprintf("stat_%s", statKey)] = stat.Value
				}
			}
		}
	}

	allTags := append([]string{}, node.Tags...)
	allTags = append(allTags, s.config.Tags...)

	mrnValue := s.modelMRN(node.Database, node.Schema, tableName)
	var previousMRNs []string
	if old := mrn.New("Model", "DBT", fqn); old != mrnValue {
		previousMRNs = []string{old}
	}

	var description *string
	if node.Description != "" {
		description = &node.Description
	}

	var query *string
	var queryLanguage *string
	lang := "sql"

	switch {
	case node.CompiledCode != "":
		query = &node.CompiledCode
		queryLanguage = &lang
	case node.CompiledSQL != "":
		query = &node.CompiledSQL
		queryLanguage = &lang
	case node.RawCode != "":
		query = &node.RawCode
		queryLanguage = &lang
	case node.RawSQL != "":
		query = &node.RawSQL
		queryLanguage = &lang
	}

	if node.RawSQL != "" && node.RawSQL != node.CompiledSQL {
		metadata["raw_sql"] = node.RawSQL
	}

	cleanMetadata := s.cleanMetadata(metadata)

	return pluginsdk.Asset{
		Name:          &modelName,
		MRN:           &mrnValue,
		PreviousMRNs:  previousMRNs,
		Type:          "Model",
		Providers:     []string{"DBT"},
		Description:   description,
		Metadata:      cleanMetadata,
		Tags:          allTags,
		Query:         query,
		QueryLanguage: queryLanguage,
		Sources: []pluginsdk.AssetSource{{
			Name:       "DBT",
			LastSyncAt: time.Now(),
			Properties: cleanMetadata,
			Priority:   1,
		}},
	}
}

func (s *Source) createMaterializedTableAsset(node ManifestNode, nodeID string) pluginsdk.Asset {
	tableName := node.Name
	if node.Alias != "" {
		tableName = node.Alias
	}

	tableFQN := fmt.Sprintf("%s.%s.%s", node.Database, node.Schema, tableName)

	materialization := s.getMaterialization(node)
	if materialization == "" {
		materialization = s.getAdapter().DefaultMaterialization()
	}

	if materialization == "ephemeral" {
		return pluginsdk.Asset{}
	}

	adapter := s.getAdapter()
	builtType := adapter.AssetTypeForMaterialization(materialization)
	if builtType == "Ephemeral" {
		return pluginsdk.Asset{}
	}
	assetType := s.relationType(node)

	provider := adapter.Name()

	metadata := make(map[string]interface{})
	if node.ResourceType == "snapshot" {
		metadata["dbt_unique_id"] = node.UniqueID
		metadata["dbt_package"] = node.PackageName
		metadata["project_name"] = s.config.ProjectName
		metadata["environment"] = s.config.Environment
		metadata["resource_type"] = "snapshot"
		for k, v := range node.Meta {
			metadata[fmt.Sprintf("meta_%s", k)] = v
		}
	} else {
		metadata["dbt_model"] = node.Name
	}
	metadata["database"] = node.Database
	metadata["schema"] = node.Schema
	metadata["table_name"] = tableName
	metadata["fully_qualified_name"] = tableFQN
	metadata["materialized_by"] = "dbt"

	if s.catalog != nil {
		if catalogNode, exists := s.catalog.Nodes[nodeID]; exists {
			if catalogNode.Metadata.Owner != "" {
				metadata["owner"] = catalogNode.Metadata.Owner
			}
			if catalogNode.Metadata.Comment != "" {
				metadata["catalog_comment"] = catalogNode.Metadata.Comment
			}

			for statKey, stat := range catalogNode.Stats {
				if stat.Include {
					metadata[fmt.Sprintf("stat_%s", statKey)] = stat.Value
				}
			}
		}
	}

	columnMap := make(map[string]*DbtSchemaColumn)
	if len(node.Columns) > 0 {
		for _, col := range node.Columns {
			columnMap[col.Name] = &DbtSchemaColumn{
				Name:        col.Name,
				Type:        col.DataType,
				Description: col.Description,
			}
		}
	}

	if s.catalog != nil {
		if catalogNode, exists := s.catalog.Nodes[nodeID]; exists {
			for _, catalogCol := range catalogNode.Columns {
				if existing, ok := columnMap[catalogCol.Name]; ok {
					if catalogCol.Type != "" {
						existing.Type = catalogCol.Type
					}
					if existing.Description == "" && catalogCol.Comment != "" {
						existing.Description = catalogCol.Comment
					}
				} else {
					columnMap[catalogCol.Name] = &DbtSchemaColumn{
						Name:        catalogCol.Name,
						Type:        catalogCol.Type,
						Description: catalogCol.Comment,
					}
				}
			}
		}
	}

	schema := make(map[string]string)
	if len(columnMap) > 0 {
		columns := make([]DbtSchemaColumn, 0, len(columnMap))
		for _, col := range columnMap {
			columns = append(columns, *col)
		}
		var catalogCols map[string]CatalogColumn
		if s.catalog != nil {
			catalogCols = s.catalog.Nodes[nodeID].Columns
		}
		sortColumns(columns, catalogCols)
		if columnsJSON, err := json.Marshal(columns); err == nil {
			schema["dbt"] = string(columnsJSON)
		}
	}

	allTags := append([]string{}, node.Tags...)
	allTags = append(allTags, s.config.Tags...)
	if node.ResourceType == "snapshot" {
		allTags = append(allTags, "dbt-snapshot")
	}

	mrnValue := s.warehouseMRN(adapter, assetType, node.Database, node.Schema, tableName)
	var previous []string
	// No earlier release filed snapshots.
	if node.ResourceType != "snapshot" {
		previous = previousWarehouseMRNs(assetType, provider, tableFQN, mrnValue)
		if builtType != assetType {
			previous = append(previous, s.warehouseMRN(adapter, builtType, node.Database, node.Schema, tableName))
		}
	}

	var description *string
	if node.Description != "" {
		description = &node.Description
	}

	cleanMetadata := s.cleanMetadata(metadata)

	return pluginsdk.Asset{
		Name:         &tableName,
		MRN:          &mrnValue,
		PreviousMRNs: previous,
		Type:         assetType,
		Providers:    []string{provider},
		Description:  description,
		Metadata:     cleanMetadata,
		Tags:         allTags,
		Schema:       schema,
		Sources: []pluginsdk.AssetSource{{
			Name:       "DBT",
			LastSyncAt: time.Now(),
			Properties: cleanMetadata,
			Priority:   1,
		}},
	}
}

func (s *Source) cleanMetadata(metadata map[string]interface{}) map[string]interface{} {
	cleaned := make(map[string]interface{})
	for k, v := range metadata {
		if v == nil {
			continue
		}
		if str, ok := v.(string); ok && str == "" {
			continue
		}
		if slice, ok := v.([]interface{}); ok && len(slice) == 0 {
			continue
		}
		if m, ok := v.(map[string]interface{}); ok && len(m) == 0 {
			continue
		}
		cleaned[k] = v
	}
	return cleaned
}

func (s *Source) createModelLineage(ctx context.Context, node ManifestNode, nodeID string) []pluginsdk.LineageEdge {
	var lineages []pluginsdk.LineageEdge

	adapter := s.getAdapter()
	materialization := s.getMaterialization(node)
	if materialization == "" {
		materialization = adapter.DefaultMaterialization()
	}

	if materialization == "ephemeral" {
		return lineages
	}

	tableName := node.Name
	if node.Alias != "" {
		tableName = node.Alias
	}
	modelMRN := s.modelMRN(node.Database, node.Schema, tableName)

	if adapter.AssetTypeForMaterialization(materialization) == "Ephemeral" {
		return lineages
	}
	outputType := s.relationType(node)
	outputMRN := s.warehouseMRN(adapter, outputType, node.Database, node.Schema, tableName)

	lineages = append(lineages, s.dependsOn(ctx, node, nodeID, modelMRN)...)

	lineages = append(lineages, pluginsdk.LineageEdge{
		Source: modelMRN,
		Target: outputMRN,
		Type:   "CREATES",
	})

	return lineages
}

// dependsOn are the edges to a model or snapshot from the tables it reads, with their columns where the SQL tells them.
func (s *Source) dependsOn(ctx context.Context, node ManifestNode, nodeID, target string) []pluginsdk.LineageEdge {
	var edges []pluginsdk.LineageEdge
	upstream := map[string]string{}
	linked := map[string]bool{target: true}
	for _, dep := range s.tablesRead(nodeID, node) {
		mrnValue := s.warehouseMRN(s.getAdapter(), s.relationType(dep), dep.Database, dep.Schema, relationTable(dep))
		upstream[dep.UniqueID] = mrnValue
		// Two sources may name one table.
		if linked[mrnValue] {
			continue
		}
		linked[mrnValue] = true
		edges = append(edges, pluginsdk.LineageEdge{Source: mrnValue, Target: target, Type: "DEPENDS_ON"})
	}
	s.attachColumnLineage(ctx, node, upstream, edges)
	return edges
}

// tablesRead are the nodes whose tables a model or snapshot reads. An ephemeral model has no table and is written into the SQL of what reads it, so what it reads itself stands in its place.
func (s *Source) tablesRead(id string, node ManifestNode) []ManifestNode {
	seen := map[string]bool{id: true}
	var out []ManifestNode
	var read func(ManifestNode)
	read = func(node ManifestNode) {
		for _, depID := range node.DependsOn.Nodes {
			if seen[depID] {
				continue
			}
			seen[depID] = true
			dep, ok := s.manifest.Nodes[depID]
			if !ok {
				if dep, ok = s.manifest.Sources[depID]; !ok {
					continue
				}
				dep.ResourceType = "source"
			}
			dep.UniqueID = depID
			switch {
			case dep.ResourceType == "model" && s.getMaterialization(dep) == "ephemeral":
				read(dep)
			case dep.ResourceType == "snapshot" && !namesItsTable(dep):
			case slices.Contains([]string{"model", "seed", "snapshot", "source"}, dep.ResourceType):
				out = append(out, dep)
			}
		}
	}
	read(node)
	return out
}

// namesItsTable reports whether the manifest says where a snapshot is built.
func namesItsTable(node ManifestNode) bool {
	return node.Schema != "" && relationTable(node) != ""
}

func (s *Source) discoverSources() []pluginsdk.Asset {
	var assets []pluginsdk.Asset

	for _, nodeID := range slices.Sorted(maps.Keys(s.manifest.Sources)) {
		asset := s.createSourceAsset(s.manifest.Sources[nodeID])
		assets = append(assets, asset)
	}

	return assets
}

func (s *Source) createSourceAsset(node ManifestNode) pluginsdk.Asset {
	node.ResourceType = "source"
	tableName := relationTable(node)
	assetType := s.relationType(node)

	tableFQN := fmt.Sprintf("%s.%s.%s", node.Database, node.Schema, tableName)
	provider := s.getProviderName()

	metadata := make(map[string]interface{})
	metadata["dbt_unique_id"] = node.UniqueID
	metadata["dbt_package"] = node.PackageName
	metadata["database"] = node.Database
	metadata["schema"] = node.Schema
	metadata["table_name"] = tableName
	metadata["fully_qualified_name"] = tableFQN
	metadata["project_name"] = s.config.ProjectName
	metadata["environment"] = s.config.Environment
	metadata["resource_type"] = "source"

	for k, v := range node.Meta {
		metadata[fmt.Sprintf("meta_%s", k)] = v
	}

	schema := make(map[string]string)
	if len(node.Columns) > 0 {
		columns := make([]DbtSchemaColumn, 0, len(node.Columns))
		for _, col := range node.Columns {
			columns = append(columns, DbtSchemaColumn{
				Name:        col.Name,
				Type:        col.DataType,
				Description: col.Description,
			})
		}
		var catalogCols map[string]CatalogColumn
		if s.catalog != nil {
			catalogCols = s.catalog.Sources[node.UniqueID].Columns
		}
		sortColumns(columns, catalogCols)
		if columnsJSON, err := json.Marshal(columns); err == nil {
			schema["dbt"] = string(columnsJSON)
		}
	}

	allTags := append([]string{}, node.Tags...)
	allTags = append(allTags, s.config.Tags...)
	allTags = append(allTags, "dbt-source")

	mrnValue := s.warehouseMRN(s.getAdapter(), assetType, node.Database, node.Schema, tableName)
	previous := previousWarehouseMRNs("Table", provider, tableFQN, mrnValue)
	if assetType != "Table" {
		previous = append(previous, s.warehouseMRN(s.getAdapter(), "Table", node.Database, node.Schema, tableName))
	}
	var description *string
	if node.Description != "" {
		description = &node.Description
	}

	cleanMetadata := s.cleanMetadata(metadata)

	return pluginsdk.Asset{
		Name:         &tableName,
		MRN:          &mrnValue,
		PreviousMRNs: previous,
		Type:         assetType,
		Providers:    []string{provider},
		Description:  description,
		Metadata:     cleanMetadata,
		Tags:         allTags,
		Schema:       schema,
		Sources: []pluginsdk.AssetSource{{
			Name:       "DBT",
			LastSyncAt: time.Now(),
			Properties: cleanMetadata,
			Priority:   1,
		}},
	}
}

func (s *Source) discoverSeeds() []pluginsdk.Asset {
	var assets []pluginsdk.Asset

	for _, nodeID := range slices.Sorted(maps.Keys(s.manifest.Nodes)) {
		node := s.manifest.Nodes[nodeID]
		if node.ResourceType != "seed" {
			continue
		}

		asset := s.createSeedAsset(node, nodeID)
		assets = append(assets, asset)
	}

	return assets
}

func (s *Source) createSeedAsset(node ManifestNode, nodeID string) pluginsdk.Asset {
	seedName := node.Name
	if node.Alias != "" {
		seedName = node.Alias
	}

	tableFQN := fmt.Sprintf("%s.%s.%s", node.Database, node.Schema, seedName)
	provider := s.getProviderName()

	metadata := make(map[string]interface{})
	metadata["dbt_unique_id"] = node.UniqueID
	metadata["dbt_package"] = node.PackageName
	metadata["database"] = node.Database
	metadata["schema"] = node.Schema
	metadata["table_name"] = seedName
	metadata["fully_qualified_name"] = tableFQN
	metadata["project_name"] = s.config.ProjectName
	metadata["environment"] = s.config.Environment
	metadata["resource_type"] = "seed"

	if node.Path != "" {
		metadata["seed_file_path"] = node.Path
	}

	for k, v := range node.Meta {
		metadata[fmt.Sprintf("meta_%s", k)] = v
	}

	schema := make(map[string]string)
	if len(node.Columns) > 0 {
		columns := make([]DbtSchemaColumn, 0, len(node.Columns))
		for _, col := range node.Columns {
			columns = append(columns, DbtSchemaColumn{
				Name:        col.Name,
				Type:        col.DataType,
				Description: col.Description,
			})
		}
		var catalogCols map[string]CatalogColumn
		if s.catalog != nil {
			catalogCols = s.catalog.Nodes[nodeID].Columns
		}
		sortColumns(columns, catalogCols)
		if columnsJSON, err := json.Marshal(columns); err == nil {
			schema["dbt"] = string(columnsJSON)
		}
	}

	allTags := append([]string{}, node.Tags...)
	allTags = append(allTags, s.config.Tags...)
	allTags = append(allTags, "dbt-seed")

	mrnValue := s.warehouseMRN(s.getAdapter(), "Table", node.Database, node.Schema, seedName)
	var description *string
	if node.Description != "" {
		description = &node.Description
	}

	cleanMetadata := s.cleanMetadata(metadata)

	return pluginsdk.Asset{
		Name:         &seedName,
		MRN:          &mrnValue,
		PreviousMRNs: previousWarehouseMRNs("Table", provider, tableFQN, mrnValue),
		Type:         "Table",
		Providers:    []string{provider},
		Description:  description,
		Metadata:     cleanMetadata,
		Tags:         allTags,
		Schema:       schema,
		Sources: []pluginsdk.AssetSource{{
			Name:       "DBT",
			LastSyncAt: time.Now(),
			Properties: cleanMetadata,
			Priority:   1,
		}},
	}
}

// relationTable is what a node's table is called in the warehouse: a source's identifier, else its alias, else its name.
func relationTable(node ManifestNode) string {
	return cmp.Or(node.Identifier, node.Alias, node.Name)
}

// relationType is the asset type the warehouse's own plugin gives a node's table, so that both speak of one asset. A source is a table unless catalog.json says otherwise.
func (s *Source) relationType(node ManifestNode) string {
	adapter := s.getAdapter()
	built := "Table"
	switch node.ResourceType {
	case "source":
		inCatalog, _ := s.catalogNode(node.UniqueID)
		switch kind := strings.ToLower(strings.ReplaceAll(inCatalog.Metadata.Type, "_", " ")); {
		case strings.Contains(kind, "materialized view"):
			built = "Materialized View"
		case strings.Contains(kind, "view"):
			built = "View"
		case kind == "external" && adapter.Name() == "BigQuery":
			built = "ExternalTable"
		}
	case "seed", "snapshot":
	default:
		built = adapter.AssetTypeForMaterialization(cmp.Or(s.getMaterialization(node), adapter.DefaultMaterialization()))
	}
	switch {
	case built == "Ephemeral":
		return "Table"
	case built == "Dynamic Table" && adapter.Name() == "Snowflake", built == "Materialized View" && adapter.Name() == "BigQuery":
		return "Table"
	case built == "Materialized View" && slices.Contains(viewsForMaterialized, adapter.Name()):
		return "View"
	}
	return built
}

// catalogNode is what catalog.json has for a node, a source included.
func (s *Source) catalogNode(id string) (CatalogNode, bool) {
	if s.catalog == nil {
		return CatalogNode{}, false
	}
	if n, ok := s.catalog.Nodes[id]; ok {
		return n, true
	}
	n, ok := s.catalog.Sources[id]
	return n, ok
}

// viewsForMaterialized are the warehouses whose plugins file a materialised view as a view.
var viewsForMaterialized = []string{"PostgreSQL", "Redshift", "Snowflake", "ClickHouse", "Oracle"}

// onePerTable keeps the first asset of each MRN. Two sources may name one table, and a source may name what a model builds, while a run takes one asset for each MRN.
func onePerTable(assets []pluginsdk.Asset) []pluginsdk.Asset {
	first := map[string]int{}
	var out []pluginsdk.Asset
	for _, a := range assets {
		i, seen := first[*a.MRN]
		if !seen {
			first[*a.MRN] = len(out)
			out = append(out, a)
			continue
		}
		if out[i].Description == nil {
			out[i].Description = a.Description
		}
		if len(out[i].Schema) == 0 {
			out[i].Schema = a.Schema
		}
	}
	return out
}

// sortColumns puts columns in the warehouse's ordinal order from the catalog where it knows them, then the rest by name, so the list is the same on every run rather than following Go's random map order.
func sortColumns(columns []DbtSchemaColumn, catalogCols map[string]CatalogColumn) {
	sort.SliceStable(columns, func(i, j int) bool {
		ci, iok := catalogCols[columns[i].Name]
		cj, jok := catalogCols[columns[j].Name]
		switch {
		case iok && jok && ci.Index != cj.Index:
			return ci.Index < cj.Index
		case iok != jok:
			return iok
		}
		return columns[i].Name < columns[j].Name
	})
}

// modelMRN is the MRN of a dbt model, named by the database and schema it is built into and its own name.
func (s *Source) modelMRN(database, schema, name string) string {
	return s.config.AssetMRN("Model", "DBT", nonEmptyLevels(database, schema, name)...)
}

// warehouseMRN is the MRN the warehouse's own plugin gives a table dbt builds or reads. The warehouse is not a dbt system, so the zone is target_zone and not the plugin's own zone.
func (s *Source) warehouseMRN(adapter Adapter, assetType, database, schema, table string) string {
	return mrn.Asset(assetType, adapter.Name(), warehousePath(adapter, database, schema, table)...).WithZone(s.config.TargetZone).String()
}

// warehousePath is the path the warehouse's plugin names a table by: database, schema and table for most, and without the database for engines where dbt's schema is the database.
func warehousePath(adapter Adapter, database, schema, table string) []string {
	switch adapter.Name() {
	case "MySQL", "ClickHouse", "SingleStore", "Spark", "Glue":
		return nonEmptyLevels(schema, table)
	default:
		return nonEmptyLevels(database, schema, table)
	}
}

func nonEmptyLevels(levels ...string) []string {
	kept := make([]string, 0, len(levels))
	for _, l := range levels {
		if l != "" {
			kept = append(kept, l)
		}
	}
	return kept
}

// legacyProviders are the provider strings earlier releases used where they differed from the ones the warehouse plugins use.
var legacyProviders = map[string]string{
	"PostgreSQL": "Postgres",
	"SQL Server": "SQLServer",
	"Glue":       "AWS Glue",
}

// previousWarehouseMRNs lists the MRN earlier releases gave a warehouse table, built from the single dotted name and the old provider string, when it differs from the current one.
func previousWarehouseMRNs(assetType, provider, fqn, current string) []string {
	if legacy, ok := legacyProviders[provider]; ok {
		provider = legacy
	}
	if old := mrn.New(assetType, provider, fqn); old != current {
		return []string{old}
	}
	return nil
}
