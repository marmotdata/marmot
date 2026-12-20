package databricks

// CatalogFields describes the metadata fields emitted for
// catalog assets. It is kept as a documentation-only struct so downstream
// tooling can introspect the shape of the metadata map.
type CatalogFields struct {
	CatalogName string            `json:"catalog_name" metadata:"catalog_name" description:"Catalog name"`
	CatalogID   string            `json:"catalog_id" metadata:"catalog_id" description:"Catalog id"`
	CatalogType string            `json:"catalog_type" metadata:"catalog_type" description:"Catalog type (MANAGED_CATALOG, DELTASHARING_CATALOG, FOREIGN_CATALOG, ...)"`
	Comment     string            `json:"comment" metadata:"comment" description:"Catalog comment"`
	Owner       string            `json:"owner" metadata:"owner" description:"Catalog owner"`
	Properties  map[string]string `json:"properties" metadata:"properties" description:"User-defined properties"`
	SchemaCount int               `json:"schema_count" metadata:"schema_count" description:"Number of schemas in the catalog"`
	TableCount  int               `json:"table_count" metadata:"table_count" description:"Number of tables and views in the catalog"`
	CreatedAt   string            `json:"created_at" metadata:"created_at" description:"Creation time (RFC 3339)"`
	UpdatedAt   string            `json:"updated_at" metadata:"updated_at" description:"Last update time (RFC 3339)"`
}

// TableFields describes the metadata fields emitted for table
// and view assets.
type TableFields struct {
	Catalog          string            `json:"catalog" metadata:"catalog" description:"Catalog the table belongs to"`
	Schema           string            `json:"schema" metadata:"schema" description:"Schema the table belongs to"`
	TableName        string            `json:"table_name" metadata:"table_name" description:"Table or view name"`
	TableType        string            `json:"table_type" metadata:"table_type" description:"Table type (MANAGED, EXTERNAL, VIEW, MATERIALIZED_VIEW, STREAMING_TABLE, FOREIGN)"`
	DataSourceFormat string            `json:"data_source_format" metadata:"data_source_format" description:"Data source format (DELTA, PARQUET, CSV, ...)"`
	StorageLocation  string            `json:"storage_location" metadata:"storage_location" description:"Storage location of the table data"`
	Owner            string            `json:"owner" metadata:"owner" description:"Table owner"`
	Comment          string            `json:"comment" metadata:"comment" description:"Table comment"`
	Properties       map[string]string `json:"properties" metadata:"properties" description:"User-defined properties"`
	TableID          string            `json:"table_id" metadata:"table_id" description:"Table id"`
	PartitionColumns []string          `json:"partition_columns" metadata:"partition_columns" description:"Partition columns in partition order"`
	PrimaryKey       []string          `json:"primary_key" metadata:"primary_key" description:"Primary key columns"`
	ForeignKeys      []map[string]any  `json:"foreign_keys" metadata:"foreign_keys" description:"Foreign key constraints (columns, parent_table, parent_columns)"`
	CreatedAt        string            `json:"created_at" metadata:"created_at" description:"Creation time (RFC 3339)"`
	UpdatedAt        string            `json:"updated_at" metadata:"updated_at" description:"Last update time (RFC 3339)"`
}

// ColumnFields describes the per-column fields embedded in an
// asset's schema.
type ColumnFields struct {
	ColumnName     string `json:"column_name" metadata:"column_name" description:"Column name"`
	DataType       string `json:"data_type" metadata:"data_type" description:"Column type as written (type_text)"`
	TypeName       string `json:"type_name" metadata:"type_name" description:"Column type name (INT, STRING, DECIMAL, ...)"`
	IsNullable     bool   `json:"is_nullable" metadata:"is_nullable" description:"Whether null values are allowed"`
	IsPrimaryKey   bool   `json:"is_primary_key" metadata:"is_primary_key" description:"Whether the column is part of the primary key"`
	PartitionIndex int    `json:"partition_index" metadata:"partition_index" description:"Position in the partition key, for partition columns"`
	Description    string `json:"description" metadata:"description" description:"Column comment"`
}

