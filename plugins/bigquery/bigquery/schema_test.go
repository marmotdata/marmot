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
