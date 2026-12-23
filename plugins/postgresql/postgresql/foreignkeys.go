package postgresql

import (
	"slices"
	"strings"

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

// addForeignKeys lists on each table the keys found for its MRN, by name, and how many there are when that is more than it lists.
func addForeignKeys(assets []pluginsdk.Asset, keys map[string][]foreignKey) {
	for _, a := range assets {
		own := keys[*a.MRN]
		if len(own) == 0 {
			continue
		}
		slices.SortFunc(own, func(x, y foreignKey) int { return strings.Compare(x.Name, y.Name) })
		if len(own) > maxForeignKeys {
			a.Metadata["foreign_key_count"] = len(own)
			own = own[:maxForeignKeys]
		}
		a.Metadata["foreign_keys"] = own
	}
}
