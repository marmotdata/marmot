package duckdb

// DuckDBFields describes the metadata fields DuckDB emits for table and
// view assets. It is kept as a documentation-only struct so downstream
// tooling can introspect the shape of the metadata map.
type DuckDBFields struct {
	Path       string `json:"path" metadata:"path" description:"Path to the DuckDB database file"`
	Schema     string `json:"schema" metadata:"schema" description:"Schema name"`
	TableName  string `json:"table_name" metadata:"table_name" description:"Table or view name"`
	ObjectType string `json:"object_type" metadata:"object_type" description:"Object type (BASE TABLE, VIEW)"`
	RowCount   int64  `json:"row_count" metadata:"row_count" description:"Estimated row count"`
	Size       int64  `json:"size" metadata:"size" description:"Estimated size in bytes"`
	Comment    string `json:"comment" metadata:"comment" description:"Object comment/description"`
}

// DuckDBColumnFields describes the per-column fields embedded in an
// asset's schema.
type DuckDBColumnFields struct {
	ColumnName    string `json:"column_name" metadata:"column_name" description:"Column name"`
	DataType      string `json:"data_type" metadata:"data_type" description:"Column data type"`
	IsNullable    bool   `json:"is_nullable" metadata:"is_nullable" description:"Whether null values are allowed"`
	ColumnDefault string `json:"column_default" metadata:"column_default" description:"Default value expression"`
}

// DuckDBForeignKeyFields describes one entry of a table's foreign_keys metadata.
type DuckDBForeignKeyFields struct {
	Name              string   `json:"name" metadata:"name" description:"Constraint name"`
	Columns           []string `json:"columns" metadata:"columns" description:"Referencing columns"`
	ReferencedTable   string   `json:"referenced_table" metadata:"referenced_table" description:"Table the key references, with its schema"`
	ReferencedColumns []string `json:"referenced_columns" metadata:"referenced_columns" description:"Referenced columns, in the same order"`
}
