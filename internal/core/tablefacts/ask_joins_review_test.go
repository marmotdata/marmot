package tablefacts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/joinfinder"
)

func (b *joinBench) turnedOffFor(hidden ...string) []TurnedOff {
	b.Helper()
	a, err := b.assets.Get(b.Context(), b.orders.ID)
	require.NoError(b, err)
	k, err := b.reader.Page(b.Context(), a, allBut(hidden...), true)
	require.NoError(b, err)
	if k == nil {
		return nil
	}
	return k.TurnedOff
}

func TestAJoinTurnedOffIsNamedOnlyToWhoMayViewBothTables(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	id := b.seenBy("shop_id").ID
	require.NoError(t, b.reader.ForPerson().TurnOff(t.Context(), b.orders, allBut(), id, "Ana"))
	assert.Len(t, b.turnedOffFor(), 1)
	assert.Empty(t, b.turnedOffFor(*b.shops.MRN), "an Undo that fails would tell that there is another table")
	require.ErrorIs(t, b.reader.TurnOff(t.Context(), b.orders, allBut(*b.shops.MRN), id, "Bo"), ErrNoLine)
	require.ErrorIs(t, b.reader.TurnOn(t.Context(), b.orders, allBut(*b.shops.MRN), id), ErrNoLine)
	b.exec(`DELETE FROM assets WHERE id = $1`, b.shops.ID)
	assert.Empty(t, b.turnedOffFor(), "nor once nobody can say whether they might")
}

func TestAGuessThatComesUpInThePlaceOfAnotherIsHeldAgainstSightToo(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	shop := b.joinTable("shop", "id integer!")
	b.exec(`UPDATE assets SET metadata = '{"schema": "shop", "foreign_keys": [{"columns": ["shop_id"], "referenced_table": "shop.shops", "referenced_columns": ["id"], "source": "dbt", "tested": "2026-12-01"}]}' WHERE id = $1`, b.orders.ID)
	b.exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) VALUES ($1, '["shop_id"]', 'join', jsonb_build_array(
		jsonb_build_object('to', $2::text, 'to_columns', '["id"]'::jsonb, 'types', '[["integer","integer"]]'::jsonb, 'counted', 'fact', 'standing', 'fact', 'match', '{"rows":900,"rows_found":900,"values":9,"values_found":9}'::jsonb),
		jsonb_build_object('to', $3::text, 'to_columns', '["id"]'::jsonb, 'types', '[["integer","integer"]]'::jsonb, 'counted', 'guess', 'standing', 'guess', 'doubts', jsonb_build_array($4::text), 'match', '{"rows":900,"rows_found":900,"values":9,"values_found":9}'::jsonb)), 'shop', $5)`,
		b.orders.ID, b.shops.ID, shop.ID, string(joinfinder.ByChance), b.now)
	a, err := b.assets.Get(t.Context(), b.orders.ID)
	require.NoError(t, err)
	tests := foreignTests(a)
	require.Len(t, tests, 1)
	require.NoError(t, b.reader.TurnOff(t.Context(), a, allBut(), tests[0].id, "Ana"))
	require.NotNil(t, b.seenBy("shop_id"), "the other one is asked about")
	assert.Nil(t, b.seenBy("shop_id", *shop.MRN))
}

func TestAConfirmedJoinThatCouldNotBeCountedIsNotSaidToBe(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	require.NoError(t, b.sayRight(b.seenBy("shop_id").ID, "Ana"))
	counted := b.now
	b.exec(`DELETE FROM shop.orders`)
	b.joinTable("shop", "id integer!")
	b.next(25 * time.Hour)
	j, ok := b.told()["shop_id"]
	require.True(t, ok)
	assert.True(t, counted.Equal(j.CheckedAt), "it says when it was last counted, not when there was nothing to count: %s", j.line())
	assert.Equal(t, int64(9), j.Values)
}

func TestSQLThatJoinsElsewhereSpeaksAgainstAPerson(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	require.NotNil(t, b.seenBy("shop_id"))
	elsewhere := joinfinder.Seen{A: joinfinder.Side{Table: b.orders.ID, Columns: []string{"shop_id"}}, B: joinfinder.Side{Table: b.customers.ID, Columns: []string{"id"}}, Where: "a query", Asset: b.customers.ID}
	require.NoError(t, b.sayRight(b.seenBy("shop_id").ID, "Ana"))
	b.seen = []joinfinder.Seen{elsewhere}
	b.next(25 * time.Hour)
	assert.True(t, b.told()["shop_id"].Against)
	assert.Contains(t, b.told()["shop_id"].line(), "speaks against it")
	require.Len(t, b.leadsHere(b.shops), 1)
	assert.Contains(t, b.leadsHere(b.shops)[0], "what was found since speaks against it")
	assert.NotContains(t, b.leadsHere(b.shops)[0], "count", "the count is as good as it was")
	require.NoError(t, b.reader.TurnOff(t.Context(), b.orders, allBut(), b.told()["shop_id"].ID, "Ana"))
	require.NoError(t, b.reader.TurnOn(t.Context(), b.orders, allBut(), b.turnedOffFor()[0].ID))
	assert.Nil(t, b.seenBy("shop_id"), "nobody is asked about it while SQL has it otherwise")
}

func TestWhatOnePersonSaidDoesNotComeBackWithAnUndo(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	guess := b.seenBy("shop_id")
	require.NoError(t, b.reader.ForPerson().TurnOff(t.Context(), b.orders, allBut(), guess.ID, "Ana"))
	// Bo's press had read the guess before Ana's was kept, and was kept after it
	require.NoError(t, b.reader.store.refuse(t.Context(), b.orders.ID, refusal{id: rightID(guess.ID), path: `["shop_id"]`, Types: [][2]string{{"integer", "integer"}}, Join: true, Right: true, To: b.shops.ID, By: "Bo", at: b.now}))
	assert.NotContains(t, b.told(), "shop_id")
	require.NoError(t, b.reader.TurnOn(t.Context(), b.orders, allBut(), guess.ID))
	assert.NotContains(t, b.told(), "shop_id")
	assert.True(t, b.seenBy("shop_id").Guess)

	require.NoError(t, b.sayRight(guess.ID, "Bo"))
	require.ErrorIs(t, b.reader.TurnOn(t.Context(), b.orders, allBut(), rightID(guess.ID)), ErrNoLine, "a person's word is no line that was turned off")
	require.NoError(t, b.reader.TurnOn(t.Context(), b.orders, allBut(), guess.ID), "it is told already")
	require.ErrorIs(t, b.reader.TurnOn(t.Context(), b.orders, allBut(*b.shops.MRN), guess.ID), ErrNoLine)
	require.NotNil(t, b.told()["shop_id"].Confirmed, "neither takes the word back")
	assert.Contains(t, b.told(), "shop_id")
}
