package mssql

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// maxForeignKeys bounds the foreign keys one table's metadata lists.
const maxForeignKeys = 50

// foreignKey is one entry of a table's foreign_keys metadata, in the shape every plugin that reads foreign keys uses. ReferencedColumns pair with Columns by position.
type foreignKey struct {
	Name              string   `json:"name"`
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns"`
}

// tableKeys is the foreign keys of each table, by the table's MRN.
type tableKeys map[string][]foreignKey

// add takes one column of a table's key. A table's keys arrive one after another, each with its columns in the key's order.
func (k tableKeys) add(table, name, column, referencedTable, referencedColumn string) {
	own := k[table]
	if n := len(own); n == 0 || own[n-1].Name != name {
		own = append(own, foreignKey{Name: name, ReferencedTable: referencedTable})
	}
	last := &own[len(own)-1]
	last.Columns = append(last.Columns, column)
	last.ReferencedColumns = append(last.ReferencedColumns, referencedColumn)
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
