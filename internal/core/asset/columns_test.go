package asset

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestColumns_ReadsEveryFormPluginsStore(t *testing.T) {
	yes, no := true, false
	for name, c := range map[string]struct {
		schema map[string]string
		want   []SchemaColumn
	}{
		"a list of columns": {
			map[string]string{"columns": `[{"column_name":"id","data_type":"int8","is_nullable":false,"comment":"Key"},{"name":"note","type":"string","nullable":true},{"name":"at","type":"date","required":true,"doc":"Day"}]`},
			[]SchemaColumn{{"id", "int8", "Key", &no, nil}, {"note", "string", "", &yes, nil}, {"at", "date", "Day", &no, nil}},
		},
		"the JSON Schema of a BigQuery table": {
			map[string]string{"json_schema": `{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","title":"orders","required":["id"],"properties":{
				"id":{"type":"integer","description":"Order key"},
				"amount":{"type":"string","description":"Numeric value as string to preserve precision"},
				"created":{"type":"string","format":"date-time"},
				"day":{"type":"string","format":"date"},
				"raw":{"type":"string","contentEncoding":"base64"},
				"span":{"type":"string","description":"BigQuery type: INTERVAL"},
				"lines":{"type":"array","items":{"type":"object","required":["sku"],"properties":{"sku":{"type":"string"}}}},
				"tags":{"type":"array","items":{"type":"string"}}}}`},
			[]SchemaColumn{
				{"amount", "numeric", "", &yes, nil},
				{"created", "datetime", "", &yes, nil},
				{"day", "date", "", &yes, nil},
				{"id", "integer", "Order key", &no, nil},
				{"lines", "array of object", "", &yes, nil},
				{"lines[].sku", "string", "", &no, nil},
				{"raw", "bytes", "", &yes, nil},
				{"span", "interval", "", &yes, nil},
				{"tags", "array of string", "", &yes, nil},
			},
		},
		"an Avro record of a Kafka topic": {
			map[string]string{"orders-value": `{"type":"record","name":"Order","fields":[
				{"name":"id","type":"long","doc":"Order key"},
				{"name":"placed","type":{"type":"long","logicalType":"timestamp-millis"}},
				{"name":"buyer","type":["null",{"type":"record","name":"Buyer","fields":[{"name":"email","type":"string"}]}]},
				{"name":"tags","type":{"type":"array","items":"string"}}]}`},
			[]SchemaColumn{
				{"id", "long", "Order key", &no, nil},
				{"placed", "timestamp-millis", "", &no, nil},
				{"buyer", "record", "", &yes, nil},
				{"buyer.email", "string", "", &no, nil},
				{"tags", "array of string", "", &no, nil},
			},
		},
		"an API's answers that refer within the document": {
			map[string]string{
				"200:application/json": `{"type":"array","items":{"$ref":"#/definitions/Pet"},"definitions":{"Pet":{"allOf":[{"type":"object","properties":{"id":{"type":["integer","null"]}}}]}}}`,
				"404:application/json": `{"type":"object","properties":{"id":{"type":"integer"},"message":{"type":"string"}}}`,
			},
			[]SchemaColumn{{"id", "integer", "", &yes, nil}, {"message", "string", "", &yes, nil}},
		},
		"a document beside the columns it describes": {
			map[string]string{"columns": `[{"column_name":"id","data_type":"string","is_nullable":true}]`, "schema": `{"type":"record","fields":[{"name":"id","type":"string"}]}`},
			[]SchemaColumn{{"id", "string", "", &yes, nil}},
		},
		"the indexes of a collection are not columns": {
			map[string]string{"columns": `[{"column_name":"sku","data_type":"string"}]`, "indexes": `[{"name":"sku_1","fields":"sku:1","unique":true}]`},
			[]SchemaColumn{{"sku", "string", "", nil, nil}},
		},
		"one value for each column": {
			map[string]string{"id": "INT64", "at": `{"type":"DATE","description":"Day"}`},
			[]SchemaColumn{{"at", "DATE", "Day", nil, nil}, {"id", "INT64", "", nil, nil}},
		},
		"what cannot be read stays": {
			map[string]string{"orders-value": `syntax = "proto3";`, "x": `{"definitions":{}}`},
			[]SchemaColumn{{"orders-value", `syntax = "proto3";`, "", nil, nil}, {"x", `{"definitions":{}}`, "", nil, nil}},
		},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, c.want, Columns(c.schema)) })
	}
}

func TestColumns_EndsOnASchemaThatRefersToItself(t *testing.T) {
	node := `{"type":"object","properties":{"name":{"type":"string"},"child":{"$ref":"#"},"parent":{"$ref":"#/definitions/N"}},"definitions":{"N":{"$ref":"#/definitions/N"}}}`
	assert.LessOrEqual(t, len(Columns(map[string]string{"s": node})), maxSchemaFields)
	many := `{"allOf":[` + strings.Repeat(`{"$ref":"#/d"},`, 200) + `{}],"d":{"allOf":[` + strings.Repeat(`{"$ref":"#/d"},`, 200) + `{}]}}`
	assert.Len(t, Columns(map[string]string{"s": many}), 1, "no field in it, so it stays the one value it is")
}

func TestValuesAColumnMayHold(t *testing.T) {
	for kind, want := range map[string][]string{
		"enum('a','b''c')":                          {"a", "b'c"},
		"ENUM('a', 'b')":                            {"a", "b"},
		"Enum8('open' = 1, 'paid' = -2)":            {"open", "paid"},
		"LowCardinality(Nullable(Enum16('a' = 1)))": {"a"},
		`enum('a\'b')`:                              nil,
		"set('a','b')":                              nil,
		"Array(Enum8('a' = 1))":                     nil,
		"text":                                      nil,
		"":                                          nil,
	} {
		assert.Equal(t, want, valuesOfType(kind), kind)
	}
}
