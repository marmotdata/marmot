package spanner

import pluginsdk "github.com/marmotdata/plugin-sdk"

// InstanceFields describes the metadata of instance assets.
type InstanceFields struct {
	ProjectID                     string            `json:"project_id" metadata:"project_id" description:"Google Cloud project holding the instance"`
	InstanceID                    string            `json:"instance_id" metadata:"instance_id" description:"Instance ID"`
	DisplayName                   string            `json:"display_name" metadata:"display_name" description:"Instance display name"`
	InstanceConfig                string            `json:"instance_config" metadata:"instance_config" description:"Instance configuration, which sets where replicas run"`
	NodeCount                     int               `json:"node_count" metadata:"node_count" description:"Nodes serving the instance, for an instance without autoscaling"`
	ProcessingUnits               int               `json:"processing_units" metadata:"processing_units" description:"Processing units serving the instance, for an instance without autoscaling"`
	AutoscalingMinNodes           int               `json:"autoscaling_min_nodes" metadata:"autoscaling_min_nodes" description:"Fewest nodes the autoscaler may use"`
	AutoscalingMaxNodes           int               `json:"autoscaling_max_nodes" metadata:"autoscaling_max_nodes" description:"Most nodes the autoscaler may use"`
	AutoscalingMinProcessingUnits int               `json:"autoscaling_min_processing_units" metadata:"autoscaling_min_processing_units" description:"Fewest processing units the autoscaler may use"`
	AutoscalingMaxProcessingUnits int               `json:"autoscaling_max_processing_units" metadata:"autoscaling_max_processing_units" description:"Most processing units the autoscaler may use"`
	State                         string            `json:"state" metadata:"state" description:"Instance state (READY, CREATING)"`
	Edition                       string            `json:"edition" metadata:"edition" description:"Instance edition (STANDARD, ENTERPRISE, ENTERPRISE_PLUS)"`
	Labels                        map[string]string `json:"labels" metadata:"labels" description:"Labels set on the instance"`
	Emulator                      bool              `json:"emulator" metadata:"emulator" description:"Whether the instance was read from an emulator"`
}

// DatabaseFields describes the metadata of database assets.
type DatabaseFields struct {
	ProjectID              string   `json:"project_id" metadata:"project_id" description:"Google Cloud project holding the database"`
	InstanceID             string   `json:"instance_id" metadata:"instance_id" description:"Instance the database belongs to"`
	DatabaseID             string   `json:"database_id" metadata:"database_id" description:"Database ID"`
	Dialect                string   `json:"dialect" metadata:"dialect" description:"SQL dialect (GOOGLE_STANDARD_SQL, POSTGRESQL)"`
	State                  string   `json:"state" metadata:"state" description:"Database state"`
	VersionRetentionPeriod string   `json:"version_retention_period" metadata:"version_retention_period" description:"How long earlier versions of the data are kept for reads and restores"`
	DefaultLeader          string   `json:"default_leader" metadata:"default_leader" description:"Region that leads writes, for a multi-region instance"`
	DropProtection         bool     `json:"drop_protection" metadata:"drop_protection" description:"Whether the database is protected against being dropped"`
	CreateTime             string   `json:"create_time" metadata:"create_time" description:"When the database was created"`
	Encryption             string   `json:"encryption" metadata:"encryption" description:"How the database is encrypted at rest (GOOGLE_DEFAULT_ENCRYPTION, CUSTOMER_MANAGED_ENCRYPTION)"`
	KMSKeyNames            []string `json:"kms_key_names" metadata:"kms_key_names" description:"Cloud KMS keys that encrypt the database"`
}

// TableFields describes the metadata of table and view assets.
type TableFields struct {
	ProjectID         string       `json:"project_id" metadata:"project_id" description:"Google Cloud project holding the table"`
	InstanceID        string       `json:"instance_id" metadata:"instance_id" description:"Instance holding the table"`
	DatabaseID        string       `json:"database_id" metadata:"database_id" description:"Database holding the table"`
	Schema            string       `json:"schema" metadata:"schema" description:"Named schema of the table; absent for the default schema"`
	TableName         string       `json:"table_name" metadata:"table_name" description:"Table or view name"`
	Dialect           string       `json:"dialect" metadata:"dialect" description:"SQL dialect of the database"`
	PrimaryKey        []string     `json:"primary_key" metadata:"primary_key" description:"Primary key columns in key order"`
	ParentTable       string       `json:"parent_table" metadata:"parent_table" description:"Table this table is interleaved in"`
	InterleaveType    string       `json:"interleave_type" metadata:"interleave_type" description:"IN PARENT when rows must have a parent row, IN when they need not"`
	OnDelete          string       `json:"on_delete" metadata:"on_delete" description:"What deleting a parent row does to this table's rows (CASCADE, NO ACTION)"`
	RowDeletionPolicy string       `json:"row_deletion_policy" metadata:"row_deletion_policy" description:"Time to live policy that deletes old rows"`
	Indexes           []IndexField `json:"indexes" metadata:"indexes" description:"Secondary indexes on the table"`
	ForeignKeys       []FKField    `json:"foreign_keys" metadata:"foreign_keys" description:"Foreign keys from the table"`
	SecurityType      string       `json:"security_type" metadata:"security_type" description:"Whose privileges a view runs with (INVOKER, DEFINER)"`
}

