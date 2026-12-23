package hive

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A row whose parent cannot be read must not hand the rest of its key to the key before it.
func TestTableKeys_ARowWithoutAParentLeavesOtherKeysAlone(t *testing.T) {
	keys := tableKeys([]foreignKey{
		{Name: "a", Column: "x", ParentTable: "sales.bins", ParentColumn: "id", Position: 1},
		{Name: "b", Column: "y", ParentColumn: "id", Position: 1},
		{Name: "b", Column: "z", ParentTable: "sales.rates", ParentColumn: "day", Position: 2},
	}, "sales")
	assert.Equal(t, tableKey{Name: "a", Columns: []string{"x"}, ReferencedTable: "bins", ReferencedColumns: []string{"id"}}, keys[0])
}
