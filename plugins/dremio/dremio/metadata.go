package dremio

import pluginsdk "github.com/marmotdata/plugin-sdk"

// SourceFields are the metadata of a Dremio source.
// +marmot:metadata
type SourceFields struct {
	SourceName string         `json:"source_name" metadata:"source_name" description:"Source name"`
	SourceType string         `json:"source_type" metadata:"source_type" description:"Source type, such as POSTGRES, S3 or NESSIE"`
	CreatedAt  string         `json:"created_at" metadata:"created_at" description:"When the source was added to Dremio"`
	Config     map[string]any `json:"config" metadata:"config" description:"Where the source points, such as its host, port, database or root path. Credentials are never copied"`
}

// SpaceFields are the metadata of a Dremio space or home space.
// +marmot:metadata
type SpaceFields struct {
	SpaceName string `json:"space_name" metadata:"space_name" description:"Space name"`
	SpaceType string `json:"space_type" metadata:"space_type" description:"SPACE, or HOME for a user's home space"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the space was created"`
}

// FolderFields are the metadata of a Dremio folder.
// +marmot:metadata
type FolderFields struct {
	Path     string `json:"path" metadata:"path" description:"Full path of the folder"`
	Root     string `json:"root" metadata:"root" description:"Source or space the folder is in"`
	RootType string `json:"root_type" metadata:"root_type" description:"SOURCE, SPACE or HOME"`
}

// DatasetFields are the metadata of a Dremio table or view.
// +marmot:metadata
type DatasetFields struct {
	Path                      string         `json:"path" metadata:"path" description:"Full path of the dataset"`
	QualifiedName             string         `json:"qualified_name" metadata:"qualified_name" description:"The dataset's path as a quoted SQL reference"`
	DatasetType               string         `json:"dataset_type" metadata:"dataset_type" description:"PHYSICAL_DATASET for a table or VIRTUAL_DATASET for a view"`
	Root                      string         `json:"root" metadata:"root" description:"Source or space the dataset is in"`
	RootType                  string         `json:"root_type" metadata:"root_type" description:"SOURCE, SPACE or HOME"`
	CreatedAt                 string         `json:"created_at" metadata:"created_at" description:"When the dataset was created in Dremio"`
	FormatType                string         `json:"format_type" metadata:"format_type" description:"File format of a table promoted from files, such as Parquet or Text"`
	SQLContext                string         `json:"sql_context" metadata:"sql_context" description:"Path a view's SQL resolves names against"`
	OwnerID                   string         `json:"owner_id" metadata:"owner_id" description:"ID of the user or role that owns the dataset, where Dremio reports one"`
	OwnerType                 string         `json:"owner_type" metadata:"owner_type" description:"USER or ROLE"`
	AccelerationRefreshPolicy map[string]any `json:"acceleration_refresh_policy" metadata:"acceleration_refresh_policy" description:"How the table's reflections are refreshed and expired"`
	Reflections               []any          `json:"reflections" metadata:"reflections" description:"The dataset's reflections, each with its ID, name, type and whether it is enabled"`
}

func assetSchemas() []pluginsdk.AssetSchema {
	return []pluginsdk.AssetSchema{
		pluginsdk.AssetSchemaOf(SourceFields{}, typeSource, "Dremio source metadata fields"),
		pluginsdk.AssetSchemaOf(SpaceFields{}, typeSpace, "Dremio space metadata fields"),
		pluginsdk.AssetSchemaOf(FolderFields{}, typeFolder, "Dremio folder metadata fields"),
		pluginsdk.AssetSchemaOf(DatasetFields{}, "Table and view", "Dremio table and view metadata fields"),
	}
}
