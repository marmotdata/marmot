package airbyte

// WorkspaceFields represents Airbyte workspace metadata fields
// +marmot:metadata
type WorkspaceFields struct {
	WorkspaceID   string `json:"workspace_id" metadata:"workspace_id" description:"Workspace ID"`
	DataResidency string `json:"data_residency" metadata:"data_residency" description:"Region the workspace's data is processed in"`
}

// ConnectorFields represents Airbyte source and destination metadata fields
// +marmot:metadata
type ConnectorFields struct {
	SourceID      string `json:"source_id" metadata:"source_id" description:"Source ID, on a source"`
	DestinationID string `json:"destination_id" metadata:"destination_id" description:"Destination ID, on a destination"`
	ConnectorType string `json:"connector_type" metadata:"connector_type" description:"Connector, such as postgres or snowflake"`
	DefinitionID  string `json:"definition_id" metadata:"definition_id" description:"ID of the connector definition"`
	WorkspaceID   string `json:"workspace_id" metadata:"workspace_id" description:"Workspace the connector belongs to"`
	CreatedAt     string `json:"created_at" metadata:"created_at" description:"When the connector was created in Airbyte"`
}

// ConnectionFields represents Airbyte connection metadata fields
// +marmot:metadata
type ConnectionFields struct {
	ConnectionID          string         `json:"connection_id" metadata:"connection_id" description:"Connection ID"`
	WorkspaceID           string         `json:"workspace_id" metadata:"workspace_id" description:"Workspace the connection belongs to"`
	SourceID              string         `json:"source_id" metadata:"source_id" description:"Source the connection reads from"`
	SourceType            string         `json:"source_type" metadata:"source_type" description:"Connector of the source"`
	DestinationID         string         `json:"destination_id" metadata:"destination_id" description:"Destination the connection writes to"`
	DestinationType       string         `json:"destination_type" metadata:"destination_type" description:"Connector of the destination"`
	Status                string         `json:"status" metadata:"status" description:"Connection status (active, inactive, deprecated, locked)"`
	ScheduleType          string         `json:"schedule_type" metadata:"schedule_type" description:"How syncs are started (manual, cron, basic)"`
	CronExpression        string         `json:"cron_expression" metadata:"cron_expression" description:"Cron expression, for a cron schedule"`
	BasicTiming           string         `json:"basic_timing" metadata:"basic_timing" description:"Interval, for a basic schedule"`
	NamespaceDefinition   string         `json:"namespace_definition" metadata:"namespace_definition" description:"Where streams land in the destination (source, destination, custom_format)"`
	NamespaceFormat       string         `json:"namespace_format" metadata:"namespace_format" description:"Namespace format, for a custom format"`
	Prefix                string         `json:"prefix" metadata:"prefix" description:"Prefix added to each stream's name in the destination"`
	SchemaChangeBehaviour string         `json:"non_breaking_schema_updates_behavior" metadata:"non_breaking_schema_updates_behavior" description:"What Airbyte does when the source schema changes in a non-breaking way"`
	StreamCount           int            `json:"stream_count" metadata:"stream_count" description:"Number of streams the connection syncs"`
	Streams               []StreamFields `json:"streams" metadata:"streams" description:"Streams the connection syncs"`
	AirbyteTags           []string       `json:"airbyte_tags" metadata:"airbyte_tags" description:"Tags the connection carries in Airbyte"`
	CreatedAt             string         `json:"created_at" metadata:"created_at" description:"When the connection was created in Airbyte"`
}

// StreamFields is one stream of a connection.
type StreamFields struct {
	Namespace      string   `json:"namespace,omitempty" description:"Namespace of the stream in the source"`
	Name           string   `json:"name" description:"Stream name in the source"`
	SyncMode       string   `json:"sync_mode,omitempty" description:"How the stream is synced, such as incremental_append"`
	CursorField    []string `json:"cursor_field,omitempty" description:"Path of the field that marks new records"`
	PrimaryKey     []string `json:"primary_key,omitempty" description:"Paths of the primary key fields, each joined with dots"`
	SelectedFields []string `json:"selected_fields,omitempty" description:"Paths of the fields synced, each joined with dots; absent when every field is synced"`
	Mappers        []string `json:"mappers,omitempty" description:"Types of the mappers applied to the stream"`
}
