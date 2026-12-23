package redshift

import (
	"context"
	"fmt"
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

// foreignKeys lists the keys each table of database declares. Redshift does not enforce them. Unlike every other read, one that fails leaves only the keys out, since nothing is withdrawn for want of them.
func (d *discovery) foreignKeys(ctx context.Context, database string, objects map[objectKey]*object) {
	res, err := d.run.query(ctx, database, sqlForeignKeys, nil, 0)
	if err != nil {
		if d.keysErr == nil {
			d.keysErr = fmt.Errorf("database %s: %w", database, err)
		}
		return
	}
	keys := map[objectKey][]tableKey{}
	for _, r := range res.rows {
		r := row(r)
		table, name := objectKey{database, r.str(0), r.str(1)}, r.str(2)
		own := keys[table]
		if n := len(own); n == 0 || own[n-1].Name != name {
			own = append(own, tableKey{Name: name, ReferencedTable: r.str(4) + "." + r.str(5)})
		}
		last := &own[len(own)-1]
		last.Columns = append(last.Columns, r.str(3))
		last.ReferencedColumns = append(last.ReferencedColumns, r.str(6))
		keys[table] = own
	}
	for table, own := range keys {
		if o := objects[table]; o != nil {
			setForeignKeys(o.metadata, own)
		}
	}
}
