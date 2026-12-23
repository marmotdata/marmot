package timescale

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"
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

// tableKeys is the foreign keys of each table, by the table's MRN.
type tableKeys map[string][]tableKey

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