// IndexField describes one entry of a table's indexes.
type IndexField struct {
	Name          string   `json:"name" metadata:"name" description:"Index name"`
	Type          string   `json:"type" metadata:"type" description:"Index type, when it is not a plain index (SEARCH, VECTOR)"`
	Columns       []string `json:"columns" metadata:"columns" description:"Key columns in order, with DESC for a descending column"`
	Storing       []string `json:"storing" metadata:"storing" description:"Columns stored in the index without being part of its key"`
	Unique        bool     `json:"unique" metadata:"unique" description:"Whether the index enforces unique keys"`
	NullFiltered  bool     `json:"null_filtered" metadata:"null_filtered" description:"Whether rows with a NULL key are left out of the index"`
	InterleavedIn string   `json:"interleaved_in" metadata:"interleaved_in" description:"Table the index is interleaved in"`
	Filter        string   `json:"filter" metadata:"filter" description:"Condition rows must meet to be indexed"`
}

// FKField describes one entry of a table's foreign keys.
type FKField struct {
	Name              string   `json:"name" metadata:"name" description:"Constraint name"`
	Columns           []string `json:"columns" metadata:"columns" description:"Referencing columns"`
	ReferencedTable   string   `json:"referenced_table" metadata:"referenced_table" description:"Table the key references"`
	ReferencedColumns []string `json:"referenced_columns" metadata:"referenced_columns" description:"Referenced columns, in the same order"`
	OnDelete          string   `json:"on_delete" metadata:"on_delete" description:"What deleting a referenced row does (CASCADE, NO ACTION)"`
	Enforced          bool     `json:"enforced" metadata:"enforced" description:"Whether Spanner enforces the key or only records it"`
}

// ChangeStreamFields describes the metadata of change stream assets.
type ChangeStreamFields struct {
	ProjectID        string              `json:"project_id" metadata:"project_id" description:"Google Cloud project holding the change stream"`
	InstanceID       string              `json:"instance_id" metadata:"instance_id" description:"Instance holding the change stream"`
	DatabaseID       string              `json:"database_id" metadata:"database_id" description:"Database holding the change stream"`
	Schema           string              `json:"schema" metadata:"schema" description:"Named schema of the change stream; absent for the default schema"`
	ChangeStreamName string              `json:"change_stream_name" metadata:"change_stream_name" description:"Change stream name"`
	Dialect          string              `json:"dialect" metadata:"dialect" description:"SQL dialect of the database"`
	AllTables        bool                `json:"all_tables" metadata:"all_tables" description:"Whether the stream watches every table in the database"`
	WatchedTables    []string            `json:"watched_tables" metadata:"watched_tables" description:"Tables the stream names"`
	WatchedColumns   map[string][]string `json:"watched_columns" metadata:"watched_columns" description:"Columns watched, for a table the stream watches only some columns of"`
	Options          map[string]string   `json:"options" metadata:"options" description:"Options set on the stream, such as retention_period and value_capture_type"`
}

// SequenceFields describes the metadata of sequence assets.
type SequenceFields struct {
	ProjectID    string            `json:"project_id" metadata:"project_id" description:"Google Cloud project holding the sequence"`
	InstanceID   string            `json:"instance_id" metadata:"instance_id" description:"Instance holding the sequence"`
	DatabaseID   string            `json:"database_id" metadata:"database_id" description:"Database holding the sequence"`
	Schema       string            `json:"schema" metadata:"schema" description:"Named schema of the sequence; absent for the default schema"`
	SequenceName string            `json:"sequence_name" metadata:"sequence_name" description:"Sequence name"`
	Dialect      string            `json:"dialect" metadata:"dialect" description:"SQL dialect of the database"`
	DataType     string            `json:"data_type" metadata:"data_type" description:"Type of the values the sequence gives"`
	Options      map[string]string `json:"options" metadata:"options" description:"Sequence options, such as sequence_kind and start_with_counter"`
}

func assetSchemas() []pluginsdk.AssetSchema {
	return []pluginsdk.AssetSchema{
		pluginsdk.AssetSchemaOf(InstanceFields{}, typeInstance, "The metadata fields the Spanner plugin emits for instance assets."),
		pluginsdk.AssetSchemaOf(DatabaseFields{}, typeDatabase, "The metadata fields the Spanner plugin emits for database assets."),
		pluginsdk.AssetSchemaOf(TableFields{}, typeTable, "The metadata fields the Spanner plugin emits for table assets."),
		pluginsdk.AssetSchemaOf(TableFields{}, typeView, "The metadata fields the Spanner plugin emits for view assets."),
		pluginsdk.AssetSchemaOf(ChangeStreamFields{}, typeChangeStream, "The metadata fields the Spanner plugin emits for change stream assets."),
		pluginsdk.AssetSchemaOf(SequenceFields{}, typeSequence, "The metadata fields the Spanner plugin emits for sequence assets."),
	}
}
