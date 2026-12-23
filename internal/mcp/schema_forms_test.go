package mcp

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

func TestWriteSchema_ShowsTheColumnsAndKeysOfAJSONSchema(t *testing.T) {
	var b strings.Builder
	shown := writeSchema(&b, map[string]string{"json_schema": `{"type":"object","properties":{"customer_id":{"type":"integer","description":"Who ordered"},"placed":{"type":"string","format":"date"}}}`},
		map[string]string{"customer_id": "sales.customers.id"}, tablefacts.Table{})
	assert.Equal(t, 1, shown)
	assert.Equal(t, "\n\n## Schema (2 columns)\n- customer_id: integer -> sales.customers.id, Who ordered\n- placed: date", b.String())
}
