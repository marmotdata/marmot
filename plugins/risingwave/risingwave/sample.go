package risingwave

import (
	"context"
	"database/sql/driver"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// previewable are the object types whose rows RisingWave stores and can serve. A source or sink stores nothing: reading a source in batch reads the external system, and a sink has no rows at all.
var previewable = map[string]bool{"table": true, "materialized_view": true, "view": true}

// FetchSampleData returns up to 20 rows of a table, materialized view or view, read in a read-only transaction.
func (s *Source) FetchSampleData(ctx context.Context, rawConfig pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]interface{}, error) {
	if a == nil || a.Metadata == nil {
		return nil, nil, fmt.Errorf("asset or asset metadata is nil")
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, nil, err
	}
	database, _ := a.Metadata["database"].(string)
	schema, _ := a.Metadata["schema"].(string)
	table, _ := a.Metadata["table_name"].(string)
	objectType, _ := a.Metadata["object_type"].(string)
	if database == "" || schema == "" || table == "" {
		return nil, nil, fmt.Errorf("the asset's metadata does not name a RisingWave database, schema and object")
	}
	if !previewable[objectType] {
		return nil, nil, fmt.Errorf("a RisingWave %s has no stored rows to preview", objectType)
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := connect(ctx, config, database)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, fmt.Errorf("starting read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	rows, err := tx.Query(ctx, fmt.Sprintf("SELECT * FROM %s LIMIT 20", pgx.Identifier{schema, table}.Sanitize()))
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s.%s: %w", schema, table, err)
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	columns := make([]string, len(fields))
	for i, f := range fields {
		columns[i] = f.Name
	}
	var out [][]interface{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, nil, fmt.Errorf("reading a row of %s.%s: %w", schema, table, err)
		}
		for i, v := range values {
			values[i] = convertValue(v)
		}
		out = append(out, values)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("reading %s.%s: %w", schema, table, err)
	}
	return columns, out, nil
}

// convertValue turns driver types into JSON-friendly values.
func convertValue(val interface{}) interface{} {
	switch v := val.(type) {
	case nil:
		return nil
	case []byte:
		return fmt.Sprintf("\\x%x", v)
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", v[0:4], v[4:6], v[6:8], v[8:10], v[10:16])
	case time.Time:
		return v.Format(time.RFC3339Nano)
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, item := range v {
			out[i] = convertValue(item)
		}
		return out
	case driver.Valuer:
		// Numeric, interval and the like give their text form.
		if out, err := v.Value(); err == nil {
			return convertValue(out)
		}
		return fmt.Sprint(v)
	default:
		return val
	}
}
