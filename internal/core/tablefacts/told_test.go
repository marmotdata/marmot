package tablefacts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

func wrongKey(to string, columns ...any) map[string]any {
	return map[string]any{"columns": columns, "referenced_table": to, "source": "dbt", "tested": "2026-12-01"}
}

func TestAJoinIsFoundWhereAWrongTestWasTurnedOff(t *testing.T) {
	b := newJoinBench(t)
	b.say(b.orders, map[string]any{"schema": "shop", "foreign_keys": []any{wrongKey("shop.shops", "customer_id")}})
	b.check()
	assert.Empty(t, b.told()["customer_id"].Table)
	require.NoError(t, b.turnOff(b.orders, b.page(b.orders).References[0].ID))
	for range 5 {
		b.next(24 * time.Hour)
	}
	assert.Equal(t, "shop.customers", b.told()["customer_id"].Table)

	b.say(b.orders, map[string]any{"schema": "shop", "foreign_keys": []any{wrongKey("shop.customers", "customer_id")}})
	require.NoError(t, b.turnOff(b.orders, b.page(b.orders).References[0].ID))
	b.next(24 * time.Hour)
	assert.Empty(t, b.told()["customer_id"].Table, "somebody said that this one is wrong")
}

func TestATestOfAColumnThatIsGoneIsNotTold(t *testing.T) {
	b := newBench(t)
	lines := b.table("lines", "customer_id integer", "region text")
	a := b.say(lines, map[string]any{"foreign_keys": []any{wrongKey("shop.clients", "customer_id", "region")}})
	require.NoError(t, b.turnOff(lines, b.page(lines).References[0].ID))
	a.Schema = map[string]string{"columns": `[{"column_name":"customer_id","data_type":"integer"}]`}
	told, err := b.reader.Told(t.Context(), a)
	require.NoError(t, err)
	assert.NotContains(t, told[0].Metadata, foreignList)
	assert.Same(t, a, b.reader.ForAssistant(t.Context(), a)[0])
	assert.NotContains(t, b.reader.ForAssistant(origin.WithAssistant(t.Context()), a)[0].Metadata, foreignList)

	upper, _ := foreignTest(nil, asset.ForeignKey{Columns: []string{"ID"}, ReferencedTable: "t", TestedBy: "dbt"})
	lower, _ := foreignTest(nil, asset.ForeignKey{Columns: []string{"id"}, ReferencedTable: "T", TestedBy: "dbt"})
	assert.Equal(t, lower.id, upper.id)
}
