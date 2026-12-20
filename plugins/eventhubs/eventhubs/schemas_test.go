package eventhubs

import (
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

func TestFormatOf(t *testing.T) {
	assert.Equal(t, "Avro", formatOf("application/json; serialization=Avro"))
	assert.Equal(t, "Json", formatOf("application/json; serialization=Json"))
	assert.Equal(t, "Protobuf", formatOf("text/vnd.ms.protobuf"))
	assert.Equal(t, "Custom", formatOf("text/plain; charset=utf-8"))
}

func TestAvroColumns(t *testing.T) {
	cols, err := avroColumns([]byte(paymentSchema))
	require.NoError(t, err)
	assert.Equal(t, []pluginsdk.Column{
		{Name: "id", DataType: "string", Description: "Payment ID"},
		{Name: "amount", DataType: "decimal"},
		{Name: "note", DataType: "string", Nullable: true},
		{Name: "payer", DataType: "Payer"},
		{Name: "payer.email", DataType: "string"},
		{Name: "tags", DataType: "array<string>"},
	}, cols)
	cols, err = avroColumns([]byte(`"string"`))
	require.Error(t, err)
	assert.Nil(t, cols)
	cols, err = avroColumns([]byte(`{"type":"enum","name":"E","symbols":["A"]}`))
	require.NoError(t, err)
	assert.Empty(t, cols)
	cols, err = avroColumns([]byte(`{"type":"record","name":"R","fields":[{"name":"m","type":{"type":"map","values":"long"}},{"name":"u","type":["int","string"]},{"name":"o","type":["null",{"type":"record","name":"In","fields":[{"name":"x","type":"int"}]}]}]}`))
	require.NoError(t, err)
	assert.Equal(t, []pluginsdk.Column{
		{Name: "m", DataType: "map<long>"},
		{Name: "u", DataType: "int | string"},
		{Name: "o", DataType: "In", Nullable: true},
		{Name: "o.x", DataType: "int"},
	}, cols)
}

func TestJSONSchemaColumns(t *testing.T) {
	cols, err := jsonSchemaColumns([]byte(`{"type":"object","required":["id"],"properties":{"id":{"type":"string","format":"uuid","description":"Order ID"},"total":{"type":["number","null"]},"lines":{"type":"array","items":{"type":"object"}},"ship":{"type":"object","required":["city"],"properties":{"city":{"type":"string"}}},"ref":{"$ref":"#/defs/x"}}}`))
	require.NoError(t, err)
	assert.Equal(t, []pluginsdk.Column{
		{Name: "id", DataType: "uuid", Description: "Order ID"},
		{Name: "lines", DataType: "array<object>", Nullable: true},
		{Name: "ref", DataType: "ref", Nullable: true},
		{Name: "ship", DataType: "object", Nullable: true},
		{Name: "ship.city", DataType: "string"},
		{Name: "total", DataType: "number", Nullable: true},
	}, cols)
	_, err = jsonSchemaColumns([]byte(`[]`))
	require.Error(t, err)
}
