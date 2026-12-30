package databricks

import (
	"sort"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// discovery accumulates the result of one Discover call.
type discovery struct {
	config *Config
	client *client

	assets     []pluginsdk.Asset
	lineage    []pluginsdk.LineageEdge
	statistics []pluginsdk.Statistic
	runHistory []pluginsdk.AssetRunHistory

	// tableMRNs maps a lower-cased three-part name to the MRN this run gave the table or view.
	tableMRNs map[string]string
	tables    []tableInfo
	// ownTables is the set of tableMRNs' values, built when the system table lineage first needs it.
	ownTables map[string]bool
	// jobMRNs, pipelineMRNs and dashboardMRNs map the workspace's ids to the MRNs this run gave them, so lineage can name them.
	jobMRNs       map[int64]string
	pipelineMRNs  map[string]string
	dashboardMRNs map[string]string
	// jobPipelines lists the pipelines each job's tasks run.
	jobPipelines map[int64][]string
	// edges indexes lineage by source, target and type, so an edge found twice is sent once and column lineage can be added to it later.
	edges map[string]int
}

func newDiscovery(config *Config, client *client) *discovery {
	return &discovery{
		config:        config,
		client:        client,
		tableMRNs:     map[string]string{},
		jobMRNs:       map[int64]string{},
		pipelineMRNs:  map[string]string{},
		dashboardMRNs: map[string]string{},
		jobPipelines:  map[int64][]string{},
		edges:         map[string]int{},
	}
}

func (d *discovery) addAsset(a pluginsdk.Asset) {
	d.assets = append(d.assets, a)
}

func edgeKey(source, target, edgeType string) string {
	return source + "|" + target + "|" + edgeType
}

// addEdge records an edge once, however many times it is found, and returns its index.
func (d *discovery) addEdge(source, target, edgeType string) int {
	if source == "" || target == "" || source == target {
		return -1
	}
	key := edgeKey(source, target, edgeType)
	if i, seen := d.edges[key]; seen {
		return i
	}
	d.lineage = append(d.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
	d.edges[key] = len(d.lineage) - 1
	return len(d.lineage) - 1
}

// edgeIndex returns the index of an edge already recorded, or -1.
func (d *discovery) edgeIndex(source, target, edgeType string) int {
	if i, ok := d.edges[edgeKey(source, target, edgeType)]; ok {
		return i
	}
	return -1
}

// ucMRN is the single place a Unity Catalog MRN is built. It is the Unity Catalog plugin's form, BaseConfig.AssetMRN(type, "Unity Catalog", catalog, schema, name), so the same table from either plugin is one asset.
func (d *discovery) ucMRN(assetType string, path ...string) string {
	return d.config.AssetMRN(assetType, ucProvider, path...)
}

// workspaceMRN is the single place the MRN of a job, pipeline, warehouse or dashboard is built. Their names are not unique in a workspace, so the path is the object's id.
func (d *discovery) workspaceMRN(assetType, id string) string {
	return d.config.AssetMRN(assetType, provider, id)
}

// column is the per-column shape stored in an asset's schema: the SDK's fields plus the two Unity Catalog adds.
type column struct {
	pluginsdk.Column
	TypeName       string `json:"type_name,omitempty"`
	PartitionIndex *int   `json:"partition_index,omitempty"`
}

func (d *discovery) catalogAsset(catalog catalogInfo, schemaCount, tableCount int) pluginsdk.Asset {
	metadata := map[string]any{
		"catalog_name": catalog.Name,
		"schema_count": schemaCount,
		"table_count":  tableCount,
	}
	setString(metadata, "comment", catalog.Comment)
	setString(metadata, "owner", catalog.Owner)
	setString(metadata, "catalog_id", catalog.ID)
	setString(metadata, "catalog_type", catalog.CatalogType)
	setProperties(metadata, catalog.Properties)
	setMillis(metadata, "created_at", catalog.CreatedAt)
	setMillis(metadata, "updated_at", catalog.UpdatedAt)
	return d.newAsset("Catalog", ucProvider, d.ucMRN("Catalog", catalog.Name), catalog.Name, catalog.Comment, metadata)
}

// tableAssetType maps a table type to the asset type the Unity Catalog plugin gives it.
func tableAssetType(tableType string) string {
	switch tableType {
	case "VIEW", "MATERIALIZED_VIEW", "METRIC_VIEW":
		return "View"
	}
	return "Table"
}

func (d *discovery) tableAsset(table tableInfo) pluginsdk.Asset {
	name := fullName(table.CatalogName, table.SchemaName, table.Name)
	assetType := tableAssetType(table.TableType)

	metadata := map[string]any{
		"catalog":    table.CatalogName,
		"schema":     table.SchemaName,
		"table_name": table.Name,
	}
	setString(metadata, "table_type", table.TableType)
	setString(metadata, "data_source_format", table.DataSourceFormat)
	setString(metadata, "storage_location", addressName(table.StorageLocation))
	setString(metadata, "owner", table.Owner)
	setString(metadata, "comment", table.Comment)
	setString(metadata, "table_id", table.TableID)
	setProperties(metadata, table.Properties)
	setMillis(metadata, "created_at", table.CreatedAt)
	setMillis(metadata, "updated_at", table.UpdatedAt)
	if partitions := partitionColumns(table.Columns); len(partitions) > 0 {
		metadata["partition_columns"] = partitions
	}
	primaryKey, foreignKeys := constraints(table.TableConstraints)
	if len(primaryKey) > 0 {
		metadata["primary_key"] = primaryKey
	}
	if len(foreignKeys) > 0 {
		metadata["foreign_keys"] = foreignKeys
	}

	asset := d.newAsset(assetType, ucProvider, d.ucMRN(assetType, table.CatalogName, table.SchemaName, table.Name), table.Name, table.Comment, metadata)
	if assetType == "View" && table.ViewDefinition != "" {
		query := table.ViewDefinition
		language := "SQL"
		asset.Query = &query
		asset.QueryLanguage = &language
	}
	if d.config.IncludeColumns && len(table.Columns) > 0 {
		if err := pluginsdk.SetColumns(&asset, buildColumns(table.Columns, primaryKey)); err != nil {
			log.Warn().Err(err).Str("table", name).Msg("Failed to set columns")
		}
	}
	return asset
}

func (d *discovery) volumeAsset(volume volumeInfo) pluginsdk.Asset {
	metadata := map[string]any{
		"catalog":     volume.CatalogName,
		"schema":      volume.SchemaName,
		"volume_name": volume.Name,
	}
	setString(metadata, "volume_type", volume.VolumeType)
	setString(metadata, "storage_location", addressName(volume.StorageLocation))
	setString(metadata, "comment", volume.Comment)
	setString(metadata, "owner", volume.Owner)
	setString(metadata, "volume_id", volume.VolumeID)
	setMillis(metadata, "created_at", volume.CreatedAt)
	setMillis(metadata, "updated_at", volume.UpdatedAt)
	return d.newAsset("Volume", ucProvider, d.ucMRN("Volume", volume.CatalogName, volume.SchemaName, volume.Name), volume.Name, volume.Comment, metadata)
}

func (d *discovery) functionAsset(function functionInfo) pluginsdk.Asset {
	metadata := map[string]any{
		"catalog":       function.CatalogName,
		"schema":        function.SchemaName,
		"function_name": function.Name,
	}
	if params := parameterList(function.InputParams.Parameters); len(params) > 0 {
		metadata["parameters"] = params
	}
	returnType := function.FullDataType
	if returnType == "" {
		returnType = function.DataType
	}
	setString(metadata, "return_type", returnType)
	setString(metadata, "routine_body", function.RoutineBody)
	setString(metadata, "language", functionLanguage(function))
	metadata["is_deterministic"] = function.IsDeterministic
	setString(metadata, "sql_data_access", function.SQLDataAccess)
	setString(metadata, "comment", function.Comment)
	setString(metadata, "owner", function.Owner)
	setString(metadata, "function_id", function.FunctionID)
	setMillis(metadata, "created_at", function.CreatedAt)
	setMillis(metadata, "updated_at", function.UpdatedAt)

	asset := d.newAsset("Function", ucProvider, d.ucMRN("Function", function.CatalogName, function.SchemaName, function.Name), function.Name, function.Comment, metadata)
	if function.RoutineDefinition != "" {
		query := function.RoutineDefinition
		language := functionLanguage(function)
		asset.Query = &query
		asset.QueryLanguage = &language
	}
	return asset
}

func (d *discovery) modelAsset(model registeredModelInfo, versions []modelVersionInfo) pluginsdk.Asset {
	metadata := map[string]any{
		"catalog":       model.CatalogName,
		"schema":        model.SchemaName,
		"model_name":    model.Name,
		"version_count": len(versions),
	}
	setString(metadata, "comment", model.Comment)
	setString(metadata, "owner", model.Owner)
	setString(metadata, "storage_location", addressName(model.StorageLocation))
	setString(metadata, "model_id", model.ID)
	setMillis(metadata, "created_at", model.CreatedAt)
	setMillis(metadata, "updated_at", model.UpdatedAt)
	if len(versions) > 0 {
		latest := 0
		statuses := make(map[string]string, len(versions))
		for _, v := range versions {
			if v.Version > latest {
				latest = v.Version
			}
			statuses[strconv.Itoa(v.Version)] = v.Status
		}
		metadata["latest_version"] = latest
		metadata["versions"] = statuses
	}
	return d.newAsset("Model", ucProvider, d.ucMRN("Model", model.CatalogName, model.SchemaName, model.Name), model.Name, model.Comment, metadata)
}

// newAsset fills in the fields every asset shares. Unity Catalog objects carry the Unity Catalog provider, as the Unity Catalog plugin gives them, and the workspace's own objects carry Databricks.
func (d *discovery) newAsset(assetType, assetProvider, mrnValue, name, description string, metadata map[string]any) pluginsdk.Asset {
	var desc *string
	if description != "" {
		desc = &description
	}
	return pluginsdk.Asset{
		Name:        &name,
		MRN:         &mrnValue,
		Type:        assetType,
		Providers:   []string{assetProvider},
		Description: desc,
		Metadata:    metadata,
		Schema:      make(map[string]string),
		Tags:        pluginsdk.InterpolateTags(d.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}

// buildColumns orders columns by position and marks the ones the primary key names.
func buildColumns(columns []columnInfo, primaryKey []string) []column {
	sorted := make([]columnInfo, len(columns))
	copy(sorted, columns)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Position < sorted[j].Position })

	pk := make(map[string]struct{}, len(primaryKey))
	for _, name := range primaryKey {
		pk[name] = struct{}{}
	}
	result := make([]column, 0, len(sorted))
	for _, c := range sorted {
		_, isPK := pk[c.Name]
		result = append(result, column{
			Column: pluginsdk.Column{
				Name:        c.Name,
				DataType:    c.TypeText,
				Nullable:    c.Nullable,
				PrimaryKey:  isPK,
				Description: c.Comment,
			},
			TypeName:       c.TypeName,
			PartitionIndex: c.PartitionIndex,
		})
	}
	return result
}

// partitionColumns lists partition column names in partition order.
func partitionColumns(columns []columnInfo) []string {
	var partitioned []columnInfo
	for _, c := range columns {
		if c.PartitionIndex != nil {
			partitioned = append(partitioned, c)
		}
	}
	sort.SliceStable(partitioned, func(i, j int) bool {
		return *partitioned[i].PartitionIndex < *partitioned[j].PartitionIndex
	})
	names := make([]string, 0, len(partitioned))
	for _, c := range partitioned {
		names = append(names, c.Name)
	}
	return names
}

// constraints splits a table's constraints into its primary key columns and a description of each foreign key.
func constraints(tableConstraints []tableConstraint) ([]string, []map[string]any) {
	var primaryKey []string
	var foreignKeys []map[string]any
	for _, tc := range tableConstraints {
		if tc.PrimaryKey != nil {
			primaryKey = append(primaryKey, tc.PrimaryKey.ChildColumns...)
		}
		if tc.ForeignKey != nil {
			fk := map[string]any{
				"columns":        tc.ForeignKey.ChildColumns,
				"parent_table":   tc.ForeignKey.ParentTable,
				"parent_columns": tc.ForeignKey.ParentColumns,
			}
			setString(fk, "name", tc.ForeignKey.Name)
			foreignKeys = append(foreignKeys, fk)
		}
	}
	return primaryKey, foreignKeys
}

// parameterList renders a function's parameters as "name type", in declaration order.
func parameterList(parameters []functionParameter) []string {
	sorted := make([]functionParameter, len(parameters))
	copy(sorted, parameters)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Position < sorted[j].Position })
	result := make([]string, 0, len(sorted))
	for _, p := range sorted {
		result = append(result, p.Name+" "+p.TypeText)
	}
	return result
}

// functionLanguage is the language a function body is written in: the external language for EXTERNAL routines, SQL otherwise.
func functionLanguage(function functionInfo) string {
	if function.RoutineBody == "EXTERNAL" && function.ExternalLanguage != "" {
		return function.ExternalLanguage
	}
	return "SQL"
}

func setString(metadata map[string]any, key, value string) {
	if value != "" {
		metadata[key] = value
	}
}

func setProperties(metadata map[string]any, properties map[string]string) {
	kept := make(map[string]string, len(properties))
	for name, value := range properties {
		if clean := cleanAddressesIn(value); clean != "" || value == "" {
			kept[name] = clean
		}
	}
	if len(kept) > 0 {
		metadata["properties"] = kept
	}
}

// setMillis records an epoch-millisecond time as RFC 3339, skipping the zero the API sends for an object never updated.
func setMillis(metadata map[string]any, key string, millis int64) {
	if millis > 0 {
		metadata[key] = formatMillis(millis)
	}
}

func formatMillis(millis int64) string {
	return time.UnixMilli(millis).UTC().Format(time.RFC3339)
}