// VolumeFields describes the metadata fields emitted for
// volume assets.
type VolumeFields struct {
	Catalog         string `json:"catalog" metadata:"catalog" description:"Catalog the volume belongs to"`
	Schema          string `json:"schema" metadata:"schema" description:"Schema the volume belongs to"`
	VolumeName      string `json:"volume_name" metadata:"volume_name" description:"Volume name"`
	VolumeType      string `json:"volume_type" metadata:"volume_type" description:"Volume type (MANAGED, EXTERNAL)"`
	StorageLocation string `json:"storage_location" metadata:"storage_location" description:"Storage location of the volume"`
	Comment         string `json:"comment" metadata:"comment" description:"Volume comment"`
	Owner           string `json:"owner" metadata:"owner" description:"Volume owner"`
	VolumeID        string `json:"volume_id" metadata:"volume_id" description:"Volume id"`
	CreatedAt       string `json:"created_at" metadata:"created_at" description:"Creation time (RFC 3339)"`
	UpdatedAt       string `json:"updated_at" metadata:"updated_at" description:"Last update time (RFC 3339)"`
}

// FunctionFields describes the metadata fields emitted for
// function assets.
type FunctionFields struct {
	Catalog         string   `json:"catalog" metadata:"catalog" description:"Catalog the function belongs to"`
	Schema          string   `json:"schema" metadata:"schema" description:"Schema the function belongs to"`
	FunctionName    string   `json:"function_name" metadata:"function_name" description:"Function name"`
	Parameters      []string `json:"parameters" metadata:"parameters" description:"Input parameters as \"name type\", in declaration order"`
	ReturnType      string   `json:"return_type" metadata:"return_type" description:"Return type"`
	RoutineBody     string   `json:"routine_body" metadata:"routine_body" description:"Routine body kind (SQL, EXTERNAL)"`
	Language        string   `json:"language" metadata:"language" description:"Language the body is written in (SQL, python, ...)"`
	IsDeterministic bool     `json:"is_deterministic" metadata:"is_deterministic" description:"Whether the function is deterministic"`
	SQLDataAccess   string   `json:"sql_data_access" metadata:"sql_data_access" description:"SQL data access (CONTAINS_SQL, READS_SQL_DATA, NO_SQL)"`
	Comment         string   `json:"comment" metadata:"comment" description:"Function comment"`
	Owner           string   `json:"owner" metadata:"owner" description:"Function owner"`
	FunctionID      string   `json:"function_id" metadata:"function_id" description:"Function id"`
	CreatedAt       string   `json:"created_at" metadata:"created_at" description:"Creation time (RFC 3339)"`
	UpdatedAt       string   `json:"updated_at" metadata:"updated_at" description:"Last update time (RFC 3339)"`
}

// ModelFields describes the metadata fields emitted for
// registered model assets.
type ModelFields struct {
	Catalog         string            `json:"catalog" metadata:"catalog" description:"Catalog the model belongs to"`
	Schema          string            `json:"schema" metadata:"schema" description:"Schema the model belongs to"`
	ModelName       string            `json:"model_name" metadata:"model_name" description:"Model name"`
	Comment         string            `json:"comment" metadata:"comment" description:"Model comment"`
	Owner           string            `json:"owner" metadata:"owner" description:"Model owner"`
	StorageLocation string            `json:"storage_location" metadata:"storage_location" description:"Storage location of the model artifacts"`
	ModelID         string            `json:"model_id" metadata:"model_id" description:"Model id"`
	VersionCount    int               `json:"version_count" metadata:"version_count" description:"Number of registered versions"`
	LatestVersion   int               `json:"latest_version" metadata:"latest_version" description:"Highest registered version number"`
	Versions        map[string]string `json:"versions" metadata:"versions" description:"Version number to status (READY, PENDING_REGISTRATION, ...)"`
	CreatedAt       string            `json:"created_at" metadata:"created_at" description:"Creation time (RFC 3339)"`
	UpdatedAt       string            `json:"updated_at" metadata:"updated_at" description:"Last update time (RFC 3339)"`
}

// JobFields describes the metadata fields emitted for job assets.
type JobFields struct {
	JobID               string            `json:"job_id" metadata:"job_id" description:"Job ID"`
	Creator             string            `json:"creator" metadata:"creator" description:"User who created the job"`
	RunAs               string            `json:"run_as" metadata:"run_as" description:"User or service principal the job runs as"`
	CreatedAt           string            `json:"created_at" metadata:"created_at" description:"Creation time (RFC 3339)"`
	Format              string            `json:"format" metadata:"format" description:"Job format (MULTI_TASK, SINGLE_TASK)"`
	MaxConcurrentRuns   int               `json:"max_concurrent_runs" metadata:"max_concurrent_runs" description:"Most runs that may be active at once"`
	Schedule            string            `json:"schedule" metadata:"schedule" description:"Quartz cron expression of the job's schedule"`
	ScheduleTimezone    string            `json:"schedule_timezone" metadata:"schedule_timezone" description:"Time zone of the schedule"`
	SchedulePauseStatus string            `json:"schedule_pause_status" metadata:"schedule_pause_status" description:"Whether the schedule is PAUSED or UNPAUSED"`
	JobTags             map[string]string `json:"job_tags" metadata:"job_tags" description:"Tags set on the job"`
	TaskCount           int               `json:"task_count" metadata:"task_count" description:"Number of tasks"`
	TaskTypes           []string          `json:"task_types" metadata:"task_types" description:"Kinds of task the job runs (notebook_task, pipeline_task, sql_task, ...)"`
	NotebookPaths       []string          `json:"notebook_paths" metadata:"notebook_paths" description:"Notebooks the job's tasks run"`
	WarehouseIDs        []string          `json:"warehouse_ids" metadata:"warehouse_ids" description:"SQL warehouses the job's SQL tasks run on"`
}

