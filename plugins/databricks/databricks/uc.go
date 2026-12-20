package databricks

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// ucPrefix is the path every Unity Catalog endpoint hangs off.
const ucPrefix = "/api/2.1/unity-catalog"

// The Unity Catalog types below are the subset of the published API objects the plugin reads. They match the Unity Catalog plugin's, which reads the same API, so the two describe an object the same way.

type catalogInfo struct {
	Name        string            `json:"name"`
	Comment     string            `json:"comment"`
	Properties  map[string]string `json:"properties"`
	Owner       string            `json:"owner"`
	CatalogType string            `json:"catalog_type"`
	CreatedAt   int64             `json:"created_at"`
	UpdatedAt   int64             `json:"updated_at"`
	ID          string            `json:"id"`
}

type schemaInfo struct {
	Name        string `json:"name"`
	CatalogName string `json:"catalog_name"`
}

type tableInfo struct {
	Name             string            `json:"name"`
	CatalogName      string            `json:"catalog_name"`
	SchemaName       string            `json:"schema_name"`
	TableType        string            `json:"table_type"`
	DataSourceFormat string            `json:"data_source_format"`
	Columns          []columnInfo      `json:"columns"`
	StorageLocation  string            `json:"storage_location"`
	Comment          string            `json:"comment"`
	Properties       map[string]string `json:"properties"`
	Owner            string            `json:"owner"`
	CreatedAt        int64             `json:"created_at"`
	UpdatedAt        int64             `json:"updated_at"`
	TableID          string            `json:"table_id"`
	ViewDefinition   string            `json:"view_definition"`
	ViewDependencies *dependencyList   `json:"view_dependencies"`
	TableConstraints []tableConstraint `json:"table_constraints"`
}

// columnInfo is one column. PartitionIndex is a pointer because the API sends none for a column that is not a partition column, and 0 is the first partition column.
type columnInfo struct {
	Name           string `json:"name"`
	TypeText       string `json:"type_text"`
	TypeName       string `json:"type_name"`
	Position       int    `json:"position"`
	Comment        string `json:"comment"`
	Nullable       bool   `json:"nullable"`
	PartitionIndex *int   `json:"partition_index"`
}

type dependencyList struct {
	Dependencies []dependency `json:"dependencies"`
}

type dependency struct {
	Table *tableDependency `json:"table"`
}

type tableDependency struct {
	TableFullName string `json:"table_full_name"`
}

// tableConstraint holds exactly one constraint kind, as Databricks returns them.
type tableConstraint struct {
	PrimaryKey *primaryKeyConstraint `json:"primary_key_constraint"`
	ForeignKey *foreignKeyConstraint `json:"foreign_key_constraint"`
}

type primaryKeyConstraint struct {
	Name         string   `json:"name"`
	ChildColumns []string `json:"child_columns"`
}

type foreignKeyConstraint struct {
	Name          string   `json:"name"`
	ChildColumns  []string `json:"child_columns"`
	ParentTable   string   `json:"parent_table"`
	ParentColumns []string `json:"parent_columns"`
}

type volumeInfo struct {
	Name            string `json:"name"`
	CatalogName     string `json:"catalog_name"`
	SchemaName      string `json:"schema_name"`
	VolumeType      string `json:"volume_type"`
	StorageLocation string `json:"storage_location"`
	Comment         string `json:"comment"`
	Owner           string `json:"owner"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	VolumeID        string `json:"volume_id"`
}

type functionInfo struct {
	Name              string         `json:"name"`
	CatalogName       string         `json:"catalog_name"`
	SchemaName        string         `json:"schema_name"`
	InputParams       functionParams `json:"input_params"`
	DataType          string         `json:"data_type"`
	FullDataType      string         `json:"full_data_type"`
	RoutineBody       string         `json:"routine_body"`
	RoutineDefinition string         `json:"routine_definition"`
	ExternalLanguage  string         `json:"external_language"`
	IsDeterministic   bool           `json:"is_deterministic"`
	SQLDataAccess     string         `json:"sql_data_access"`
	Comment           string         `json:"comment"`
	Owner             string         `json:"owner"`
	CreatedAt         int64          `json:"created_at"`
	UpdatedAt         int64          `json:"updated_at"`
	FunctionID        string         `json:"function_id"`
}

type functionParams struct {
	Parameters []functionParameter `json:"parameters"`
}

type functionParameter struct {
	Name     string `json:"name"`
	TypeText string `json:"type_text"`
	Position int    `json:"position"`
}

type registeredModelInfo struct {
	Name            string `json:"name"`
	CatalogName     string `json:"catalog_name"`
	SchemaName      string `json:"schema_name"`
	StorageLocation string `json:"storage_location"`
	Comment         string `json:"comment"`
	Owner           string `json:"owner"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	ID              string `json:"id"`
}

