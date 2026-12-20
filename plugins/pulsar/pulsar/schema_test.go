package pulsar

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSchemaColumns(t *testing.T) {
	avro := `{"type":"record","name":"Order","fields":[
		{"name":"id","type":"long"},
		{"name":"placed_at","type":{"type":"long","logicalType":"timestamp-millis"}},
		{"name":"note","type":["null","string"],"doc":"Free text"},
		{"name":"lines","type":{"type":"array","items":"string"}},
		{"name":"attrs","type":{"type":"map","values":"int"}},
		{"name":"status","type":{"type":"enum","name":"Status","symbols":["NEW","PAID"]}},
		{"name":"either","type":["int","string"]},
		{"name":"address","type":["null",{"type":"record","name":"Address","fields":[{"name":"city","type":"string"}]}]}
	]}`
	want := []column{
		{Name: "id", DataType: "long"},
		{Name: "placed_at", DataType: "timestamp-millis"},
		{Name: "note", DataType: "string", Nullable: true, Description: "Free text"},
		{Name: "lines", DataType: "array<string>"},
		{Name: "attrs", DataType: "map<int>"},
		{Name: "status", DataType: "enum"},
		{Name: "either", DataType: "union<int,string>"},
		{Name: "address", DataType: "record", Nullable: true},
		{Name: "address.city", DataType: "string"},
	}
	for _, typ := range []string{"AVRO", "JSON", "PROTOBUF"} {
		assert.Equal(t, want, schemaColumns(&schemaInfo{Type: typ, Data: avro}), typ)
	}

	for name, s := range map[string]*schemaInfo{
		"none":              nil,
		"string":            {Type: "STRING", Data: ""},
		"native protobuf":   {Type: "PROTOBUF_NATIVE", Data: `{"fileDescriptorSet":"abc"}`},
		"key value":         {Type: "KEY_VALUE", Data: avro},
		"not json":          {Type: "AVRO", Data: "{"},
		"primitive in avro": {Type: "AVRO", Data: `"string"`},
	} {
		assert.Empty(t, schemaColumns(s), name)
	}
}
