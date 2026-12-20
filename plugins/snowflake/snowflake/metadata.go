package snowflake

import pluginsdk "github.com/marmotdata/plugin-sdk"

// DatabaseFields are the metadata of a Snowflake database.
// +marmot:metadata
type DatabaseFields struct {
	Database      string         `json:"database" metadata:"database" description:"Database name"`
	Owner         string         `json:"owner" metadata:"owner" description:"Role that owns the database"`
	Comment       string         `json:"comment" metadata:"comment" description:"Database comment"`
	Kind          string         `json:"kind" metadata:"kind" description:"Database kind, such as STANDARD or TRANSIENT"`
	Origin        string         `json:"origin" metadata:"origin" description:"Share the database was created from, for a shared database"`
	RetentionTime int64          `json:"retention_time" metadata:"retention_time" description:"Time Travel retention in days"`
	Created       string         `json:"created" metadata:"created" description:"When the database was created"`
	Tags          map[string]any `json:"tags" metadata:"tags" description:"Snowflake tags on the database, by full tag name"`
}

// SchemaFields are the metadata of a Snowflake schema.
// +marmot:metadata
type SchemaFields struct {
	Database        string         `json:"database" metadata:"database" description:"Database name"`
	Schema          string         `json:"schema" metadata:"schema" description:"Schema name"`
	Owner           string         `json:"owner" metadata:"owner" description:"Role that owns the schema"`
	IsTransient     bool           `json:"is_transient" metadata:"is_transient" description:"Whether the schema is transient"`
	IsManagedAccess bool           `json:"is_managed_access" metadata:"is_managed_access" description:"Whether the schema uses managed access"`
	Comment         string         `json:"comment" metadata:"comment" description:"Schema comment"`
	Created         string         `json:"created" metadata:"created" description:"When the schema was created"`
	Tags            map[string]any `json:"tags" metadata:"tags" description:"Snowflake tags on the schema, by full tag name"`
}

// TableFields are the metadata of a Snowflake table or view.
// +marmot:metadata
type TableFields struct {
	Database        string         `json:"database" metadata:"database" description:"Database name"`
	Schema          string         `json:"schema" metadata:"schema" description:"Schema name"`
	TableName       string         `json:"table_name" metadata:"table_name" description:"Object name"`
	ObjectType      string         `json:"object_type" metadata:"object_type" description:"table, dynamic_table, external_table, event_table, iceberg_table, temporary_table, view or materialized_view"`
	Owner           string         `json:"owner" metadata:"owner" description:"Role that owns the object"`
	IsTransient     bool           `json:"is_transient" metadata:"is_transient" description:"Whether the table is transient"`
	IsSecure        bool           `json:"is_secure" metadata:"is_secure" description:"Whether the view is secure"`
	ClusteringKey   string         `json:"clustering_key" metadata:"clustering_key" description:"Clustering key of the table"`
	RetentionTime   int64          `json:"retention_time" metadata:"retention_time" description:"Time Travel retention in days"`
	TargetLag       string         `json:"target_lag" metadata:"target_lag" description:"Target lag of a dynamic table"`
	RefreshMode     string         `json:"refresh_mode" metadata:"refresh_mode" description:"Refresh mode of a dynamic table"`
	Warehouse       string         `json:"warehouse" metadata:"warehouse" description:"Warehouse that refreshes a dynamic table"`
	SchedulingState string         `json:"scheduling_state" metadata:"scheduling_state" description:"Whether a dynamic table's refreshes are running or suspended"`
	Comment         string         `json:"comment" metadata:"comment" description:"Object comment"`
	Created         string         `json:"created" metadata:"created" description:"When the object was created"`
	Tags            map[string]any `json:"tags" metadata:"tags" description:"Snowflake tags on the object, by full tag name"`
}

