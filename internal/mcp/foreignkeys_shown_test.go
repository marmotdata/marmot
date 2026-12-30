package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// The card leaves foreign_keys out of Metadata because the columns say it, so a key whose column is not among those shown must still be said somewhere.
func TestAssetCardKeepsAForeignKeyItsColumnsDoNotShow(t *testing.T) {
	card := func(columns int, keys ...any) string {
		var list []map[string]string
		for i := range columns {
			list = append(list, map[string]string{"column_name": fmt.Sprintf("c%03d", i), "data_type": "integer"})
		}
		raw, err := json.Marshal(list)
		require.NoError(t, err)
		wide := tableAsset(a1, "wide", "Table", "PostgreSQL")
		wide.Schema = map[string]string{"columns": string(raw)}
		wide.Metadata = map[string]any{"foreign_keys": keys}
		return must(t)(readContext(&readAssets{assets: []*asset.Asset{wide}}).discoverData(context.Background(), nil, DiscoverDataInput{ID: a1}))
	}
	key := func(column, table string) any {
		return map[string]any{"name": "k_" + column, "columns": []any{column}, "referenced_table": table, "referenced_columns": []any{"id"}}
	}
	t.Run("past the columns shown", func(t *testing.T) {
		assert.Contains(t, card(100, key("c090", "hr.staff")), "hr.staff")
	})
	t.Run("a column the schema does not list", func(t *testing.T) {
		assert.Contains(t, card(3, key("c001", "hr.teams"), key("hidden", "hr.staff")), "hr.staff")
	})
	t.Run("a key without its referenced columns", func(t *testing.T) {
		partial := map[string]any{"name": "p", "columns": []any{"c002"}, "referenced_table": "hr.staff"}
		assert.Contains(t, card(3, key("c001", "hr.teams"), partial), "hr.staff")
	})
}
