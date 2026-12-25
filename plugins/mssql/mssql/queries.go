package mssql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	mssqldb "github.com/microsoft/go-mssqldb"
)

// queryTimeout caps a single catalog query, so one slow view or a blocked
// system table cannot stall the whole run.
const queryTimeout = 30 * time.Second

// serverInfo is what the instance reports about itself. It is copied onto
// every database asset so a reader can tell which server an asset came from.
type serverInfo struct {
	ProductVersion string
	Edition        string
	// EngineEdition is the only reliable way to tell an Azure SQL Database
	// apart from a Managed Instance or a box install: 5 is Azure SQL
	// Database, 8 is Managed Instance, 9 is Azure SQL Edge.
	EngineEdition int
}

// databaseInfo is one row of sys.databases.
type databaseInfo struct {
	Name          string
	DatabaseID    int
	CreateDate    time.Time
	Collation     string
	State         string
	RecoveryModel string
	Owner         string
	// CanOpen is false for a database that is offline or restoring and for one the login has no rights to.
	CanOpen bool
}

// schemaInfo is one schema, with its owner and MS_Description if it has one.
type schemaInfo struct {
	Name    string
	Owner   string
	Comment string
}

// objectInfo is one table or view.
type objectInfo struct {
	Schema     string
	Name       string
	TypeDesc   string
	CreateDate time.Time
	ModifyDate time.Time
	Comment    string
}

// columnInfo is one column, with the SQL Server extras that do not fit
// pluginsdk.Column.
type columnInfo struct {
	Schema             string
	Object             string
	Name               string
	TypeName           string
	MaxLength          int64
	Precision          int
	Scale              int
	Nullable           bool
	ColumnID           int
	ComputedDefinition string
	IsPersisted        bool
	IsIdentity         bool
	IdentitySeed       int64
	IdentityIncrement  int64
	Comment            string
	DefaultDefinition  string
	Collation          string
}

// foreignKeyInfo is one column pair of one foreign key constraint.
type foreignKeyInfo struct {
	Name         string
	Schema       string
	Table        string
	Column       string
	TargetSchema string
	TargetTable  string
	TargetColumn string
	DeleteAction string
	UpdateAction string
}

// routineInfo is one stored procedure or function.
type routineInfo struct {
	Schema      string
	Name        string
	TypeDesc    string
	CreateDate  time.Time
	ModifyDate  time.Time
	Definition  string
	IsEncrypted bool
}

// tableStats is the row count and on-disk size of one table.
type tableStats struct {
	Schema    string
	Table     string
	RowCount  int64
	SizeBytes int64
}

func (s *Source) queryServerInfo(ctx context.Context) (serverInfo, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	var info serverInfo
	row := s.db.QueryRowContext(queryCtx, `
		SELECT CAST(SERVERPROPERTY('ProductVersion') AS NVARCHAR(128)) AS product_version,
		       CAST(SERVERPROPERTY('Edition') AS NVARCHAR(128)) AS edition,
		       CAST(SERVERPROPERTY('EngineEdition') AS INT) AS engine_edition`)

	var productVersion, edition sql.NullString
	var engineEdition sql.NullInt64
	if err := row.Scan(&productVersion, &edition, &engineEdition); err != nil {
		return info, fmt.Errorf("querying server properties: %w", err)
	}

	info.ProductVersion = productVersion.String
	info.Edition = edition.String
	info.EngineEdition = int(engineEdition.Int64)
	return info, nil
}

