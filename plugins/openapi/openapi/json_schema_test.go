package openapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pb33f/go-yaml"
	highbase "github.com/pb33f/libopenapi/datamodel/high/base"
	"github.com/pb33f/libopenapi/datamodel/low"
	lowbase "github.com/pb33f/libopenapi/datamodel/low/base"
	"github.com/stretchr/testify/assert"
)

func TestJsonSchemaFromOpenAPISchema(t *testing.T) {
	given := `type: [object]
description: "I'm a Labubu"
properties:
  name:
    type: string
    enum: [labubu]`
	expectedJsonSchema := `
{
  "type": "object",
  "description": "I'm a Labubu",
  "properties": {
    "name": {
      "type": "string",
      "description": "",
      "enum": [
        "labubu"
      ],
      "example": "labubu"
    }
  },
  "example": "{\"name\":\"labubu\"}"
}`

	proxy := getSchemaProxy([]byte(given))
	compiled, err := NewJsonSchemaFromOpenAPISchema(proxy)
	assert.NoError(t, err)
	receivedJsonSchema, err := json.Marshal(compiled)
	assert.NoError(t, err)
	assert.JSONEq(t, expectedJsonSchema, string(receivedJsonSchema))
}

func TestJsonSchemaFromNullableOpenAPISchema(t *testing.T) {
	given := `type: [object]
description: ""
properties:
  name:
    type: string
    nullable: true
    example: BigIntoEnergy`
	expectedJsonSchema := `
{
  "type": "object",
  "description": "",
  "properties": {
    "name": {
      "type": ["string", "null"],
      "description": "",
      "example": "BigIntoEnergy"
    }
  },
  "example": "{\"name\":\"BigIntoEnergy\"}"
}`

	proxy := getSchemaProxy([]byte(given))
	compiled, err := NewJsonSchemaFromOpenAPISchema(proxy)
	assert.NoError(t, err)
	receivedJsonSchema, err := json.Marshal(compiled)
	assert.NoError(t, err)
	assert.JSONEq(t, expectedJsonSchema, string(receivedJsonSchema))
}

func getSchemaProxy(schema []byte) *highbase.SchemaProxy {
	var compNode yaml.Node
	e := yaml.Unmarshal(schema, &compNode)
	if e != nil {
		panic(e)
	}
	sp := new(lowbase.SchemaProxy)
	_ = sp.Build(context.Background(), nil, compNode.Content[0], nil)
	lp := low.NodeReference[*lowbase.SchemaProxy]{
		Value:     sp,
		ValueNode: compNode.Content[0],
	}
	return highbase.NewSchemaProxy(&lp)
}

// TestJsonSchemaExamplesAreTheSameOnEveryRun converts a schema with no examples twice, with another schema converted in between, and requires the same invented examples each time: an example that changes between runs rewrites an unchanged endpoint on every run.
func TestJsonSchemaExamplesAreTheSameOnEveryRun(t *testing.T) {
	given := `type: object
properties:
  id:
    type: integer
    format: int64
  name:
    type: string
  tag:
    type: string
    pattern: "^[a-z]{3,8}$"
  price:
    type: number
  born:
    type: string
    format: date-time
  tags:
    type: array
    items:
      type: string`
	render := func(src string) string {
		compiled, err := NewJsonSchemaFromOpenAPISchema(getSchemaProxy([]byte(src)))
		assert.NoError(t, err)
		out, err := json.Marshal(compiled)
		assert.NoError(t, err)
		return string(out)
	}
	first := render(given)
	_ = render("type: string")
	again := render(given)
	assert.Equal(t, first, again)
	assert.Contains(t, first, `"example":"{`, "the object still gets an invented example")
}