type modelVersionInfo struct {
	Version int    `json:"version"`
	Status  string `json:"status"`
}

func ucPager(path, key string, query url.Values) pager {
	return pager{path: ucPrefix + path, itemsKey: key, sizeKey: "max_results", tokenKey: "page_token", query: query}
}

func (c *client) listCatalogs(ctx context.Context) ([]catalogInfo, error) {
	return list[catalogInfo](ctx, c, ucPager("/catalogs", "catalogs", nil))
}

func (c *client) listSchemas(ctx context.Context, catalog string) ([]schemaInfo, error) {
	return list[schemaInfo](ctx, c, ucPager("/schemas", "schemas", url.Values{"catalog_name": {catalog}}))
}

func (c *client) listTables(ctx context.Context, catalog, schema string) ([]tableInfo, error) {
	return list[tableInfo](ctx, c, ucPager("/tables", "tables", url.Values{"catalog_name": {catalog}, "schema_name": {schema}}))
}

// getTable loads one table by its three-part name, for a listing that left the columns out.
func (c *client) getTable(ctx context.Context, fullName string) (*tableInfo, error) {
	var table tableInfo
	if err := c.get(ctx, ucPrefix+"/tables/"+url.PathEscape(fullName), nil, &table); err != nil {
		return nil, err
	}
	return &table, nil
}

func (c *client) listVolumes(ctx context.Context, catalog, schema string) ([]volumeInfo, error) {
	return list[volumeInfo](ctx, c, ucPager("/volumes", "volumes", url.Values{"catalog_name": {catalog}, "schema_name": {schema}}))
}

func (c *client) listFunctions(ctx context.Context, catalog, schema string) ([]functionInfo, error) {
	return list[functionInfo](ctx, c, ucPager("/functions", "functions", url.Values{"catalog_name": {catalog}, "schema_name": {schema}}))
}

func (c *client) listModels(ctx context.Context, catalog, schema string) ([]registeredModelInfo, error) {
	return list[registeredModelInfo](ctx, c, ucPager("/models", "registered_models", url.Values{"catalog_name": {catalog}, "schema_name": {schema}}))
}

func (c *client) listModelVersions(ctx context.Context, fullName string) ([]modelVersionInfo, error) {
	return list[modelVersionInfo](ctx, c, ucPager("/models/"+url.PathEscape(fullName)+"/versions", "model_versions", nil))
}

// skippedSchemas are schemas Databricks adds to every catalog that describe the catalog rather than hold data.
var skippedSchemas = map[string]bool{"information_schema": true}

