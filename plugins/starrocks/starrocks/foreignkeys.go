package starrocks

// maxForeignKeys bounds the foreign keys one table's metadata lists.
const maxForeignKeys = 50

// tableKey is one entry of a table's foreign_keys metadata, in the shape every plugin that reads foreign keys uses, less the name, which StarRocks does not give. ReferencedColumns pair with Columns by position.
type tableKey struct {
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns"`
}

// setForeignKeys lists a table's keys in its metadata, and how many there are when that is more than it lists.
func setForeignKeys(metadata map[string]any, keys []tableKey) {
	if len(keys) == 0 {
		return
	}
	if len(keys) > maxForeignKeys {
		metadata["foreign_key_count"] = len(keys)
		keys = keys[:maxForeignKeys]
	}
	metadata["foreign_keys"] = keys
}

// tableKey is the key as metadata lists it, its table named with a database or catalog only when that is not the one it is declared in.
func (fk foreignKey) tableKey(catalog, database string) tableKey {
	table := fk.ReferencedTable
	other := fk.ReferencedCatalog != "" && fk.ReferencedCatalog != catalog
	if other || fk.ReferencedDB != "" && fk.ReferencedDB != database {
		table = fk.ReferencedDB + "." + table
	}
	if other {
		table = fk.ReferencedCatalog + "." + table
	}
	return tableKey{Columns: fk.Columns, ReferencedTable: table, ReferencedColumns: fk.ReferencedColumns}
}
