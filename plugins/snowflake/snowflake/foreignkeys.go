package snowflake

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

// maxForeignKeys bounds the foreign keys one table's metadata lists.
const maxForeignKeys = 50

// tableKey is one entry of a table's foreign_keys metadata, in the shape every plugin that reads foreign keys uses. ReferencedColumns pair with Columns by position.
type tableKey struct {
	Name              string   `json:"name"`
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns"`
}

// setForeignKeys lists a table's keys in its metadata by name, and how many there are when that is more than it lists.
func setForeignKeys(metadata map[string]any, keys []tableKey) {
	if len(keys) == 0 {
		return
	}
	slices.SortStableFunc(keys, func(a, b tableKey) int { return strings.Compare(a.Name, b.Name) })
	if len(keys) > maxForeignKeys {
		metadata["foreign_key_count"] = len(keys)
		keys = keys[:maxForeignKeys]
	}
	metadata["foreign_keys"] = keys
}

// foreignKeys lists the keys each table of a schema declares, which Snowflake does not enforce. Unlike every other read, one that fails leaves only the keys out, since nothing is withdrawn for want of them.
func (d *discovery) foreignKeys(ctx context.Context, db, schema string) {
	type column struct {
		table, name, column, refTable, refColumn string
		position                                 int64
	}
	var columns []column
	res, err := d.query(ctx, "foreign keys of "+db+"."+schema, statement{SQL: "/* marmot:foreign_keys */ SHOW IMPORTED KEYS IN SCHEMA " + qualified(db, schema)})
	if err == nil {
		err = res.each(func(r row) error {
			ref := r.str("pk_schema_name") + "." + r.str("pk_table_name")
			if other := r.str("pk_database_name"); other != "" && other != db {
				ref = other + "." + ref
			}
			position, _ := r.num("key_sequence")
			columns = append(columns, column{r.str("fk_table_name"), r.str("fk_name"), r.str("fk_column_name"), ref, r.str("pk_column_name"), position})
			return nil
		})
	}
	if err != nil {
		if d.keysErr == nil {
			d.keysErr = err
		}
		return
	}
	slices.SortStableFunc(columns, func(a, b column) int {
		return cmp.Or(strings.Compare(a.table, b.table), strings.Compare(a.name, b.name), cmp.Compare(a.position, b.position))
	})
	keys := map[string][]tableKey{}
	for _, c := range columns {
		own := keys[c.table]
		if n := len(own); n == 0 || own[n-1].Name != c.name {
			own = append(own, tableKey{Name: c.name, ReferencedTable: c.refTable})
		}
		last := &own[len(own)-1]
		last.Columns = append(last.Columns, c.column)
		last.ReferencedColumns = append(last.ReferencedColumns, c.refColumn)
		keys[c.table] = own
	}
	for table, own := range keys {
		if a := d.find(kindTable, objectKey(db, schema, table)); a != nil {
			setForeignKeys(a.Metadata, own)
		}
	}
}