// queryDatabases lists the databases of the instance and says which of them
// this login can open.
func (s *Source) queryDatabases(ctx context.Context) ([]databaseInfo, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT d.name, d.database_id, d.create_date, d.collation_name,
		       d.state_desc, d.recovery_model_desc, SUSER_SNAME(d.owner_sid) AS owner,
		       CASE WHEN d.state = 0 AND HAS_DBACCESS(d.name) = 1 THEN 1 ELSE 0 END AS can_open
		FROM sys.databases d
		ORDER BY d.name`)
	if err != nil {
		return nil, fmt.Errorf("querying databases: %w", err)
	}
	defer rows.Close()

	var databases []databaseInfo
	for rows.Next() {
		var (
			info                              databaseInfo
			collation, state, recovery, owner sql.NullString
		)
		if err := rows.Scan(&info.Name, &info.DatabaseID, &info.CreateDate,
			&collation, &state, &recovery, &owner, &info.CanOpen); err != nil {
			return nil, fmt.Errorf("scanning database row: %w", err)
		}
		info.Collation = collation.String
		info.State = state.String
		info.RecoveryModel = recovery.String
		info.Owner = owner.String
		databases = append(databases, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating database rows: %w", err)
	}
	return databases, nil
}

func (s *Source) querySchemas(ctx context.Context) ([]schemaInfo, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS schema_name, p.name AS owner, ep.value AS comment
		FROM sys.schemas s
		LEFT JOIN sys.database_principals p ON p.principal_id = s.principal_id
		LEFT JOIN sys.extended_properties ep
		       ON ep.major_id = s.schema_id AND ep.minor_id = 0
		      AND ep.class = 3 AND ep.name = 'MS_Description'
		ORDER BY s.name`)
	if err != nil {
		return nil, fmt.Errorf("querying schemas: %w", err)
	}
	defer rows.Close()

	var schemas []schemaInfo
	for rows.Next() {
		var (
			info    schemaInfo
			owner   sql.NullString
			comment any
		)
		if err := rows.Scan(&info.Name, &owner, &comment); err != nil {
			return nil, fmt.Errorf("scanning schema row: %w", err)
		}
		info.Owner = owner.String
		info.Comment = sqlVariantString(comment)
		schemas = append(schemas, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating schema rows: %w", err)
	}
	return schemas, nil
}

// queryObjects lists the user tables and views of the connected database.
// is_ms_shipped keeps out the objects SQL Server installs itself.
func (s *Source) queryObjects(ctx context.Context) ([]objectInfo, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS schema_name, o.name AS object_name, o.type_desc,
		       o.create_date, o.modify_date, ep.value AS comment
		FROM sys.objects o
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		LEFT JOIN sys.extended_properties ep
		       ON ep.major_id = o.object_id AND ep.minor_id = 0
		      AND ep.class = 1 AND ep.name = 'MS_Description'
		WHERE o.type IN ('U', 'V') AND o.is_ms_shipped = 0
		ORDER BY s.name, o.name`)
	if err != nil {
		return nil, fmt.Errorf("querying objects: %w", err)
	}
	defer rows.Close()

	var objects []objectInfo
	for rows.Next() {
		var (
			info    objectInfo
			comment any
		)
		if err := rows.Scan(&info.Schema, &info.Name, &info.TypeDesc,
			&info.CreateDate, &info.ModifyDate, &comment); err != nil {
			return nil, fmt.Errorf("scanning object row: %w", err)
		}
		info.Comment = sqlVariantString(comment)
		objects = append(objects, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating object rows: %w", err)
	}
	return objects, nil
}

// queryViewDefinitions returns each view's SQL text, keyed by "schema.view".
func (s *Source) queryViewDefinitions(ctx context.Context) (map[string]string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS schema_name, v.name AS view_name, m.definition
		FROM sys.sql_modules m
		JOIN sys.views v ON v.object_id = m.object_id
		JOIN sys.schemas s ON s.schema_id = v.schema_id
		WHERE v.is_ms_shipped = 0`)
	if err != nil {
		return nil, fmt.Errorf("querying view definitions: %w", err)
	}
	defer rows.Close()

	definitions := make(map[string]string)
	for rows.Next() {
		var schemaName, viewName string
		var definition sql.NullString
		if err := rows.Scan(&schemaName, &viewName, &definition); err != nil {
			return nil, fmt.Errorf("scanning view definition row: %w", err)
		}
		if definition.Valid {
			definitions[schemaName+"."+viewName] = definition.String
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating view definition rows: %w", err)
	}
	return definitions, nil
}