// PipelineFields describes the metadata fields emitted for pipeline assets.
type PipelineFields struct {
	PipelineID   string   `json:"pipeline_id" metadata:"pipeline_id" description:"Pipeline ID"`
	Catalog      string   `json:"catalog" metadata:"catalog" description:"Catalog the pipeline publishes to"`
	TargetSchema string   `json:"target_schema" metadata:"target_schema" description:"Schema the pipeline publishes to"`
	Continuous   bool     `json:"continuous" metadata:"continuous" description:"Whether the pipeline runs continuously"`
	Development  bool     `json:"development" metadata:"development" description:"Whether the pipeline is in development mode"`
	Serverless   bool     `json:"serverless" metadata:"serverless" description:"Whether the pipeline runs on serverless compute"`
	Channel      string   `json:"channel" metadata:"channel" description:"Runtime channel (CURRENT, PREVIEW)"`
	Edition      string   `json:"edition" metadata:"edition" description:"Product edition (CORE, PRO, ADVANCED)"`
	Creator      string   `json:"creator" metadata:"creator" description:"User who created the pipeline"`
	RunAs        string   `json:"run_as" metadata:"run_as" description:"User or service principal the pipeline runs as"`
	Libraries    []string `json:"libraries" metadata:"libraries" description:"Notebooks and files holding the pipeline's source"`
}

// WarehouseFields describes the metadata fields emitted for SQL warehouse assets.
type WarehouseFields struct {
	WarehouseID    string            `json:"warehouse_id" metadata:"warehouse_id" description:"SQL warehouse ID"`
	ClusterSize    string            `json:"cluster_size" metadata:"cluster_size" description:"Size of each cluster (2X-Small to 4X-Large)"`
	WarehouseType  string            `json:"warehouse_type" metadata:"warehouse_type" description:"Warehouse type (PRO, CLASSIC)"`
	Serverless     bool              `json:"serverless" metadata:"serverless" description:"Whether the warehouse is serverless"`
	Photon         bool              `json:"photon" metadata:"photon" description:"Whether Photon is enabled"`
	MinNumClusters int               `json:"min_num_clusters" metadata:"min_num_clusters" description:"Fewest clusters it scales down to"`
	MaxNumClusters int               `json:"max_num_clusters" metadata:"max_num_clusters" description:"Most clusters it scales up to"`
	AutoStopMins   int               `json:"auto_stop_mins" metadata:"auto_stop_mins" description:"Idle minutes before it stops"`
	Channel        string            `json:"channel" metadata:"channel" description:"Release channel"`
	Creator        string            `json:"creator" metadata:"creator" description:"User who created the warehouse"`
	WarehouseTags  map[string]string `json:"warehouse_tags" metadata:"warehouse_tags" description:"Custom tags set on the warehouse"`
}

// DashboardFields describes the metadata fields emitted for dashboard assets.
type DashboardFields struct {
	DashboardID    string `json:"dashboard_id" metadata:"dashboard_id" description:"Dashboard ID"`
	Path           string `json:"path" metadata:"path" description:"Workspace path of the dashboard"`
	ParentPath     string `json:"parent_path" metadata:"parent_path" description:"Workspace folder holding the dashboard"`
	WarehouseID    string `json:"warehouse_id" metadata:"warehouse_id" description:"SQL warehouse the dashboard's queries run on"`
	LifecycleState string `json:"lifecycle_state" metadata:"lifecycle_state" description:"ACTIVE or TRASHED"`
	CreatedAt      string `json:"created_at" metadata:"created_at" description:"Creation time (RFC 3339)"`
	UpdatedAt      string `json:"updated_at" metadata:"updated_at" description:"Last update time (RFC 3339)"`
}
