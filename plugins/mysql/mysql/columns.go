package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// schemaColumn is one information_schema.COLUMNS row, read once per run for both the asset schemas and view lineage.
type schemaColumn struct {
	name          string
	dataType      string
	columnType    string
	nullable      bool
	primaryKey    bool
	columnDefault sql.NullString
	comment       string
	extra         string
}

// fetchColumns reads the columns of every table and view in the database in one query, each table's in ordinal order; information_schema.COLUMNS shows a read-only user every column it can select, and the primary key comes from the index named PRIMARY because COLUMN_KEY also says PRI for a unique NOT NULL key on a table with no primary key.
func (s *Source) fetchColumns(ctx context.Context, dbName string) (map[string][]schemaColumn, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
		SELECT c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE, c.COLUMN_TYPE, c.IS_NULLABLE,
			k.COLUMN_NAME IS NOT NULL AS is_primary_key,
			c.COLUMN_DEFAULT, c.COLUMN_COMMENT, c.EXTRA
		FROM information_schema.COLUMNS c
		LEFT JOIN information_schema.KEY_COLUMN_USAGE k
			ON k.TABLE_SCHEMA = c.TABLE_SCHEMA
			AND k.TABLE_NAME = c.TABLE_NAME
			AND k.COLUMN_NAME = c.COLUMN_NAME
			AND k.CONSTRAINT_NAME = 'PRIMARY'
		WHERE c.TABLE_SCHEMA = ?
		ORDER BY c.TABLE_NAME, c.ORDINAL_POSITION`

	rows, err := s.db.QueryContext(ctx, query, dbName)
	if err != nil {
		return nil, fmt.Errorf("querying columns: %w", err)
	}
	defer rows.Close()

	out := map[string][]schemaColumn{}
	for rows.Next() {
		var (
			table, isNullable string
			comment, extra    sql.NullString
			c                 schemaColumn
		)
		if err := rows.Scan(&table, &c.name, &c.dataType, &c.columnType, &isNullable, &c.primaryKey, &c.columnDefault, &comment, &extra); err != nil {
			log.Warn().Err(err).Msg("scanning column")
			continue
		}
		c.nullable = strings.EqualFold(isNullable, "YES")
		c.comment = comment.String
		c.extra = extra.String
		out[table] = append(out[table], c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating columns: %w", err)
	}
	return out, nil
}

// columnSchema is the schema["columns"] list for one table or view, the same shape the PostgreSQL plugin emits: data_type is the full column type, column_default appears only when the column has one, comment only when it is not empty and generated only on a generated column.
func columnSchema(cols []schemaColumn) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(cols))
	for _, c := range cols {
		column := map[string]interface{}{
			"column_name":    c.name,
			"data_type":      c.columnType,
			"is_nullable":    c.nullable,
			"is_primary_key": c.primaryKey,
		}
		if c.hasDefault() {
			column["column_default"] = c.columnDefault.String
		}
		if c.comment != "" {
			column["comment"] = c.comment
		}
		if kind := c.generated(); kind != "" {
			column["generated"] = kind
		}
		out = append(out, column)
	}
	return out
}

// hasDefault reports whether the column has a default: MySQL gives SQL NULL when it has none, while MariaDB 10.2.7 and later gives the unquoted text NULL for a nullable column with none and quotes its string literals, so that text means no default there.
func (c schemaColumn) hasDefault() bool {
	if !c.columnDefault.Valid {
		return false
	}
	return !(c.nullable && c.columnDefault.String == "NULL")
}

// generated is "virtual" or "stored" for a generated column, from EXTRA (MariaDB before 10.2 says PERSISTENT for stored), and empty for any other column.
func (c schemaColumn) generated() string {
	extra := strings.ToUpper(c.extra)
	switch {
	case strings.Contains(extra, "VIRTUAL GENERATED"):
		return "virtual"
	case strings.Contains(extra, "STORED GENERATED"), strings.Contains(extra, "PERSISTENT GENERATED"):
		return "stored"
	}
	return ""
}

// attachColumns sets the schema of every discovered table and view that has columns.
func attachColumns(assets []pluginsdk.Asset, columns map[string][]schemaColumn) {
	for i := range assets {
		if assets[i].Type != "Table" && assets[i].Type != "View" {
			continue
		}
		name, _ := assets[i].Metadata["table_name"].(string)
		cols, ok := columns[name]
		if !ok {
			continue
		}
		if err := pluginsdk.SetColumns(&assets[i], columnSchema(cols)); err != nil {
			log.Warn().Err(err).Str("table", name).Msg("Failed to set columns")
		}
	}
}

// lineageColumns gives the view lineage parser each table's column names and base types.
func lineageColumns(columns map[string][]schemaColumn) map[string][]tableColumn {
	out := make(map[string][]tableColumn, len(columns))
	for table, cols := range columns {
		for _, c := range cols {
			out[table] = append(out[table], tableColumn{c.name, c.dataType})
		}
	}
	return out
}