// queryColumns reads every column of every user table and view in one pass.
func (s *Source) queryColumns(ctx context.Context) ([]columnInfo, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS schema_name, o.name AS object_name, c.name AS column_name,
		       t.name AS type_name, c.max_length, c.precision, c.scale,
		       c.is_nullable, c.column_id,
		       cc.definition AS computed_definition, cc.is_persisted,
		       ic.seed_value, ic.increment_value,
		       ep.value AS comment, dc.definition AS default_definition,
		       c.collation_name
		FROM sys.columns c
		JOIN sys.objects o ON o.object_id = c.object_id
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		JOIN sys.types t ON t.user_type_id = c.user_type_id
		LEFT JOIN sys.computed_columns cc
		       ON cc.object_id = c.object_id AND cc.column_id = c.column_id
		LEFT JOIN sys.identity_columns ic
		       ON ic.object_id = c.object_id AND ic.column_id = c.column_id
		LEFT JOIN sys.extended_properties ep
		       ON ep.major_id = c.object_id AND ep.minor_id = c.column_id
		      AND ep.class = 1 AND ep.name = 'MS_Description'
		LEFT JOIN sys.default_constraints dc ON dc.object_id = c.default_object_id
		WHERE o.type IN ('U', 'V') AND o.is_ms_shipped = 0
		ORDER BY s.name, o.name, c.column_id`)
	if err != nil {
		return nil, fmt.Errorf("querying columns: %w", err)
	}
	defer rows.Close()

	var columns []columnInfo
	for rows.Next() {
		var (
			info                            columnInfo
			computed, defaultDef, collation sql.NullString
			persisted                       sql.NullBool
			seed, increment, comment        any
			maxLength                       int64
			precision, scale                int
		)
		if err := rows.Scan(&info.Schema, &info.Object, &info.Name, &info.TypeName,
			&maxLength, &precision, &scale, &info.Nullable, &info.ColumnID,
			&computed, &persisted, &seed, &increment, &comment, &defaultDef,
			&collation); err != nil {
			return nil, fmt.Errorf("scanning column row: %w", err)
		}

		info.MaxLength = maxLength
		info.Precision = precision
		info.Scale = scale
		info.ComputedDefinition = computed.String
		info.IsPersisted = persisted.Bool
		info.Comment = sqlVariantString(comment)
		info.DefaultDefinition = defaultDef.String
		info.Collation = collation.String

		// A row in sys.identity_columns is what makes a column an identity;
		// the seed is the useful part of it.
		if seedValue, ok := sqlVariantInt(seed); ok {
			info.IsIdentity = true
			info.IdentitySeed = seedValue
		}
		if incrementValue, ok := sqlVariantInt(increment); ok {
			info.IsIdentity = true
			info.IdentityIncrement = incrementValue
		}

		columns = append(columns, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating column rows: %w", err)
	}
	return columns, nil
}

// queryPrimaryKeyColumns returns the columns covered by a primary key,
// keyed by "schema.object.column".
func (s *Source) queryPrimaryKeyColumns(ctx context.Context) (map[string]bool, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS schema_name, o.name AS object_name, c.name AS column_name
		FROM sys.key_constraints kc
		JOIN sys.objects o ON o.object_id = kc.parent_object_id
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		JOIN sys.indexes i
		  ON i.object_id = kc.parent_object_id AND i.index_id = kc.unique_index_id
		JOIN sys.index_columns ixc
		  ON ixc.object_id = i.object_id AND ixc.index_id = i.index_id
		JOIN sys.columns c
		  ON c.object_id = ixc.object_id AND c.column_id = ixc.column_id
		WHERE kc.type = 'PK' AND o.is_ms_shipped = 0`)
	if err != nil {
		return nil, fmt.Errorf("querying primary keys: %w", err)
	}
	defer rows.Close()

	keys := make(map[string]bool)
	for rows.Next() {
		var schemaName, objectName, columnName string
		if err := rows.Scan(&schemaName, &objectName, &columnName); err != nil {
			return nil, fmt.Errorf("scanning primary key row: %w", err)
		}
		keys[schemaName+"."+objectName+"."+columnName] = true
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating primary key rows: %w", err)
	}
	return keys, nil
}