// PipelineFields are the metadata of a Snowflake stage, pipe, stream or task.
// +marmot:metadata
type PipelineFields struct {
	Database   string `json:"database" metadata:"database" description:"Database name"`
	Schema     string `json:"schema" metadata:"schema" description:"Schema name"`
	Owner      string `json:"owner" metadata:"owner" description:"Role that owns the object"`
	StageType  string `json:"stage_type" metadata:"stage_type" description:"INTERNAL or EXTERNAL, for a stage"`
	URL        string `json:"url" metadata:"url" description:"Location of an external stage"`
	AutoIngest bool   `json:"auto_ingest" metadata:"auto_ingest" description:"Whether a pipe loads files as they arrive"`
	Source     string `json:"source" metadata:"source" description:"Object a stream records changes of"`
	Mode       string `json:"mode" metadata:"mode" description:"Mode of a stream, such as DEFAULT or APPEND_ONLY"`
	Warehouse  string `json:"warehouse" metadata:"warehouse" description:"Warehouse a task runs on"`
	Schedule   string `json:"schedule" metadata:"schedule" description:"Schedule of a task"`
	State      string `json:"state" metadata:"state" description:"Whether a task is started or suspended"`
	Comment    string `json:"comment" metadata:"comment" description:"Object comment"`
	Created    string `json:"created" metadata:"created" description:"When the object was created"`
}

// RoutineFields are the metadata of a Snowflake function or procedure.
// +marmot:metadata
type RoutineFields struct {
	Database    string `json:"database" metadata:"database" description:"Database name"`
	Schema      string `json:"schema" metadata:"schema" description:"Schema name"`
	RoutineName string `json:"routine_name" metadata:"routine_name" description:"Name without the argument signature"`
	Signature   string `json:"signature" metadata:"signature" description:"Argument signature"`
	ReturnType  string `json:"return_type" metadata:"return_type" description:"Type the routine returns"`
	Language    string `json:"language" metadata:"language" description:"Language the routine is written in"`
	Owner       string `json:"owner" metadata:"owner" description:"Role that owns the routine"`
	Created     string `json:"created" metadata:"created" description:"When the routine was created"`
}

// WarehouseFields are the metadata of a Snowflake warehouse.
// +marmot:metadata
type WarehouseFields struct {
	WarehouseName   string `json:"warehouse_name" metadata:"warehouse_name" description:"Warehouse name"`
	WarehouseType   string `json:"warehouse_type" metadata:"warehouse_type" description:"STANDARD or SNOWPARK-OPTIMIZED"`
	Size            string `json:"size" metadata:"size" description:"Warehouse size"`
	MinClusterCount int64  `json:"min_cluster_count" metadata:"min_cluster_count" description:"Fewest clusters"`
	MaxClusterCount int64  `json:"max_cluster_count" metadata:"max_cluster_count" description:"Most clusters"`
	AutoSuspend     int64  `json:"auto_suspend" metadata:"auto_suspend" description:"Seconds of inactivity before the warehouse suspends"`
	AutoResume      bool   `json:"auto_resume" metadata:"auto_resume" description:"Whether a query resumes the warehouse"`
	Owner           string `json:"owner" metadata:"owner" description:"Role that owns the warehouse"`
	Created         string `json:"created" metadata:"created" description:"When the warehouse was created"`
}

func assetSchemas() []pluginsdk.AssetSchema {
	return []pluginsdk.AssetSchema{
		pluginsdk.AssetSchemaOf(DatabaseFields{}, typeDatabase, "Snowflake database metadata fields"),
		pluginsdk.AssetSchemaOf(SchemaFields{}, typeSchema, "Snowflake schema metadata fields"),
		pluginsdk.AssetSchemaOf(TableFields{}, "Table and view", "Snowflake table and view metadata fields"),
		pluginsdk.AssetSchemaOf(PipelineFields{}, "Stage, pipe, stream and task", "Snowflake stage, pipe, stream and task metadata fields"),
		pluginsdk.AssetSchemaOf(RoutineFields{}, "Function and procedure", "Snowflake function and procedure metadata fields"),
		pluginsdk.AssetSchemaOf(WarehouseFields{}, typeWarehouse, "Snowflake warehouse metadata fields"),
	}
}
