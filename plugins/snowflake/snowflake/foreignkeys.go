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
		// nth tells keys of one name and referenced table apart: a position that comes again belongs to another key.
		nth int
	}
	var columns []column
	seen := map[column]int{}
	res, err := d.query(ctx, "foreign keys of "+db+"."+schema, statement{SQL: "/* marmot:foreign_keys */ SHOW IMPORTED KEYS IN SCHEMA " + qualified(db, schema)})
	if err == nil {
		err = res.each(func(r row) error {
			if r.str("pk_table_name") == "" {
				return nil
			}
			ref := r.str("pk_schema_name") + "." + r.str("pk_table_name")
			if other := r.str("pk_database_name"); other != "" && other != db {
				ref = other + "." + ref
			}
			position, _ := r.num("key_sequence")
			c := column{table: r.str("fk_table_name"), name: r.str("fk_name"), refTable: ref, position: position}
			seen[c]++
			c.nth, c.column, c.refColumn = seen[c], r.str("fk_column_name"), r.str("pk_column_name")
			columns = append(columns, c)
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
		return cmp.Or(strings.Compare(a.table, b.table), strings.Compare(a.name, b.name), strings.Compare(a.refTable, b.refTable), cmp.Compare(a.nth, b.nth), cmp.Compare(a.position, b.position))
	})
	keys := map[string][]tableKey{}
	for i, c := range columns {
		own := keys[c.table]
		if len(own) == 0 || columns[i-1].name != c.name || columns[i-1].refTable != c.refTable || columns[i-1].nth != c.nth {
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
