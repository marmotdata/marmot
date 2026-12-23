package asset

import (
	"encoding/json"
	"slices"
	"strings"
)

// Bounds on the keys read, past what databases allow or a person would model: metadata is whatever a source or an API client wrote.
const (
	maxReferenceKeys    = 200
	maxReferenceColumns = 32
)

// ForeignKey is a key a table's metadata lists. ReferencedColumns pair with Columns by position, and are none when the metadata does not name them.
type ForeignKey struct {
	Columns           []string
	ReferencedTable   string
	ReferencedColumns []string
}

// ColumnReferences is what each column of a table points to by the table's foreign_keys metadata, such as "staff.id". A column of a key of several names the others, since a join on one of them alone is wrong: "bins.code (with warehouse)". A key that does not say its referenced columns gives the table alone. The text holds no comma. all is whether every key could be read.
func ColumnReferences(metadata map[string]any) (refs map[string]string, all bool) {
	keys, all := ForeignKeys(metadata)
	if keys == nil {
		return nil, all
	}
	refs = map[string]string{}
	for _, k := range keys {
		for i, column := range k.Columns {
			ref := k.ReferencedTable
			if len(k.ReferencedColumns) > 0 {
				ref += "." + k.ReferencedColumns[i]
			}
			if others := slices.Delete(slices.Clone(k.Columns), i, i+1); len(others) > 0 {
				ref += " (with " + strings.Join(others, " and ") + ")"
			}
			if refs[column] != "" {
				ref = refs[column] + " or " + ref
			}
			refs[column] = strings.ReplaceAll(ref, ",", " ")
		}
	}
	return refs, all
}

// ForeignKeys are the keys of a table's foreign_keys metadata, or nil when it holds something else. all is whether every key could be read.
func ForeignKeys(metadata map[string]any) (read []ForeignKey, all bool) {
	raw, err := json.Marshal(metadata["foreign_keys"])
	if err != nil {
		return nil, false
	}
	// The Databricks and Unity Catalog plugins call the referenced table the parent.
	var keys []struct {
		Columns           []string `json:"columns"`
		ReferencedTable   string   `json:"referenced_table"`
		ReferencedColumns []string `json:"referenced_columns"`
		ParentTable       string   `json:"parent_table"`
		ParentColumns     []string `json:"parent_columns"`
	}
	if json.Unmarshal(raw, &keys) != nil {
		return nil, false
	}
	read, all = []ForeignKey{}, true
	if len(keys) > maxReferenceKeys {
		keys, all = keys[:maxReferenceKeys], false
	}
	for _, k := range keys {
		table, columns := k.ReferencedTable, k.ReferencedColumns
		if table == "" {
			table, columns = k.ParentTable, k.ParentColumns
		}
		unnamed := !slices.ContainsFunc(columns, func(c string) bool { return c != "" })
		if table == "" || len(k.Columns) == 0 || len(k.Columns) > maxReferenceColumns || !unnamed && len(columns) != len(k.Columns) {
			all = false
			continue
		}
		if unnamed {
			columns = nil
		}
		read = append(read, ForeignKey{Columns: k.Columns, ReferencedTable: table, ReferencedColumns: columns})
	}
	return read, all
}
