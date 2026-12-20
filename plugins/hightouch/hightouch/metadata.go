package hightouch

// SourceFields represents Hightouch source metadata fields
// +marmot:metadata
type SourceFields struct {
	SourceID  string `json:"source_id" metadata:"source_id" description:"Hightouch source ID"`
	Slug      string `json:"slug" metadata:"slug" description:"Source slug"`
	Type      string `json:"source_type" metadata:"source_type" description:"Source type, such as snowflake or postgres"`
	Host      string `json:"host" metadata:"host" description:"Warehouse host"`
	Account   string `json:"account" metadata:"account" description:"Snowflake account"`
	Project   string `json:"project" metadata:"project" description:"BigQuery project"`
	Catalog   string `json:"catalog" metadata:"catalog" description:"Databricks catalog"`
	Database  string `json:"database" metadata:"database" description:"Warehouse database"`
	Schema    string `json:"schema" metadata:"schema" description:"Default schema"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the source was created"`
}

// ModelFields represents Hightouch model metadata fields
// +marmot:metadata
type ModelFields struct {
	ModelID     string            `json:"model_id" metadata:"model_id" description:"Hightouch model ID"`
	Slug        string            `json:"slug" metadata:"slug" description:"Model slug"`
	QueryType   string            `json:"query_type" metadata:"query_type" description:"How the model is defined: raw_sql, table, dbt, dbt_cloud, custom or visual"`
	PrimaryKey  string            `json:"primary_key" metadata:"primary_key" description:"Column that identifies each row"`
	SourceID    string            `json:"source_id" metadata:"source_id" description:"ID of the source the model queries"`
	Source      string            `json:"source" metadata:"source" description:"Name of the source the model queries"`
	SourceType  string            `json:"source_type" metadata:"source_type" description:"Type of the source the model queries"`
	IsSchema    bool              `json:"is_schema" metadata:"is_schema" description:"Whether the model only builds other models, such as audiences, and is not synced itself"`
	TableName   string            `json:"table_name" metadata:"table_name" description:"Table a table model reads"`
	SQL         string            `json:"sql" metadata:"sql" description:"SQL of a SQL model"`
	DbtUniqueID string            `json:"dbt_unique_id" metadata:"dbt_unique_id" description:"Unique ID of the dbt model a dbt model is built on"`
	Tags        map[string]string `json:"hightouch_tags" metadata:"hightouch_tags" description:"Tags set on the model in Hightouch"`
	CreatedAt   string            `json:"created_at" metadata:"created_at" description:"When the model was created"`
}

// DestinationFields represents Hightouch destination metadata fields
// +marmot:metadata
type DestinationFields struct {
	DestinationID string `json:"destination_id" metadata:"destination_id" description:"Hightouch destination ID"`
	Slug          string `json:"slug" metadata:"slug" description:"Destination slug"`
	Type          string `json:"destination_type" metadata:"destination_type" description:"Destination type, such as salesforce or hubspot"`
	CreatedAt     string `json:"created_at" metadata:"created_at" description:"When the destination was created"`
}

// SyncFields represents Hightouch sync metadata fields
// +marmot:metadata
type SyncFields struct {
	SyncID          string            `json:"sync_id" metadata:"sync_id" description:"Hightouch sync ID"`
	Slug            string            `json:"slug" metadata:"slug" description:"Sync slug"`
	ModelID         string            `json:"model_id" metadata:"model_id" description:"ID of the model the sync reads"`
	Model           string            `json:"model" metadata:"model" description:"Name of the model the sync reads"`
	DestinationID   string            `json:"destination_id" metadata:"destination_id" description:"ID of the destination the sync writes to"`
	Destination     string            `json:"destination" metadata:"destination" description:"Name of the destination the sync writes to"`
	DestinationType string            `json:"destination_type" metadata:"destination_type" description:"Type of the destination the sync writes to"`
	Object          string            `json:"object" metadata:"object" description:"Object, table or event the sync writes in the destination"`
	Mode            string            `json:"mode" metadata:"mode" description:"How the sync writes rows, such as upsert, update or insert"`
	ScheduleType    string            `json:"schedule_type" metadata:"schedule_type" description:"What starts the sync: interval, cron, visual, dbt-cloud, or manual when only a person or the API does"`
	Schedule        string            `json:"schedule" metadata:"schedule" description:"Interval or cron expression of the schedule"`
	Disabled        bool              `json:"disabled" metadata:"disabled" description:"Whether the sync is disabled"`
	PrimaryKey      string            `json:"primary_key" metadata:"primary_key" description:"Model column the sync matches rows on"`
	Tags            map[string]string `json:"hightouch_tags" metadata:"hightouch_tags" description:"Tags set on the sync in Hightouch"`
	CreatedAt       string            `json:"created_at" metadata:"created_at" description:"When the sync was created"`
}

// ObjectFields represents metadata on an object a Hightouch sync writes in a destination
// +marmot:metadata
type ObjectFields struct {
	DestinationID   string `json:"destination_id" metadata:"destination_id" description:"ID of the destination holding the object"`
	Destination     string `json:"destination" metadata:"destination" description:"Name of the destination holding the object"`
	DestinationType string `json:"destination_type" metadata:"destination_type" description:"Type of the destination holding the object"`
	Object          string `json:"object" metadata:"object" description:"Name of the object in the destination"`
}
