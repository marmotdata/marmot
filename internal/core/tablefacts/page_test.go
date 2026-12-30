package tablefacts

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
)

func (b *bench) page(a *asset.Asset) *Known {
	b.Helper()
	a, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	measured, err := b.reader.Of(context.Background(), a)
	require.NoError(b, err)
	k, err := b.reader.Page(context.Background(), a, allBut(), len(measured) > 0)
	require.NoError(b, err)
	if k == nil {
		k = &Known{}
	}
	return k
}

func (b *bench) turnOff(a *asset.Asset, id string, hidden ...string) error {
	b.Helper()
	a, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	return b.reader.TurnOff(context.Background(), a, allBut(hidden...), id, "Ana")
}

func TestALineTurnedOffIsToldToNobodyUntilItsColumnChanges(t *testing.T) {
	b := newBench(t)
	orders := b.table("orders", "id integer!", "status text", "shipped_at timestamp")
	b.exec(`INSERT INTO shop.orders SELECT n, CASE WHEN n > 40 THEN 'paid' ELSE 'open' END, CASE WHEN n > 35 THEN now() END FROM generate_series(1, 100) n`)
	b.check()
	line := b.facts(orders)["status"].ID
	require.NotEmpty(t, line)
	require.NoError(t, b.turnOff(orders, line))
	assert.NotContains(t, b.facts(orders), "status")
	assert.Contains(t, b.facts(orders), "shipped_at", "another line stays")
	off := b.page(orders).TurnedOff
	require.Len(t, off, 1)
	assert.Equal(t, []string{"status"}, off[0].Columns)
	assert.Equal(t, "Ana", off[0].By)
	assert.True(t, b.now.Equal(off[0].At))

	// Counted again, and long after a count would have lapsed
	for range 4 {
		b.now = b.now.Add(20 * 24 * time.Hour)
		b.check()
		assert.NotContains(t, b.facts(orders), "status")
	}
	assert.Len(t, b.page(orders).TurnedOff, 1)

	// Turned off once more by somebody who was slower, whose name does not count
	a, err := b.assets.Get(context.Background(), orders.ID)
	require.NoError(t, err)
	require.NoError(t, b.reader.TurnOff(context.Background(), a, allBut(), line, "Raj"))
	assert.Equal(t, "Ana", b.page(orders).TurnedOff[0].By)

	require.NoError(t, b.reader.TurnOn(context.Background(), orders, allBut(), line))
	assert.Contains(t, b.facts(orders), "status")
	assert.Empty(t, b.page(orders).TurnedOff)
	require.NoError(t, b.reader.TurnOn(context.Background(), a, allBut(), line), "somebody who was slower has what they asked for")
	require.ErrorIs(t, b.reader.TurnOn(context.Background(), a, allBut(), "nothing"), ErrNoLine)
	require.ErrorIs(t, b.turnOff(orders, "nothing"), ErrNoLine)

	require.NoError(t, b.turnOff(orders, line))
	raw := schemaOf("id integer!", "status varchar", "shipped_at timestamp")["columns"]
	b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', $2::text) WHERE id = $1`, orders.ID, raw)
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.Contains(t, b.facts(orders), "status", "a column of another type is another column")
	assert.Empty(t, b.page(orders).TurnedOff)
}

func TestSwitchingCountingOffKeepsWhatPeopleTurnedOff(t *testing.T) {
	b := newBench(t)
	orders := b.table("orders", "status text")
	b.exec(`INSERT INTO shop.orders SELECT 'paid' FROM generate_series(1, 20)`)
	b.check()
	require.NoError(t, b.turnOff(orders, b.facts(orders)["status"].ID))
	b.source.off = true
	b.check()
	b.source.off = false
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.Empty(t, b.facts(orders))
	assert.Len(t, b.page(orders).TurnedOff, 1)
}

func TestAJoinTurnedOffIsToldToNobody(t *testing.T) {
	b := newJoinBench(t)
	b.check()
	j := b.told()["customer_id"]
	assert.Equal(t, int64(150), j.Values)
	assert.Equal(t, int64(150), j.ValuesFound)
	require.ErrorIs(t, b.turnOff(b.orders, j.ID, *b.customers.MRN), ErrNoLine, "somebody who may not view the other table is not shown it")
	require.NoError(t, b.turnOff(b.orders, j.ID))
	assert.Empty(t, b.told())
	assert.Equal(t, []string{"customer_id"}, b.page(b.orders).TurnedOff[0].Columns)
	b.next(24 * time.Hour)
	b.next(24 * time.Hour)
	assert.Empty(t, b.told(), "counted again")
	require.NoError(t, b.reader.TurnOn(context.Background(), b.orders, allBut(), j.ID))
	assert.Len(t, b.told(), 1)
}