func (s *Source) queryForeignKeys(ctx context.Context) ([]foreignKeyInfo, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT fk.name AS constraint_name,
		       OBJECT_SCHEMA_NAME(fk.parent_object_id) AS source_schema,
		       OBJECT_NAME(fk.parent_object_id) AS source_table,
		       pc.name AS source_column,
		       OBJECT_SCHEMA_NAME(fk.referenced_object_id) AS target_schema,
		       OBJECT_NAME(fk.referenced_object_id) AS target_table,
		       rc.name AS target_column,
		       fk.delete_referential_action_desc,
		       fk.update_referential_action_desc
		FROM sys.foreign_keys fk
		JOIN sys.foreign_key_columns fkc ON fkc.constraint_object_id = fk.object_id
		JOIN sys.columns pc
		  ON pc.object_id = fkc.parent_object_id AND pc.column_id = fkc.parent_column_id
		JOIN sys.columns rc
		  ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id
		WHERE fk.is_ms_shipped = 0
		ORDER BY fk.name, fkc.constraint_column_id`)
	if err != nil {
		return nil, fmt.Errorf("querying foreign keys: %w", err)
	}
	defer rows.Close()

	var keys []foreignKeyInfo
	for rows.Next() {
		var (
			info                       foreignKeyInfo
			deleteAction, updateAction sql.NullString
		)
		if err := rows.Scan(&info.Name, &info.Schema, &info.Table, &info.Column,
			&info.TargetSchema, &info.TargetTable, &info.TargetColumn,
			&deleteAction, &updateAction); err != nil {
			return nil, fmt.Errorf("scanning foreign key row: %w", err)
		}
		info.DeleteAction = deleteAction.String
		info.UpdateAction = updateAction.String
		keys = append(keys, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating foreign key rows: %w", err)
	}
	return keys, nil
}

func (s *Source) queryRoutines(ctx context.Context) ([]routineInfo, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS schema_name, o.name AS object_name, o.type_desc,
		       o.create_date, o.modify_date, m.definition,
		       OBJECTPROPERTY(o.object_id, 'IsEncrypted') AS is_encrypted
		FROM sys.objects o
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		LEFT JOIN sys.sql_modules m ON m.object_id = o.object_id
		WHERE o.type IN ('P', 'FN', 'IF', 'TF') AND o.is_ms_shipped = 0
		ORDER BY s.name, o.name`)
	if err != nil {
		return nil, fmt.Errorf("querying routines: %w", err)
	}
	defer rows.Close()

	var routines []routineInfo
	for rows.Next() {
		var (
			info       routineInfo
			definition sql.NullString
			encrypted  sql.NullInt64
		)
		if err := rows.Scan(&info.Schema, &info.Name, &info.TypeDesc,
			&info.CreateDate, &info.ModifyDate, &definition, &encrypted); err != nil {
			return nil, fmt.Errorf("scanning routine row: %w", err)
		}
		info.Definition = definition.String
		info.IsEncrypted = encrypted.Int64 == 1
		routines = append(routines, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating routine rows: %w", err)
	}
	return routines, nil
}

// queryTableStats reads row counts and on-disk sizes from the allocation
// metadata, which costs nothing compared to counting rows.
//
// The two totals are computed in separate subqueries on purpose. A table with
// a MAX or large column has several allocation units per partition, so joining
// partitions to allocation units in one query would count its rows once per
// unit.
func (s *Source) queryTableStats(ctx context.Context) ([]tableStats, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS schema_name, o.name AS object_name,
		       rc.row_count, sz.size_bytes
		FROM sys.objects o
		JOIN sys.schemas s ON s.schema_id = o.schema_id
		CROSS APPLY (
		    SELECT SUM(p.rows) AS row_count
		    FROM sys.partitions p
		    WHERE p.object_id = o.object_id AND p.index_id IN (0, 1)
		) rc
		CROSS APPLY (
		    SELECT SUM(a.total_pages) * 8 * 1024 AS size_bytes
		    FROM sys.partitions p
		    JOIN sys.allocation_units a ON a.container_id = p.partition_id
		    WHERE p.object_id = o.object_id AND p.index_id IN (0, 1)
		) sz
		WHERE o.type = 'U' AND o.is_ms_shipped = 0`)
	if err != nil {
		return nil, fmt.Errorf("querying table statistics: %w", err)
	}
	defer rows.Close()

	var stats []tableStats
	for rows.Next() {
		var (
			info                tableStats
			rowCount, sizeBytes sql.NullInt64
		)
		if err := rows.Scan(&info.Schema, &info.Table, &rowCount, &sizeBytes); err != nil {
			return nil, fmt.Errorf("scanning table statistics row: %w", err)
		}
		info.RowCount = rowCount.Int64
		info.SizeBytes = sizeBytes.Int64
		stats = append(stats, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating table statistics rows: %w", err)
	}
	return stats, nil
}

// queryViewDependencies reads the server's own record of what each view
// references, keyed by "schema.view", each reference as a qualified
// "database.schema.object" name. SQL Server resolves the names when the view
// is created, so three-part names into other databases are included, and a
// name inside a comment or string never is. A reference written without a
// schema has none recorded; it gets the view's own schema, and resolution
// falls back to dbo. References through a linked server are left out.
func (s *Source) queryViewDependencies(ctx context.Context, databaseName string) (map[string][]string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT s.name AS view_schema, v.name AS view_name,
		       d.referenced_database_name,
		       COALESCE(OBJECT_SCHEMA_NAME(d.referenced_id), d.referenced_schema_name) AS referenced_schema,
		       d.referenced_entity_name
		FROM sys.views v
		JOIN sys.schemas s ON s.schema_id = v.schema_id
		LEFT JOIN sys.sql_expression_dependencies d
		       ON d.referencing_id = v.object_id AND d.referenced_class = 1
		      AND d.referenced_server_name IS NULL
		WHERE v.is_ms_shipped = 0
		ORDER BY s.name, v.name`)
	if err != nil {
		return nil, fmt.Errorf("querying view dependencies: %w", err)
	}
	defer rows.Close()

	dependencies := make(map[string][]string)
	for rows.Next() {
		var viewSchema, viewName string
		var database, schema, entity sql.NullString
		if err := rows.Scan(&viewSchema, &viewName, &database, &schema, &entity); err != nil {
			return nil, fmt.Errorf("scanning view dependency row: %w", err)
		}
		key := viewSchema + "." + viewName
		// A view with no references still gets an entry, so its definition is not scanned for names the server has already ruled out.
		if _, ok := dependencies[key]; !ok {
			dependencies[key] = []string{}
		}
		if !entity.Valid {
			continue
		}
		dependencies[key] = append(dependencies[key], referenceName(databaseName, viewSchema, database, schema, entity.String))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating view dependency rows: %w", err)
	}
	return dependencies, nil
}

