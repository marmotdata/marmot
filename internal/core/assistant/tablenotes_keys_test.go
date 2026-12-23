package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A statement that failed over a name is put right from the real ones, so what a key points to must not push names out of the list.
func TestForeignKeysDoNotPushColumnNamesOut(t *testing.T) {
	var columns []map[string]string
	var keys []any
	for i := range 80 {
		name := fmt.Sprintf("column_%02d", i)
		columns = append(columns, map[string]string{"column_name": name, "data_type": "integer"})
		if i < 20 {
			keys = append(keys, map[string]any{"columns": []any{name}, "referenced_table": "reference_data.lookup_values", "referenced_columns": []any{"id"}})
		}
	}
	raw, err := json.Marshal(columns)
	if err != nil {
		t.Fatal(err)
	}
	a := &noteAsset{Schema: map[string]string{"columns": string(raw)}}
	if !strings.Contains(a.columns(maxNoteColumns), "column_79") {
		t.Fatal("the names do not fit even without keys")
	}
	a.Metadata = map[string]any{"foreign_keys": keys}
	if got := a.columns(maxNoteColumns); !strings.Contains(got, "column_79") {
		t.Errorf("the last name listed is now %q", got[strings.LastIndex(got, "column_"):])
	}
}
