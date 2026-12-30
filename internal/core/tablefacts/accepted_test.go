package tablefacts

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
)

func accepting(tests string) map[string]any {
	var list any
	_ = json.Unmarshal([]byte(tests), &list)
	return map[string]any{"accepted_values": list}
}

func TestValuesATestAllowsAreTold(t *testing.T) {
	t.Parallel()
	schema := declaring(
		map[string]any{"column_name": "Outcome", "data_type": "text"},
		map[string]any{"column_name": "level", "data_type": "integer", "is_nullable": true},
		map[string]any{"column_name": "code", "data_type": "text"},
		map[string]any{"column_name": "kind", "data_type": "enum('a','b')"},
	)
	metadata := accepting(`[
		{"column":"outcome","values":["positive","negative"],"source":"dbt","tested":"2026-12-03"},
		{"column":"level","values":["1",2],"source":"dbt"},
		{"column":"code","values":[1,2],"source":"dbt","tested":"2026-12-03"},
		{"column":"kind","values":["a"],"source":"dbt"},
		{"column":"gone","values":["a","6\""],"source":"dbt"},
		{"column":"code","values":["later"],"source":"dbt","tested":"yesterday"},
		"odd", {"values":["a"]}, {"column":"code"}]`)
	table := Of(nil, schema, metadata)
	assert.Equal(t, []string{
		`kind is declared to be one of "a", "b".`,
		`dbt tested on 3 December 2026 that Outcome is one of "positive", "negative".`,
		`dbt has a test that level is one of 1, 2, or no value (NULL) (no result of it is known).`,
		`dbt tested on 3 December 2026 that code is one of "1", "2".`,
		`dbt has a test that kind is one of "a" (no result of it is known).`,
		`dbt has a test that gone is one of "a", '6"' (no result of it is known).`,
	}, table.Lines("SELECT outcome, level, code, kind, gone FROM t", 1000))
	d, _ := table.DeclaredOn("Outcome")
	assert.Equal(t, `dbt tested on 3 December 2026 that it is one of "positive", "negative"`, d.Said(300))
	assert.Equal(t, `dbt has a test that kind is one of "a" (no result of it is known). dbt has a test that gone is one of "a", '6"' (no result of it is known).`, table.AcceptedBeside(asset.Columns(schema)))
	assert.Empty(t, Of(nil, schema, accepting(`[{"column":"kind","values":["b","a"],"source":"dbt"}]`)).AcceptedBeside(nil), "the source says so already")

	_, ok := table.Without(func(c string) bool { return c == "Outcome" }).DeclaredOn("Outcome")
	assert.False(t, ok, "held")
	addressed := Of(nil, declaring(map[string]any{"column_name": "code", "data_type": "text"}), accepting(`[{"column":"code","values":["a@b.example"],"source":"dbt"}]`))
	assert.Len(t, addressed.Declared, 1)
	assert.Empty(t, addressed.WithoutAddresses().Declared)
}

func TestValuesATestAllowsAreToldWithoutASchema(t *testing.T) {
	t.Parallel()
	table := Of(nil, nil, accepting(`[{"column":"size","values":[1,2]}]`))
	assert.Equal(t, `its source has a test that size is one of 1, 2 (no result of it is known).`, table.AcceptedBeside(nil))
	assert.False(t, ListsAccepted(map[string]any{"accepted_values": "a"}))
}
