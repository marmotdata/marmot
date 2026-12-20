package risingwave

// RelationFields are the fields of a RisingWave table, materialized view, view, index, source or sink
// +marmot:metadata
type RelationFields struct {
	Host                string            `json:"host" metadata:"host" description:"RisingWave frontend hostname"`
	Port                int               `json:"port" metadata:"port" description:"RisingWave frontend port"`
	Database            string            `json:"database" metadata:"database" description:"Database name"`
	Schema              string            `json:"schema" metadata:"schema" description:"Schema name"`
	TableName           string            `json:"table_name" metadata:"table_name" description:"Object name"`
	ObjectType          string            `json:"object_type" metadata:"object_type" description:"table, materialized_view, view, index, source or sink"`
	Owner               string            `json:"owner" metadata:"owner" description:"Object owner"`
	Comment             string            `json:"comment" metadata:"comment" description:"Object comment"`
	Definition          string            `json:"definition" metadata:"definition" description:"SQL that defines a materialized view, view or index"`
	AppendOnly          bool              `json:"append_only" metadata:"append_only" description:"Whether a table or materialized view only ever receives inserts"`
	Connector           string            `json:"connector" metadata:"connector" description:"Connector a source, sink or connector table uses, such as kafka or postgres"`
	Format              string            `json:"format" metadata:"format" description:"Data format of a source, such as plain or upsert"`
	RowEncode           string            `json:"row_encode" metadata:"row_encode" description:"Row encoding of a source, such as json or avro"`
	Shared              bool              `json:"shared" metadata:"shared" description:"Whether a source is shared by every streaming job that reads it"`
	SinkType            string            `json:"sink_type" metadata:"sink_type" description:"How a sink writes: append_only, force_append_only or upsert"`
	TargetTable         string            `json:"target_table" metadata:"target_table" description:"RisingWave table a sink writes into"`
	ConnectorProperties map[string]string `json:"connector_properties" metadata:"connector_properties" description:"WITH properties that say where a source reads or a sink writes, such as topic or table; credentials are never recorded"`
}

// ColumnFields are the fields of a RisingWave column
// +marmot:metadata
type ColumnFields struct {
	ColumnName   string `json:"column_name" metadata:"column_name" description:"Column name"`
	DataType     string `json:"data_type" metadata:"data_type" description:"Data type"`
	IsNullable   bool   `json:"is_nullable" metadata:"is_nullable" description:"Whether null values are allowed"`
	IsPrimaryKey bool   `json:"is_primary_key" metadata:"is_primary_key" description:"Whether the column is part of the primary key"`
	Comment      string `json:"comment" metadata:"comment" description:"Column comment"`
}

// DatabaseFields are the fields of a RisingWave database
// +marmot:metadata
type DatabaseFields struct {
	Host                string `json:"host" metadata:"host" description:"RisingWave frontend hostname"`
	Port                int    `json:"port" metadata:"port" description:"RisingWave frontend port"`
	Database            string `json:"database" metadata:"database" description:"Database name"`
	Owner               string `json:"owner" metadata:"owner" description:"Database owner"`
	ResourceGroup       string `json:"resource_group" metadata:"resource_group" description:"Resource group the database's streaming jobs run in"`
	BarrierIntervalMs   int64  `json:"barrier_interval_ms" metadata:"barrier_interval_ms" description:"Barrier interval set on the database, in milliseconds"`
	CheckpointFrequency int64  `json:"checkpoint_frequency" metadata:"checkpoint_frequency" description:"Barriers per checkpoint set on the database"`
}

// FunctionFields are the fields of a RisingWave user-defined function
// +marmot:metadata
type FunctionFields struct {
	Database     string `json:"database" metadata:"database" description:"Database name"`
	Schema       string `json:"schema" metadata:"schema" description:"Schema name"`
	FunctionName string `json:"function_name" metadata:"function_name" description:"Function name"`
	Signature    string `json:"signature" metadata:"signature" description:"Name and argument types"`
	Language     string `json:"language" metadata:"language" description:"Language the function is written in"`
	Kind         string `json:"kind" metadata:"kind" description:"scalar, table or aggregate"`
	ReturnType   string `json:"return_type" metadata:"return_type" description:"Type the function returns"`
	Owner        string `json:"owner" metadata:"owner" description:"Function owner"`
	Link         string `json:"link" metadata:"link" description:"Address of an external function server"`
}
