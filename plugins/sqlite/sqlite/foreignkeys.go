package sqlite

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// maxForeignKeys bounds the foreign keys one table's metadata lists.
const maxForeignKeys = 50

// tableKey is one entry of a table's foreign_keys metadata, in the shape every plugin that reads foreign keys uses, less the name, which SQLite does not give. ReferencedColumns pair with Columns by position.
type tableKey struct {
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns,omitempty"`
}

// tableKeys is the foreign keys of each table, by the table's MRN.
type tableKeys map[string][]tableKey

// add takes one column of a table's key and its position in it. A table's keys arrive one after another, each from position 0. referencedColumn is empty when the key names none and its table is missing or has no primary key.
func (k tableKeys) add(table string, position int, column, referencedTable, referencedColumn string) {
	own := k[table]
	if position == 0 {
		own = append(own, tableKey{ReferencedTable: referencedTable})
	}
	last := &own[len(own)-1]
	last.Columns = append(last.Columns, column)
	if referencedColumn != "" {
		last.ReferencedColumns = append(last.ReferencedColumns, referencedColumn)
	}
	k[table] = own
}

// attach lists each table's keys in its metadata, and how many there are when that is more than it lists.
func (k tableKeys) attach(assets []pluginsdk.Asset) {
	for _, a := range assets {
		own := k[*a.MRN]
		if len(own) == 0 {
			continue
		}
		if len(own) > maxForeignKeys {
			a.Metadata["foreign_key_count"] = len(own)
			own = own[:maxForeignKeys]
		}
		a.Metadata["foreign_keys"] = own
	}
}
