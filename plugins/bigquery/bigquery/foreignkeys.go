package bigquery

import (
	"slices"
	"strings"

	"cloud.google.com/go/bigquery"
)

// maxForeignKeys bounds the foreign keys one table's metadata lists.
const maxForeignKeys = 50

// tableKey is one entry of a table's foreign_keys metadata, in the shape every plugin that reads foreign keys uses. ReferencedColumns pair with Columns by position.
type tableKey struct {
	Name              string   `json:"name,omitempty"`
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

// tableKeys are the keys a table declares, which BigQuery does not enforce and gives with the rest of the table's metadata. A table in another project is named with it.
func (s *Source) tableKeys(declared []*bigquery.ForeignKey) []tableKey {
	var keys []tableKey
	for _, fk := range declared {
		key := tableKey{Name: fk.Name, ReferencedTable: fk.ReferencedTable.DatasetID + "." + fk.ReferencedTable.TableID}
		if project := fk.ReferencedTable.ProjectID; project != "" && project != s.config.ProjectID {
			key.ReferencedTable = project + "." + key.ReferencedTable
		}
		for _, c := range fk.ColumnReferences {
			key.Columns = append(key.Columns, c.ReferencingColumn)
			key.ReferencedColumns = append(key.ReferencedColumns, c.ReferencedColumn)
		}
		keys = append(keys, key)
	}
	return keys
}
