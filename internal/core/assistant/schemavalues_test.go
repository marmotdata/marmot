package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAnAnswerOfTheAPIDoesNotListWhatAColumnMayHold(t *testing.T) {
	for name, schema := range map[string]string{
		"a list of columns": `[{"column_name":"kind","data_type":"enum('canary','x')","comment":"Set <late>"},{"column_name":"size","type":"text","allowed_values":["canary"]}]`,
		"JSON Schema":       `{"type":"object","properties":{"kind":{"type":"string","enum":["canary"]}}}`,
		"Avro":              `{"type":"record","name":"R","fields":[{"name":"kind","type":{"type":"enum","name":"K","symbols":["canary"]}}]}`,
		"a type by itself":  `Enum8('canary' = 1)`,
	} {
		asset := map[string]any{"id": "a", "rows": json.Number("12345678901234567"), "schema": map[string]string{"kind": schema}}
		for where, answer := range map[string]any{"an asset": asset, "a list": map[string]any{"assets": []any{asset}}, "lineage": map[string]any{"nodes": []any{map[string]any{"asset": asset}}}} {
			body, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			got := describeResult(&apiResult{Status: 200, Body: body})
			if strings.Contains(got, "canary") || !strings.Contains(got, "kind") || !strings.Contains(got, "12345678901234567") {
				t.Errorf("%s, %s: %s", name, where, got)
			}
		}
	}
	const other = `{"schema":{"columns":"[{\"name\":\"id\",\"type\":\"numeric(10,2)\"}]"},"note":"the 'canary' one"}`
	if got := describeResult(&apiResult{Status: 200, Body: []byte(other)}); got != "HTTP 200\n"+other {
		t.Errorf("an answer with nothing to leave out has changed: %s", got)
	}
}
