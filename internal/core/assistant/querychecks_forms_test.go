package assistant

import (
	"slices"
	"strings"
	"testing"
)

// PostgreSQL, ClickHouse, Hive and Databricks each have their own words for a list, and an Avro field may be a value or a list of them.
func TestAListIsNoTextColumnWhateverItsPluginCallsIt(t *testing.T) {
	for name, schema := range map[string]map[string]string{
		"PostgreSQL": {"columns": `[{"column_name":"tags","data_type":"text[]"},{"column_name":"town","data_type":"text"}]`},
		"ClickHouse": {"columns": `[{"column_name":"tags","data_type":"Array(String)"},{"column_name":"town","data_type":"String"}]`},
		"Hive":       {"columns": `[{"column_name":"tags","data_type":"array<string>"},{"column_name":"town","data_type":"string"}]`},
		"BigQuery":   {"json_schema": `{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}},"town":{"type":"string"},"lines":{"type":"array","items":{"type":"object","properties":{"sku":{"type":"string"}}}}}}`},
		"Avro":       {"value": `{"type":"record","name":"R","fields":[{"name":"tags","type":["string",{"type":"array","items":"string"}]},{"name":"town","type":"string"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			if got := (&noteAsset{Schema: schema}).textColumns(""); !slices.Equal(got, []string{"town"}) {
				t.Errorf("offered as text: %q", got)
			}
		})
	}
}

// The name of a thing is its own, not that of something nested within it.
func TestANestedNameIsNotTheNameOfTheThing(t *testing.T) {
	tables := libraryTables()
	tables.assets["members"].Schema = map[string]string{"json_schema": `{"type":"object","properties":{"member_id":{"type":"integer"},"address":{"type":"object","properties":{"street_name":{"type":"string"}}},"full_name":{"type":"string"}}}`}
	note, _ := readTurnOn(tables, "Which members borrow the most?", ranQuery{"SELECT member_id, count(*) AS n FROM loans GROUP BY member_id ORDER BY n DESC", [][]string{{"member_id", "n"}, {"4", "31"}, {"9", "12"}}})
	if !strings.Contains(note, "members has their names in full_name") {
		t.Errorf("the note names another column: %q", note)
	}
}
