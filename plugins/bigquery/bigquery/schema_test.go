package bigquery

import (
	"testing"

	"cloud.google.com/go/bigquery"
)

// TestConvertFieldToPropertyKeepsDescriptions checks a column's description survives for plain, nested and repeated fields alike.
func TestConvertFieldToPropertyKeepsDescriptions(t *testing.T) {
	s := &Source{}
	fields := bigquery.Schema{
		{Name: "id", Type: bigquery.IntegerFieldType, Description: "Order id"},
		{Name: "address", Type: bigquery.RecordFieldType, Description: "Where it ships", Schema: bigquery.Schema{
			{Name: "city", Type: bigquery.StringFieldType, Description: "City name"},
		}},
		{Name: "tags", Type: bigquery.StringFieldType, Repeated: true, Description: "Free tags"},
	}
	props := s.convertFieldsToProperties(fields)

	want := map[string]string{"id": "Order id", "address": "Where it ships", "tags": "Free tags"}
	for name, desc := range want {
		prop, _ := props[name].(map[string]interface{})
		if got, _ := prop["description"].(string); got != desc {
			t.Errorf("%s description = %q, want %q", name, got, desc)
		}
	}
	address, _ := props["address"].(map[string]interface{})
	nested, _ := address["properties"].(map[string]interface{})
	city, _ := nested["city"].(map[string]interface{})
	if got, _ := city["description"].(string); got != "City name" {
		t.Errorf("address.city description = %q, want %q", got, "City name")
	}
}

// TestSchemaKeepsEachColumnsOwnType checks that types JSON writes alike can be told apart, whatever the column's description says.
func TestSchemaKeepsEachColumnsOwnType(t *testing.T) {
	s := &Source{}
	props := s.convertFieldsToProperties(bigquery.Schema{
		{Name: "amount", Type: bigquery.NumericFieldType, Description: "In euros"},
		{Name: "at", Type: bigquery.TimestampFieldType, Description: "In UTC"},
		{Name: "local", Type: bigquery.DateTimeFieldType},
		{Name: "rates", Type: bigquery.BigNumericFieldType, Repeated: true, Description: "One a day"},
		{Name: "span", Type: bigquery.IntervalFieldType, Description: "How long"},
		{Name: "lines", Type: bigquery.RecordFieldType, Repeated: true, Schema: bigquery.Schema{{Name: "price", Type: bigquery.NumericFieldType, Description: "Net"}}},
	})
	at := func(path ...string) any {
		var node any = props
		for _, key := range path {
			m, _ := node.(map[string]interface{})
			node = m[key]
		}
		return node
	}
	for want, path := range map[string][]string{
		"NUMERIC":    {"amount", "bigQueryType"},
		"TIMESTAMP":  {"at", "bigQueryType"},
		"DATETIME":   {"local", "bigQueryType"},
		"BIGNUMERIC": {"rates", "items", "bigQueryType"},
		"INTERVAL":   {"span", "bigQueryType"},
		"RECORD":     {"lines", "items", "bigQueryType"},
	} {
		if got := at(path...); got != want {
			t.Errorf("%v = %v, want %s", path, got, want)
		}
	}
	if got := at("lines", "items", "properties", "price", "bigQueryType"); got != "NUMERIC" {
		t.Errorf("lines.price = %v, want NUMERIC", got)
	}
	if got := at("rates", "type"); got != "array" {
		t.Errorf("rates is %v, want an array", got)
	}
}