// discoverUnityCatalog walks every wanted catalog and the schemas under it.
func (d *discovery) discoverUnityCatalog(ctx context.Context) error {
	catalogs, err := d.client.listCatalogs(ctx)
	if err != nil {
		return fmt.Errorf("listing catalogs: %w", err)
	}
	for _, catalog := range catalogs {
		if !d.config.wantsCatalog(catalog.Name) {
			continue
		}
		if err := d.discoverCatalog(ctx, catalog); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) discoverCatalog(ctx context.Context, catalog catalogInfo) error {
	schemas, err := d.client.listSchemas(ctx, catalog.Name)
	if err != nil {
		return fmt.Errorf("listing schemas of catalog %s: %w", catalog.Name, err)
	}

	catalogMRN := d.ucMRN("Catalog", catalog.Name)
	schemaCount, tableCount := 0, 0
	for _, schema := range schemas {
		if skippedSchemas[strings.ToLower(schema.Name)] {
			continue
		}
		schemaCount++
		n, err := d.discoverSchema(ctx, catalog.Name, schema.Name, catalogMRN)
		if err != nil {
			return err
		}
		tableCount += n
	}
	d.addAsset(d.catalogAsset(catalog, schemaCount, tableCount))
	return nil
}

// discoverSchema adds the schema's tables, volumes, functions and models and returns how many tables and views it holds.
func (d *discovery) discoverSchema(ctx context.Context, catalog, schema, catalogMRN string) (int, error) {
	where := catalog + "." + schema
	tables, err := d.client.listTables(ctx, catalog, schema)
	if err != nil {
		return 0, fmt.Errorf("listing tables in %s: %w", where, err)
	}
	for _, table := range tables {
		if table, err = d.completeTable(ctx, table); err != nil {
			return 0, err
		}
		asset := d.tableAsset(table)
		d.addAsset(asset)
		d.addEdge(catalogMRN, *asset.MRN, "CONTAINS")
		d.addStorageEdge(table.StorageLocation, *asset.MRN)
		if d.config.IncludeColumns {
			d.statistics = append(d.statistics, pluginsdk.Statistic{
				AssetMRN:   *asset.MRN,
				MetricName: "asset.column_count",
				Value:      float64(len(table.Columns)),
			})
		}
		d.tableMRNs[strings.ToLower(fullName(table.CatalogName, table.SchemaName, table.Name))] = *asset.MRN
		d.tables = append(d.tables, table)
	}

	if d.config.IncludeVolumes {
		volumes, err := d.client.listVolumes(ctx, catalog, schema)
		if err != nil {
			return 0, fmt.Errorf("listing volumes in %s: %w", where, err)
		}
		for _, volume := range volumes {
			asset := d.volumeAsset(volume)
			d.addAsset(asset)
			d.addEdge(catalogMRN, *asset.MRN, "CONTAINS")
			d.addStorageEdge(volume.StorageLocation, *asset.MRN)
		}
	}

	if d.config.IncludeFunctions {
		functions, err := d.client.listFunctions(ctx, catalog, schema)
		if err != nil {
			return 0, fmt.Errorf("listing functions in %s: %w", where, err)
		}
		for _, function := range functions {
			asset := d.functionAsset(function)
			d.addAsset(asset)
			d.addEdge(catalogMRN, *asset.MRN, "CONTAINS")
		}
	}

	if d.config.IncludeModels {
		models, err := d.client.listModels(ctx, catalog, schema)
		if err != nil {
			return 0, fmt.Errorf("listing registered models in %s: %w", where, err)
		}
		for _, model := range models {
			name := fullName(model.CatalogName, model.SchemaName, model.Name)
			versions, err := d.client.listModelVersions(ctx, name)
			if err != nil {
				return 0, fmt.Errorf("listing versions of model %s: %w", name, err)
			}
			asset := d.modelAsset(model, versions)
			d.addAsset(asset)
			d.addEdge(catalogMRN, *asset.MRN, "CONTAINS")
		}
	}
	return len(tables), nil
}

// completeTable fetches a table on its own when the listing left its columns out. Failing to read them fails the run, since a table sent without its columns would wipe the ones the catalog holds.
func (d *discovery) completeTable(ctx context.Context, table tableInfo) (tableInfo, error) {
	if !d.config.IncludeColumns || table.Columns != nil {
		return table, nil
	}
	name := fullName(table.CatalogName, table.SchemaName, table.Name)
	full, err := d.client.getTable(ctx, name)
	if err != nil {
		return table, fmt.Errorf("reading columns of %s: %w", name, err)
	}
	return *full, nil
}

// fullName is the three-part name Unity Catalog uses everywhere.
func fullName(catalog, schema, name string) string {
	return catalog + "." + schema + "." + name
}