// referenceName fills the parts a dependency row leaves empty from the referencing object's own database and schema.
func referenceName(databaseName, ownSchema string, database, schema sql.NullString, entity string) string {
	db, sc := databaseName, ownSchema
	if database.Valid && database.String != "" {
		db = database.String
	}
	if schema.Valid && schema.String != "" {
		sc = schema.String
	}
	return qualifiedName(db, sc, entity)
}

// errIncompleteDependencies is SQL Server's error 2020, raised after the rows when a module references an object that does not exist, such as a temporary table or a table dropped since. The rows it did return are still right.
const errIncompleteDependencies = 2020

// queryRoutineReferences asks SQL Server which objects one routine's body
// reads and which it writes, each as a qualified name. The server parses the
// body itself, so a name in a comment or a string never counts. Only the row
// for the whole object is read: an UPDATE also marks the columns its WHERE
// clause reads as selected, which would make every routine that changes a
// table read it too.
func (s *Source) queryRoutineReferences(ctx context.Context, databaseName, schemaName, routineName string) (reads, writes []string, err error) {
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, `
		SELECT referenced_database_name, referenced_schema_name, referenced_entity_name,
		       CAST(MAX(CASE WHEN is_selected = 1 OR is_select_all = 1 THEN 1 ELSE 0 END) AS BIT) AS reads,
		       CAST(MAX(CASE WHEN is_updated = 1 OR is_insert_all = 1 THEN 1 ELSE 0 END) AS BIT) AS writes
		FROM sys.dm_sql_referenced_entities(@p1, 'OBJECT')
		WHERE referenced_class = 1 AND referenced_server_name IS NULL AND referenced_minor_id = 0
		GROUP BY referenced_database_name, referenced_schema_name, referenced_entity_name`,
		quoteIdent(schemaName)+"."+quoteIdent(routineName))
	if err != nil {
		return nil, nil, fmt.Errorf("querying referenced entities: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var database, schema sql.NullString
		var entity string
		var read, write bool
		if err := rows.Scan(&database, &schema, &entity, &read, &write); err != nil {
			return nil, nil, fmt.Errorf("scanning referenced entity row: %w", err)
		}
		name := referenceName(databaseName, schemaName, database, schema, entity)
		if read {
			reads = append(reads, name)
		}
		if write {
			writes = append(writes, name)
		}
	}
	if err := rows.Err(); err != nil {
		var sqlErr mssqldb.Error
		if errors.As(err, &sqlErr) && sqlErr.Number == errIncompleteDependencies {
			return reads, writes, nil
		}
		return nil, nil, fmt.Errorf("iterating referenced entity rows: %w", err)
	}
	return reads, writes, nil
}
