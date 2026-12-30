package dbtcloud

// This file is copied from plugins/dbt/dbt/source.go, which turns a dbt project's manifest.json, catalog.json and run_results.json into assets and lineage. Plugin modules cannot import each other, so the code is copied and must be kept in step with that file: parity_test.go runs both plugins over the same artifacts and fails on any difference in assets, MRNs or lineage. Left out on purpose is what plugins/dbt adds to tables from tests, metrics, exposures and owners (facts.go and metrics.go, include_facts).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// DBT artifact structures
type DBTManifest struct {
	Metadata     ManifestMetadata        `json:"metadata"`
	Nodes        map[string]ManifestNode `json:"nodes"`
	Sources      map[string]ManifestNode `json:"sources"`
	Macros       map[string]interface{}  `json:"macros"`
	ChildMap     map[string][]string     `json:"child_map"`
	ParentMap    map[string][]string     `json:"parent_map"`
	Exposures    map[string]interface{}  `json:"exposures"`
	Metrics      map[string]interface{}  `json:"metrics"`
	Dependencies map[string]interface{}  `json:"dependencies"`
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
}

type NodeColumn struct {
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
}

// artifactConfig holds the settings plugins/dbt reads while it turns artifacts into assets, under the same field names, so the copied code reads as it does there: ProjectName and Environment come from the dbt Cloud project and environment the artifacts were read from.
type artifactConfig struct {
	pluginsdk.BaseConfig

	TargetZone      string
	ProjectName     string
	Environment     string
	DiscoverModels  bool
	DiscoverSources bool
}

// artifactSource is plugins/dbt's Source with its file reading taken out: the artifacts of one dbt Cloud environment, already fetched and parsed.
type artifactSource struct {
	config     *artifactConfig
	manifest   *DBTManifest
	catalog    *DBTCatalog
	runResults *DBTRunResults
}

// parseArtifacts decodes the artifacts as plugins/dbt's loadArtifacts does. catalog and runResults may be nil when they were not fetched.
func parseArtifacts(manifestData, catalogData, runResultsData []byte) (*DBTManifest, *DBTCatalog, *DBTRunResults, error) {
	var manifest DBTManifest
	if err := json.Unmarshal(withoutNUL(manifestData), &manifest); err != nil {
		return nil, nil, nil, fmt.Errorf("parsing manifest.json: %w", err)
	}
	var catalog *DBTCatalog
	if catalogData != nil {
		catalog = &DBTCatalog{}
		if err := json.Unmarshal(withoutNUL(catalogData), catalog); err != nil {
			return nil, nil, nil, fmt.Errorf("parsing catalog.json: %w", err)
		}
	}
	var runResults *DBTRunResults
	if runResultsData != nil {
		runResults = &DBTRunResults{}
		if err := json.Unmarshal(withoutNUL(runResultsData), runResults); err != nil {
			return nil, nil, nil, fmt.Errorf("parsing run_results.json: %w", err)
		}
	}
	return &manifest, catalog, runResults, nil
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

// discover is the part of plugins/dbt's Discover that follows loading the artifacts: models, sources and seeds with their lineage.
func (s *artifactSource) discover(ctx context.Context) ([]pluginsdk.Asset, []pluginsdk.LineageEdge) {
	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	if s.config.DiscoverModels && s.manifest != nil {
		modelAssets, modelLineages := s.discoverModels(ctx)
		assets = append(assets, modelAssets...)
		lineages = append(lineages, modelLineages...)
	}

	if s.config.DiscoverSources && s.manifest != nil {
		assets = append(assets, s.discoverSources()...)
	}

	if s.manifest != nil {
		assets = append(assets, s.discoverSeeds()...)
	}

	assets = onePerTable(assets)

	log.Debug().Int("assets", len(assets)).Int("lineages", len(lineages)).Msg("dbt artifacts turned into assets")
	return assets, lineages
}

// getAdapter returns the appropriate adapter for the current manifest
func (s *artifactSource) getAdapter() Adapter {
	if s.manifest == nil || s.manifest.Metadata.AdapterType == "" {
		return &GenericAdapter{}
	}
	return GetAdapter(strings.ToLower(s.manifest.Metadata.AdapterType))
}

func (s *artifactSource) getProviderName() string {
	return s.getAdapter().Name()
}

func (s *artifactSource) getMaterialization(node ManifestNode) string {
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

func (s *artifactSource) discoverModels(ctx context.Context) ([]pluginsdk.Asset, []pluginsdk.LineageEdge) {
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

func (s *artifactSource) createModelAsset(node ManifestNode, nodeID string) pluginsdk.Asset {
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

func (s *artifactSource) createMaterializedTableAsset(node ManifestNode, nodeID string) pluginsdk.Asset {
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

func (s *artifactSource) cleanMetadata(metadata map[string]interface{}) map[string]interface{} {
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

func (s *artifactSource) createModelLineage(ctx context.Context, node ManifestNode, nodeID string) []pluginsdk.LineageEdge {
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
func (s *artifactSource) dependsOn(ctx context.Context, node ManifestNode, nodeID, target string) []pluginsdk.LineageEdge {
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
func (s *artifactSource) tablesRead(id string, node ManifestNode) []ManifestNode {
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

func (s *artifactSource) discoverSources() []pluginsdk.Asset {
	var assets []pluginsdk.Asset

	for _, nodeID := range slices.Sorted(maps.Keys(s.manifest.Sources)) {
		asset := s.createSourceAsset(s.manifest.Sources[nodeID])
		assets = append(assets, asset)
	}

	return assets
}

func (s *artifactSource) createSourceAsset(node ManifestNode) pluginsdk.Asset {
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

func (s *artifactSource) discoverSeeds() []pluginsdk.Asset {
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

func (s *artifactSource) createSeedAsset(node ManifestNode, nodeID string) pluginsdk.Asset {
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
func (s *artifactSource) relationType(node ManifestNode) string {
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
func (s *artifactSource) catalogNode(id string) (CatalogNode, bool) {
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
func (s *artifactSource) modelMRN(database, schema, name string) string {
	return s.config.AssetMRN("Model", "DBT", nonEmptyLevels(database, schema, name)...)
}

// warehouseMRN is the MRN the warehouse's own plugin gives a table dbt builds or reads. The warehouse is not a dbt system, so the zone is target_zone and not the plugin's own zone.
func (s *artifactSource) warehouseMRN(adapter Adapter, assetType, database, schema, table string) string {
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
