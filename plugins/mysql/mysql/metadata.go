package mysql

// MySQLFields represents MySQL-specific metadata fields
// +marmot:metadata
type MySQLFields struct {
	Host        string `json:"host" metadata:"host" description:"MySQL server hostname"`
	Port        int    `json:"port" metadata:"port" description:"MySQL server port"`
	Database    string `json:"database" metadata:"database" description:"Database name"`
	Schema      string `json:"schema" metadata:"schema" description:"Schema name"`
	TableName   string `json:"table_name" metadata:"table_name" description:"Object name"`
	ObjectType  string `json:"object_type" metadata:"object_type" description:"Object type (table, view)"`
	Engine      string `json:"engine" metadata:"engine" description:"Storage engine"`
	Collation   string `json:"collation" metadata:"collation" description:"Table collation"`
	RowCount    int64  `json:"row_count" metadata:"row_count" description:"Approximate row count"`
	DataLength  int64  `json:"data_length" metadata:"data_length" description:"Data size in bytes"`
	IndexLength int64  `json:"index_length" metadata:"index_length" description:"Index size in bytes"`
	Created     string `json:"created" metadata:"created" description:"Creation timestamp"`
	Updated     string `json:"updated" metadata:"updated" description:"Last update timestamp"`
	Comment     string `json:"comment" metadata:"comment" description:"Object comment/description"`
	Charset     string `json:"charset" metadata:"charset" description:"Character set"`
	Version     string `json:"version" metadata:"version" description:"MySQL version"`
}

// MySQLColumnFields are the keys of each entry in a table's or view's schema columns
// +marmot:metadata
type MySQLColumnFields struct {
	ColumnName    string `json:"column_name" metadata:"column_name" description:"Column name"`
	DataType      string `json:"data_type" metadata:"data_type" description:"Full column type, such as varchar(255) or decimal(10,2)"`
	IsNullable    bool   `json:"is_nullable" metadata:"is_nullable" description:"Whether null values are allowed"`
	IsPrimaryKey  bool   `json:"is_primary_key" metadata:"is_primary_key" description:"Whether the column is part of the primary key"`
	ColumnDefault string `json:"column_default,omitempty" metadata:"column_default" description:"Default value or expression, only when the column has one"`
	Comment       string `json:"comment,omitempty" metadata:"comment" description:"Column comment, only when set"`
	Generated     string `json:"generated,omitempty" metadata:"generated" description:"virtual or stored, only on a generated column"`
}

// MySQLForeignKeyFields represents MySQL foreign key relationship fields
// +marmot:metadata
type MySQLForeignKeyFields struct {
	ConstraintName string `json:"constraint_name" metadata:"constraint_name" description:"Foreign key constraint name"`
	SourceSchema   string `json:"source_schema" metadata:"source_schema" description:"Schema of the referencing table"`
	SourceTable    string `json:"source_table" metadata:"source_table" description:"Name of the referencing table"`
	SourceColumn   string `json:"source_column" metadata:"source_column" description:"Column in the referencing table"`
	TargetSchema   string `json:"target_schema" metadata:"target_schema" description:"Schema of the referenced table"`
	TargetTable    string `json:"target_table" metadata:"target_table" description:"Name of the referenced table"`
	TargetColumn   string `json:"target_column" metadata:"target_column" description:"Column in the referenced table"`
	UpdateRule     string `json:"update_rule" metadata:"update_rule" description:"Update rule (CASCADE, RESTRICT, etc.)"`
	DeleteRule     string `json:"delete_rule" metadata:"delete_rule" description:"Delete rule (CASCADE, RESTRICT, etc.)"`
}
