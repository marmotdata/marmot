package mcp

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The plugins for databases store every column in one value. Its first characters alone left a model to guess the names it wrote SQL with.
func TestWriteSchemaListsColumnsStoredTogether(t *testing.T) {
	var b strings.Builder
	writeSchema(&b, map[string]string{
		"columns": `[{"column_name":"order_id","data_type":"integer","is_primary_key":true},{"column_name":"status","data_type":"text","comment":"One of\npending or shipped"}]`,
	})
	assert.Equal(t, "\n\n## Schema (2 columns)\n- order_id: integer\n- status: text, One of pending or shipped", b.String())
}

func TestWriteSchemaKeepsAValueForEachColumn(t *testing.T) {
	var b strings.Builder
	writeSchema(&b, map[string]string{"id": "uuid", "total": `{"type":"numeric","description":"In euros"}`, "tags": `["a","b"]`})
	assert.Equal(t, "\n\n## Schema (3 columns)\n- id: uuid\n- tags: [\"a\",\"b\"]\n- total: numeric, In euros", b.String())
}
