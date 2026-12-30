package hive

import (
	"cmp"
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

// tableKeys groups the key columns of a table in database into its keys. A referenced table in another database is named with it.
func tableKeys(columns []foreignKey, database string) []tableKey {
	columns = slices.Clone(columns)
	slices.SortStableFunc(columns, func(a, b foreignKey) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), a.Position-b.Position)
	})
	var keys []tableKey
	for _, c := range columns {
		if len(keys) == 0 || keys[len(keys)-1].Name != c.Name {
			table := c.ParentTable
			if parent, name, ok := strings.Cut(table, "."); ok && strings.EqualFold(parent, database) {
				table = name
			}
			keys = append(keys, tableKey{Name: c.Name, ReferencedTable: table})
		}
		last := &keys[len(keys)-1]
		last.Columns = append(last.Columns, c.Column)
		last.ReferencedColumns = append(last.ReferencedColumns, c.ParentColumn)
	}
	return slices.DeleteFunc(keys, func(k tableKey) bool { return k.ReferencedTable == "" })
}
