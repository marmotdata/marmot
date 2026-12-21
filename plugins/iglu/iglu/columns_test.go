package iglu

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func intp(i int) *int { return &i }

func TestFlattenColumns(t *testing.T) {
	schema := `{
		"self": {"vendor": "com.acme", "name": "checkout", "format": "jsonschema", "version": "1-0-0"},
		"type": "object",
		"properties": {
			"orderId": {"type": "string", "maxLength": 64, "description": " The order "},
			"total": {"type": ["number", "null"]},
			"currency": {"enum": ["GBP", "EUR", null]},
			"customer": {
				"type": "object",
				"required": ["email"],
				"properties": {
					"email": {"type": "string", "format": "email", "examples": ["jane.doe@example.com"]},
					"tier": {"type": "integer", "default": 3}
				}
			},
			"items": {"type": "array", "items": {"type": "object", "required": ["sku"], "properties": {"sku": {"type": "string"}}}},
			"tags": {"type": "array", "items": {"type": "string"}},
			"code": {"anyOf": [{"type": "string"}, {"type": "integer"}]},
			"anything": {}
		},
		"required": ["orderId", "customer", "items"],
		"examples": [{"orderId": "o-1", "customer": {"email": "jane.doe@example.com"}}]
	}`
	cols, err := flattenColumns(json.RawMessage(schema))
	require.NoError(t, err)
	assert.Equal(t, []column{
		{Name: "orderId", DataType: "string", Nullable: false, Description: "The order", MaxLength: intp(64)},
		{Name: "total", DataType: "number", Nullable: true},
		{Name: "currency", DataType: "null", Nullable: true, Enum: []string{"GBP", "EUR"}},
		{Name: "customer", DataType: "object", Nullable: false},
		{Name: "customer.email", DataType: "string", Nullable: false, Format: "email"},
		{Name: "customer.tier", DataType: "integer", Nullable: true},
		{Name: "items", DataType: "array<object>", Nullable: false},
		{Name: "items.sku", DataType: "string", Nullable: true},
		{Name: "tags", DataType: "array<string>", Nullable: true},
		{Name: "code", DataType: "string|integer", Nullable: true},
		{Name: "anything", DataType: "any", Nullable: true},
	}, cols)

	out, err := json.Marshal(cols)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "jane.doe@example.com")
	assert.NotContains(t, string(out), "default")
	assert.Equal(t, []string{"orderId", "total", "currency", "customer", "items", "tags", "code", "anything"}, topLevelNames(cols))
}

func TestFlattenColumnsCapsEnumsAndDepth(t *testing.T) {
	values := make([]string, 30)
	for i := range values {
		values[i] = fmt.Sprintf("%q", fmt.Sprintf("v%d", i))
	}
	cols, err := flattenColumns(json.RawMessage(`{"properties": {"e": {"type": "string", "enum": [` + strings.Join(values, ",") + `]}, "n": {"enum": [1, 2.5, true]}}}`))
	require.NoError(t, err)
	require.Len(t, cols, 2)
	assert.Len(t, cols[0].Enum, maxEnumValues)
	assert.True(t, cols[0].EnumTruncated)
	assert.Equal(t, []string{"1", "2.5", "true"}, cols[1].Enum)
	assert.False(t, cols[1].EnumTruncated)

	deep := `{"type": "string"}`
	for range maxDepth + 3 {
		deep = `{"type": "object", "properties": {"a": ` + deep + `}}`
	}
	cols, err = flattenColumns(json.RawMessage(deep))
	require.NoError(t, err)
	assert.Len(t, cols, maxDepth)

	cols, err = flattenColumns(json.RawMessage(`{"type": "object"}`))
	require.NoError(t, err)
	assert.Empty(t, cols)

	_, err = flattenColumns(json.RawMessage(`{"properties": []}`))
	assert.Error(t, err)
}