func TestThePlaceOfAJoinIsNamedToWhoMayViewIt(t *testing.T) {
	b := newJoinBench(t)
	b.seen = []joinfinder.Seen{b.places("shop_id")}
	b.check()
	assert.Equal(t, "the view shop.open_orders", b.told()["shop_id"].SeenIn)
	hidden := b.told(*b.customers.MRN)["shop_id"]
	assert.True(t, hidden.Seen)
	assert.Empty(t, hidden.SeenIn)
}

func TestThePageSaysWhatTheSourceDeclares(t *testing.T) {
	a := &asset.Asset{Type: "Table", Providers: []string{"PostgreSQL"}, Metadata: map[string]any{
		"primary_key":  []any{"id"},
		"foreign_keys": []any{map[string]any{"columns": []any{"shop_id"}, "referenced_table": "shop.shops", "referenced_columns": []any{"id"}}},
	}}
	var r *Reader
	k, err := r.Page(context.Background(), a, allBut(), false)
	require.NoError(t, err)
	assert.Equal(t, &Known{Key: []string{"id"}, KeyEnforced: true, References: []Reference{{Columns: []string{"shop_id"}, To: "shop.shops", ToColumns: []string{"id"}}}}, k)
	k, err = r.Page(context.Background(), &asset.Asset{Type: "Topic"}, allBut(), false)
	require.NoError(t, err)
	assert.Nil(t, k, "nothing is known, so nothing is said")
}

func TestThePageSaysWhyATableWasNeverCounted(t *testing.T) {
	b := newBench(t)
	link := func(a *asset.Asset) {
		b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
	}
	why := func(a *asset.Asset) string {
		if u := b.page(a).Uncounted; u != nil {
			assert.Equal(t, "shop", u.Pipeline)
			assert.NotEmpty(t, u.PipelineID)
			return u.Why
		}
		return ""
	}
	orders, patients := b.table("orders", "status text"), b.table("patients", "status text")
	assert.Empty(t, why(orders), "no pipeline brings it, so nothing counts it")
	link(orders)
	link(patients)
	assert.Equal(t, "waiting", why(orders))
	assert.Equal(t, "sensitive", why(patients))
	lines := b.table("lines", "id integer!", "qty integer!")
	link(lines)
	assert.Empty(t, why(lines), "there is nothing in it to count")
	b.exec(`UPDATE assets SET metadata = '{"row_count": 6000000}' WHERE id = $1`, orders.ID)
	assert.Equal(t, "too_large", why(orders))
	b.exec(`UPDATE assets SET metadata = '{}' WHERE id = $1`, orders.ID)

	reached := false
	b.reader.WithReach(func(_ context.Context, source, id string) (bool, error) {
		assert.Equal(t, "shop", source)
		return reached, nil
	})
	assert.Empty(t, why(orders), "it is in a database the source does not answer from, so it waits for nothing")
	reached = true

	for err, want := range map[error]string{dataquery.ErrCheckTimeout: "too_slow", dataquery.ErrCheckTooLarge: "too_large", dataquery.ErrCheckRefused: "failed"} {
		b.exec(`DELETE FROM asset_facts`)
		b.source.answer = func(string) error { return err }
		b.check()
		assert.Equal(t, want, why(orders), err.Error())
	}
	b.exec(`DELETE FROM asset_facts`)
	b.source.answer = nil
	b.exec(`INSERT INTO shop.orders SELECT 'paid' FROM generate_series(1, 3)`)
	b.check()
	assert.Empty(t, why(orders), "it was counted, and nothing in it is worth saying")
	b.exec(`UPDATE ingestion_schedules SET check_tables = false`)
	assert.Equal(t, "off", why(orders))
	b.exec(`UPDATE ingestion_schedules SET plugin_id = 'snowflake'`)
	assert.Empty(t, why(orders), "Marmot counts nothing in such a source")
}
