package fabric

// Asset types. They are the names the powerbi plugin gives the same Fabric items, so the two plugins' MRNs for one item agree.
const (
	workspaceType          = "Workspace"
	lakehouseType          = "Lakehouse"
	warehouseType          = "Warehouse"
	sqlEndpointType        = "SQL Analytics Endpoint"
	notebookType           = "Notebook"
	dataPipelineType       = "Data Pipeline"
	sparkJobDefinitionType = "Spark Job Definition"
	eventhouseType         = "Eventhouse"
	kqlDatabaseType        = "KQL Database"
	eventstreamType        = "Eventstream"
	mirroredDatabaseType   = "Mirrored Database"
	environmentType        = "Environment"
	tableType              = "Table"
	// The powerbi plugin's types for items a pipeline can refresh; this plugin links to them but does not catalogue them.
	semanticModelType = "Semantic Model"
	dataflowType      = "Dataflow"
)

// Fabric item types the plugin catalogues, as the REST API names them, with their asset types.
var itemTypes = map[string]string{
	"Lakehouse":          lakehouseType,
	"Warehouse":          warehouseType,
	"SQLEndpoint":        sqlEndpointType,
	"Notebook":           notebookType,
	"DataPipeline":       dataPipelineType,
	"SparkJobDefinition": sparkJobDefinitionType,
	"Eventhouse":         eventhouseType,
	"KQLDatabase":        kqlDatabaseType,
	"Eventstream":        eventstreamType,
	"MirroredDatabase":   mirroredDatabaseType,
	"Environment":        environmentType,
}

// WorkspaceFields represents Fabric workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID    string `json:"workspace_id" metadata:"workspace_id" description:"Workspace ID"`
	Type           string `json:"type" metadata:"type" description:"Workspace, Personal or another type Fabric reports"`
	CapacityID     string `json:"capacity_id" metadata:"capacity_id" description:"Capacity the workspace is assigned to"`
	CapacityRegion string `json:"capacity_region" metadata:"capacity_region" description:"Region of that capacity"`
	URL            string `json:"url" metadata:"url" description:"Workspace web URL"`
}

// ItemFields represents the metadata fields of a Fabric item. Each item type fills the ones Fabric reports for it.
// +marmot:metadata
type ItemFields struct {
	ItemID             string `json:"item_id" metadata:"item_id" description:"Item ID"`
	ItemType           string `json:"item_type" metadata:"item_type" description:"Item type as the Fabric API names it, such as Lakehouse"`
	WorkspaceID        string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace holding it"`
	Workspace          string `json:"workspace" metadata:"workspace" description:"Name of the workspace holding it"`
	SensitivityLabelID string `json:"sensitivity_label_id" metadata:"sensitivity_label_id" description:"ID of its sensitivity label"`
	OneLakeTablesPath  string `json:"onelake_tables_path" metadata:"onelake_tables_path" description:"OneLake path of its Tables folder, for a lakehouse or mirrored database"`
	OneLakeFilesPath   string `json:"onelake_files_path" metadata:"onelake_files_path" description:"OneLake path of its Files folder, for a lakehouse"`
	DefaultSchema      string `json:"default_schema" metadata:"default_schema" description:"Default schema of a schema-enabled lakehouse or a mirrored database"`
	SQLEndpointID      string `json:"sql_endpoint_id" metadata:"sql_endpoint_id" description:"ID of its SQL analytics endpoint"`
	ConnectionString   string `json:"connection_string" metadata:"connection_string" description:"SQL connection host of a warehouse or SQL analytics endpoint"`
	Collation          string `json:"collation" metadata:"collation" description:"Collation of a warehouse"`
	CreatedAt          string `json:"created_at" metadata:"created_at" description:"When a warehouse was created"`
	QueryServiceURI    string `json:"query_service_uri" metadata:"query_service_uri" description:"Kusto query URI of an eventhouse or KQL database"`
	IngestionURI       string `json:"ingestion_service_uri" metadata:"ingestion_service_uri" description:"Kusto ingestion URI of an eventhouse or KQL database"`
	DatabaseType       string `json:"database_type" metadata:"database_type" description:"ReadWrite or Shortcut, for a KQL database"`
	SourceType         string `json:"source_type" metadata:"source_type" description:"Type of the database a mirrored database copies, such as Snowflake, read from its definition"`
	SourceDatabase     string `json:"source_database" metadata:"source_database" description:"Database a mirrored database copies, read from its definition"`
}

// TableFields represents Fabric table metadata fields
// +marmot:metadata
type TableFields struct {
	ItemID           string `json:"item_id" metadata:"item_id" description:"ID of the lakehouse or mirrored database holding the table"`
	Item             string `json:"item" metadata:"item" description:"Name of the lakehouse or mirrored database holding the table"`
	WorkspaceID      string `json:"workspace_id" metadata:"workspace_id" description:"ID of the workspace"`
	Schema           string `json:"schema" metadata:"schema" description:"Schema the table is in, dbo for a lakehouse without schemas"`
	TableType        string `json:"table_type" metadata:"table_type" description:"Managed or External, for a lakehouse table"`
	Format           string `json:"format" metadata:"format" description:"Storage format, such as Delta"`
	Location         string `json:"location" metadata:"location" description:"OneLake location of the table"`
	ShortcutType     string `json:"shortcut_type" metadata:"shortcut_type" description:"Target type of the shortcut the table is, such as AdlsGen2"`
	ShortcutLocation string `json:"shortcut_location" metadata:"shortcut_location" description:"Where the shortcut points"`
	SourceSchema     string `json:"source_schema" metadata:"source_schema" description:"Schema of the source table a mirrored table copies"`
	SourceTable      string `json:"source_table" metadata:"source_table" description:"Name of the source table a mirrored table copies"`
}
