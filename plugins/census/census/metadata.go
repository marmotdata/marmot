package census

// SourceFields represents Census source metadata fields
// +marmot:metadata
type SourceFields struct {
	SourceID  string `json:"source_id" metadata:"source_id" description:"Census source ID"`
	Type      string `json:"source_type" metadata:"source_type" description:"Source type, such as snowflake or postgres"`
	Host      string `json:"host" metadata:"host" description:"Warehouse host"`
	Account   string `json:"account" metadata:"account" description:"Snowflake account"`
	Project   string `json:"project" metadata:"project" description:"BigQuery project"`
	Catalog   string `json:"catalog" metadata:"catalog" description:"Databricks catalog"`
	Database  string `json:"database" metadata:"database" description:"Warehouse database"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the source was created"`
}

// ModelFields represents Census dataset metadata fields
// +marmot:metadata
type ModelFields struct {
	DatasetID          string `json:"dataset_id" metadata:"dataset_id" description:"Census dataset ID"`
	ResourceIdentifier string `json:"resource_identifier" metadata:"resource_identifier" description:"Census resource identifier, such as dataset:users"`
	QueryType          string `json:"query_type" metadata:"query_type" description:"How the dataset is defined: sql, model, or dbt for a model built on a dbt project"`
	ModelID            string `json:"model_id" metadata:"model_id" description:"ID of the Census model behind the dataset, for datasets made from models"`
	SourceID           string `json:"source_id" metadata:"source_id" description:"ID of the source the dataset queries"`
	Source             string `json:"source" metadata:"source" description:"Name of the source the dataset queries"`
	SourceType         string `json:"source_type" metadata:"source_type" description:"Type of the source the dataset queries"`
	SQL                string `json:"sql" metadata:"sql" description:"SQL that defines the dataset"`
	CompiledSQL        string `json:"compiled_sql" metadata:"compiled_sql" description:"Compiled SQL of a dataset built on a dbt model"`
	CreatedAt          string `json:"created_at" metadata:"created_at" description:"When the dataset was created"`
}

// SegmentFields represents Census segment metadata fields
// +marmot:metadata
type SegmentFields struct {
	SegmentID          string   `json:"segment_id" metadata:"segment_id" description:"Census segment ID"`
	ResourceIdentifier string   `json:"resource_identifier" metadata:"resource_identifier" description:"Census resource identifier, such as segment:priority-accounts"`
	DatasetID          string   `json:"dataset_id" metadata:"dataset_id" description:"ID of the dataset the segment filters"`
	SourceID           string   `json:"source_id" metadata:"source_id" description:"ID of the source the segment queries"`
	Source             string   `json:"source" metadata:"source" description:"Name of the source the segment queries"`
	SQL                string   `json:"sql" metadata:"sql" description:"SQL Census runs for the segment"`
	Cohorts            []string `json:"cohorts" metadata:"cohorts" description:"Cohorts (experiment groups) of the segment"`
	CreatedAt          string   `json:"created_at" metadata:"created_at" description:"When the segment was created"`
}

// DestinationFields represents Census destination metadata fields
// +marmot:metadata
type DestinationFields struct {
	ActivationID  string `json:"activation_id" metadata:"activation_id" description:"Census activation ID, which names the destination in the API"`
	DestinationID string `json:"destination_id" metadata:"destination_id" description:"ID of the destination connection"`
	Type          string `json:"destination_type" metadata:"destination_type" description:"Destination type, such as salesforce or hubspot"`
	SourceID      string `json:"source_id" metadata:"source_id" description:"ID of the source the destination is paired with"`
	Source        string `json:"source" metadata:"source" description:"Name of the source the destination is paired with"`
	GroupID       string `json:"group_id" metadata:"group_id" description:"Fivetran group the destination belongs to"`
	CreatedAt     string `json:"created_at" metadata:"created_at" description:"When the destination connection was created"`
}

// SyncFields represents Census sync metadata fields
// +marmot:metadata
type SyncFields struct {
	SyncID          string `json:"sync_id" metadata:"sync_id" description:"Census sync ID"`
	ActivationID    string `json:"activation_id" metadata:"activation_id" description:"ID of the activation (destination) the sync writes to"`
	Destination     string `json:"destination" metadata:"destination" description:"Name of the destination the sync writes to"`
	DestinationType string `json:"destination_type" metadata:"destination_type" description:"Type of the destination the sync writes to"`
	SourceKind      string `json:"source_kind" metadata:"source_kind" description:"What the sync reads: table, dataset, model, segment, cohort or topic"`
	Table           string `json:"table" metadata:"table" description:"Catalog, schema and name of the table a table sync reads"`
	DatasetID       string `json:"dataset_id" metadata:"dataset_id" description:"ID of the dataset the sync reads"`
	SegmentID       string `json:"segment_id" metadata:"segment_id" description:"ID of the segment the sync reads"`
	Object          string `json:"object" metadata:"object" description:"Object the sync writes in the destination"`
	Operation       string `json:"operation" metadata:"operation" description:"How the sync writes rows: upsert, update, insert, append or mirror"`
	RunMode         string `json:"run_mode" metadata:"run_mode" description:"Whether the sync runs when triggered or continuously (live)"`
	ScheduleType    string `json:"schedule_type" metadata:"schedule_type" description:"What starts the sync: hourly, daily, weekly, expression, continuous, dbt_cloud, fivetran, sync_sequence, or manual when only a person or the API does"`
	Schedule        string `json:"schedule" metadata:"schedule" description:"Time, cron expression or upstream job of the schedule"`
	Paused          bool   `json:"paused" metadata:"paused" description:"Whether the sync is paused"`
	PrimaryKey      string `json:"primary_key" metadata:"primary_key" description:"Source column the sync matches records on"`
	CreatedAt       string `json:"created_at" metadata:"created_at" description:"When the sync was created"`
}

// ObjectFields represents metadata on an object a Census sync writes in a destination
// +marmot:metadata
type ObjectFields struct {
	ActivationID    string `json:"activation_id" metadata:"activation_id" description:"ID of the activation (destination) holding the object"`
	Destination     string `json:"destination" metadata:"destination" description:"Name of the destination holding the object"`
	DestinationType string `json:"destination_type" metadata:"destination_type" description:"Type of the destination holding the object"`
	Object          string `json:"object" metadata:"object" description:"Full name of the object in the destination"`
}
