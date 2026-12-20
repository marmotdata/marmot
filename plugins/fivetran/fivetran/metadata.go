package fivetran

// DestinationFields represents Fivetran destination metadata fields
// +marmot:metadata
type DestinationFields struct {
	DestinationID string `json:"destination_id" metadata:"destination_id" description:"Fivetran destination ID, which is also its group ID"`
	Service       string `json:"service" metadata:"service" description:"Destination service, such as snowflake or big_query"`
	Region        string `json:"region" metadata:"region" description:"Region Fivetran processes data in"`
	SetupStatus   string `json:"setup_status" metadata:"setup_status" description:"Setup status: CONNECTED, INCOMPLETE or BROKEN"`
	TimeZone      string `json:"time_zone_offset" metadata:"time_zone_offset" description:"Time zone offset of the destination"`
	Host          string `json:"host" metadata:"host" description:"Warehouse host"`
	Database      string `json:"database" metadata:"database" description:"Warehouse database"`
	ProjectID     string `json:"project_id" metadata:"project_id" description:"BigQuery project"`
	Catalog       string `json:"catalog" metadata:"catalog" description:"Databricks catalog"`
	CreatedAt     string `json:"created_at" metadata:"created_at" description:"When the group was created"`
}

// ConnectionFields represents Fivetran connection metadata fields
// +marmot:metadata
type ConnectionFields struct {
	ConnectionID   string `json:"connection_id" metadata:"connection_id" description:"Fivetran connection ID"`
	Service        string `json:"service" metadata:"service" description:"Source service, such as salesforce or postgres"`
	Schema         string `json:"schema" metadata:"schema" description:"Destination schema name, or prefix for database sources"`
	Destination    string `json:"destination" metadata:"destination" description:"Name of the destination the connection loads into"`
	DestinationID  string `json:"destination_id" metadata:"destination_id" description:"ID of the destination the connection loads into"`
	Paused         bool   `json:"paused" metadata:"paused" description:"Whether the connection is paused"`
	SetupState     string `json:"setup_state" metadata:"setup_state" description:"Setup state: incomplete, connected or broken"`
	SyncFrequency  int    `json:"sync_frequency" metadata:"sync_frequency" description:"Minutes between syncs"`
	ScheduleType   string `json:"schedule_type" metadata:"schedule_type" description:"auto when Fivetran schedules syncs, manual when only API calls start them"`
	DailySyncTime  string `json:"daily_sync_time" metadata:"daily_sync_time" description:"Time of day a daily sync starts"`
	SchemaChange   string `json:"schema_change_handling" metadata:"schema_change_handling" description:"What Fivetran does with new schemas, tables and columns"`
	SourceHost     string `json:"source_host" metadata:"source_host" description:"Source database host"`
	SourceDatabase string `json:"source_database" metadata:"source_database" description:"Source database"`
	CreatedAt      string `json:"created_at" metadata:"created_at" description:"When the connection was created"`
}

// DestinationTableFields represents metadata on a table a Fivetran connection writes
// +marmot:metadata
type DestinationTableFields struct {
	ConnectionID string `json:"fivetran_connection_id" metadata:"fivetran_connection_id" description:"Fivetran connection that writes the table"`
	SyncMode     string `json:"fivetran_sync_mode" metadata:"fivetran_sync_mode" description:"How Fivetran keeps deleted and changed rows: SOFT_DELETE, HISTORY or LIVE"`
	SourceSchema string `json:"source_schema" metadata:"source_schema" description:"Schema the table is read from in the source"`
	SourceTable  string `json:"source_table" metadata:"source_table" description:"Table or object the table is read from in the source"`
}
