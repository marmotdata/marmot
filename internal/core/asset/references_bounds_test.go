package asset

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Metadata is what a source or an API client wrote: a key of 2,000 columns is some 40 KB of it, and what is said of its columns must not grow with the square of that.
func TestColumnReferences_StaysNearTheSizeOfItsMetadata(t *testing.T) {
	var columns []any
	for i := range 2000 {
		columns = append(columns, fmt.Sprintf("col_%d", i))
	}
	refs, _ := ColumnReferences(map[string]any{"foreign_keys": []any{map[string]any{"columns": columns, "referenced_table": "t", "referenced_columns": columns}}})
	size := 0
	for column, ref := range refs {
		size += len(column) + len(ref)
	}
	assert.Less(t, size, 2<<20)
}

// SQLite gives no column for a key to a table that is missing or has no primary key.
func TestColumnReferences_WithoutAKnownColumnNamesOnlyTheTable(t *testing.T) {
	refs, _ := ColumnReferences(map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"parent"}, "referenced_table": "nowhere", "referenced_columns": []any{""}}}})
	assert.NotEqual(t, "nowhere.", refs["parent"], "reads as a column with an empty name")
}
