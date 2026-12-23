package asset

import (
	"encoding/json"
	"slices"
	"strings"
)

// ColumnReferences is what each column of a table points to by the table's foreign_keys metadata, such as "staff.id". A column of a key of several names the others, since a join on one of them alone is wrong: "bins.code (with warehouse)". The text holds no comma.
func ColumnReferences(metadata map[string]any) map[string]string {
	raw, err := json.Marshal(metadata["foreign_keys"])
	if err != nil {
		return nil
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
		return nil
	}
	refs := map[string]string{}
	for _, k := range keys {
		table, columns := k.ReferencedTable, k.ReferencedColumns
		if table == "" {
			table, columns = k.ParentTable, k.ParentColumns
		}
		if table == "" || len(columns) != len(k.Columns) {
			continue
		}
		for i, column := range k.Columns {
			ref := table + "." + columns[i]
			if others := slices.Delete(slices.Clone(k.Columns), i, i+1); len(others) > 0 {
				ref += " (with " + strings.Join(others, " and ") + ")"
			}
			if refs[column] != "" {
				ref = refs[column] + " or " + ref
			}
			refs[column] = strings.ReplaceAll(ref, ",", " ")
		}
	}
	return refs
}
