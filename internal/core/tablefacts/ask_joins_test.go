package tablefacts

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
)

// seenBy is the join of a column of orders as a person sees it on the page, or nil.
func (b *joinBench) seenBy(column string, hidden ...string) *KnownJoin {
	b.Helper()
	a, err := b.assets.Get(b.Context(), b.orders.ID)
	require.NoError(b, err)
	list, err := b.reader.ForPerson().Joins(b.Context(), a, allBut(hidden...))
	require.NoError(b, err)
	assert.Len(b, Table{}.WithJoins(list).JoinLines(), len(b.told(hidden...)), "a model gets no guess, not even when a page's joins are handed on")
	for _, j := range list {
		if j.Columns[0] == column {
			return &j
		}
	}
	return nil
}

func (b *joinBench) sayRight(id, by string, hidden ...string) error {
	return b.reader.Confirm(b.Context(), b.orders, allBut(hidden...), id, by)
}

func (b *joinBench) leadsHere(a *asset.Asset) []string {
	b.Helper()
	from, err := b.reader.PointedFrom(b.Context(), a, allBut(), true)
	require.NoError(b, err)
	return Table{}.WithPointedFrom(from).PointedLines()
}

func TestAPersonSaysThatAJoinIsRight(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	guess := b.seenBy("shop_id")
	require.NotNil(t, guess)
	assert.True(t, guess.Guess)
	assert.Equal(t, DoubtCountsUp, guess.Doubt)
	assert.Equal(t, []int64{9, 9}, []int64{guess.Values, guess.ValuesFound})
	assert.NotContains(t, b.told(), "shop_id", "nobody else is told a guess")
	assert.Empty(t, b.leadsHere(b.shops), "nor from the other end")
	assert.Nil(t, b.seenBy("shop_id", *b.shops.MRN), "both tables have to be seen")
	assert.False(t, b.seenBy("customer_id").Guess)

	require.ErrorIs(t, b.sayRight(guess.ID, "Ana", *b.shops.MRN), ErrNoLine, "who may not view the other table")
	require.ErrorIs(t, b.reader.TurnOff(t.Context(), b.orders, allBut(), guess.ID, "a key"), ErrNoLine, "who isn't shown it can't refuse it")
	said := b.now
	require.NoError(t, b.sayRight(guess.ID, "Ana"))
	b.now = b.now.Add(time.Hour)
	require.NoError(t, b.sayRight(guess.ID, "Bo"))
	j, ok := b.told()["shop_id"]
	require.True(t, ok, "everybody is told by now")
	assert.False(t, j.Guess)
	require.NotNil(t, j.Confirmed)
	assert.Equal(t, "Ana", j.Confirmed.By, "the first keeps the name")
	assert.True(t, said.Equal(j.Confirmed.At))
	assert.Contains(t, j.line(), "a person said on "+said.UTC().Format("2 January 2006")+" that it is right")
	assert.NotContains(t, j.line(), "Ana", "a model needs no name")
	require.Len(t, b.leadsHere(b.shops), 1)
	assert.Contains(t, b.leadsHere(b.shops)[0], "a person said so")
	assert.Nil(t, b.told(*b.shops.MRN)["shop_id"].Confirmed)

	b.next(25 * time.Hour)
	assert.Equal(t, "Ana", b.told()["shop_id"].Confirmed.By, "also when it is counted again")
	b.seen = []joinfinder.Seen{b.places("shop_id")}
	b.next(25 * time.Hour)
	j = b.told()["shop_id"]
	assert.True(t, j.Proved && j.Seen, "SQL shows it by now")
	assert.Equal(t, "Ana", j.Confirmed.By, "and who said so stays")
	b.seen = nil
	b.next(25 * time.Hour)

	person := b.reader.ForPerson()
	require.NoError(t, person.TurnOff(t.Context(), b.orders, allBut(), j.ID, "Bo"))
	assert.NotContains(t, b.told(), "shop_id")
	assert.Nil(t, b.seenBy("shop_id"))
	assert.Equal(t, "Bo", b.page(b.orders).TurnedOff[0].By)
	require.ErrorIs(t, person.TurnOn(t.Context(), b.orders, allBut(*b.shops.MRN), j.ID), ErrNoLine, "who may not view the other table changes nothing")
	require.NoError(t, person.TurnOn(t.Context(), b.orders, allBut(), j.ID))
	assert.NotContains(t, b.told(), "shop_id")
	assert.True(t, b.seenBy("shop_id").Guess, "a guess again")
}

func TestAJoinThatIsNotRightIsNotAskedAboutAgain(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	id := b.seenBy("shop_id").ID
	require.NoError(t, b.reader.ForPerson().TurnOff(t.Context(), b.orders, allBut(), id, "Ana"))
	for range 3 {
		b.next(25 * time.Hour)
		assert.Nil(t, b.seenBy("shop_id"))
	}
	b.next(31 * 24 * time.Hour)
	assert.Nil(t, b.seenBy("shop_id"))
	b.seen = []joinfinder.Seen{b.places("shop_id")}
	b.next(25 * time.Hour)
	assert.NotContains(t, b.told(), "shop_id", "nor is it told once SQL has it, over the head of who said so")
	assert.Equal(t, "Ana", b.page(b.orders).TurnedOff[0].By)
	guesses, err := b.reader.Guesses(t.Context(), allBut(), 5)
	require.NoError(t, err)
	assert.Empty(t, guesses)
}

func TestACountThatSpeaksAgainstAPersonIsToldBesideThem(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	require.NoError(t, b.sayRight(b.seenBy("shop_id").ID, "Ana"))
	b.exec(`UPDATE shop.orders SET shop_id = shop_id + 5`)
	for range 2 {
		b.next(25 * time.Hour)
		j := b.told()["shop_id"]
		require.NotNil(t, j.Confirmed, "the word stays")
		assert.True(t, j.Against)
		assert.Equal(t, []int64{9, 4}, []int64{j.Values, j.ValuesFound}, "as last counted")
		assert.Contains(t, j.line(), "speaks against it")
	}
	require.Len(t, b.leadsHere(b.shops), 1)
	assert.Contains(t, b.leadsHere(b.shops)[0], "speaks against")
	b.exec(`UPDATE shop.orders SET shop_id = shop_id - 5`)
	b.next(25 * time.Hour)
	assert.False(t, b.told()["shop_id"].Against, "it fits again")
}

func TestAGuessAboutAPersonsColumnHasNoCounts(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.joinTable("passports", "id integer!")
	b.exec(`INSERT INTO shop.passports SELECT generate_series(1, 40)`)
	visits := b.joinTable("visits", "id integer!", "passport_id integer")
	b.exec(`INSERT INTO shop.visits SELECT n, n % 40 + 1 FROM generate_series(1, 400) n`)
	b.check()
	ask := func() []KnownJoin {
		list, err := b.reader.ForPerson().Joins(t.Context(), visits, allBut())
		require.NoError(t, err)
		return list
	}
	require.Len(t, ask(), 1)
	assert.Equal(t, DoubtCountsUp, ask()[0].Doubt)
	assert.Zero(t, ask()[0].Values+ask()[0].ValuesFound)
	require.NoError(t, b.reader.Confirm(t.Context(), visits, allBut(), ask()[0].ID, "Ana"))
	assert.NotNil(t, ask()[0].Confirmed)
	assert.Zero(t, ask()[0].Values+ask()[0].ValuesFound, "nor once somebody said that it is right")
	yes := true
	require.NoError(t, b.marks.SetFieldAnnotation(t.Context(), visits.ID, assetdetail.FieldAnnotationInput{Schema: "columns", Path: "passport_id", PII: &yes}, "Ana"))
	assert.Empty(t, ask(), "one that somebody marked is not told at all")
}

func TestTheMostUsefulJoinsAreAskedAboutFirst(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	quiet := b.joinTable("till_rolls", "id integer!", "shop_id integer")
	b.exec(`INSERT INTO shop.till_rolls SELECT n, n % 9 + 1 FROM generate_series(1, 5000) n`)
	readings := b.table("readings", "kind text", "report_year integer", "value numeric")
	b.exec(`INSERT INTO shop.readings SELECT k, y, y * 7919 % 5003 FROM generate_series(2010, 2022) y, unnest(ARRAY['north', 'nord']) k, generate_series(1, 5)`)
	b.check()
	b.exec(`DELETE FROM data_query_table_stats_hourly`)
	ask := func(most int, hidden ...string) []string {
		list, err := b.reader.Guesses(context.Background(), allBut(hidden...), most)
		require.NoError(t, err)
		var out []string
		for _, g := range list {
			out = append(out, *g.Table.Name)
			assert.Equal(t, g.Table.ID == readings.ID, g.Join == nil)
		}
		return out
	}
	assert.Equal(t, []string{"till_rolls", "readings", "orders"}, ask(5), "the most rows first, and the other kind by turns")
	assert.Len(t, ask(2), 2)
	b.exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) VALUES ($1, $2, 'user', 'u', 'u', 'allowed', 4)`, b.now.Add(-time.Hour), *b.orders.MRN)
	assert.Equal(t, []string{"orders", "readings", "till_rolls"}, ask(5), "where people query")
	assert.Equal(t, []string{"readings"}, ask(5, *b.shops.MRN))
	require.NoError(t, b.reader.Confirm(t.Context(), quiet, allBut(), idOfGuess(t, b, "till_rolls"), "Ana"))
	assert.Equal(t, []string{"orders", "readings"}, ask(5))
	all, err := b.reader.AllJoins(t.Context(), allBut())
	require.NoError(t, err)
	raw, _ := json.Marshal(all) //nolint:errchkjson // plain
	assert.NotContains(t, string(raw), `"guess"`)
	assert.Len(t, all, 2)
}

func idOfGuess(t *testing.T, b *joinBench, table string) string {
	t.Helper()
	list, err := b.reader.Guesses(t.Context(), allBut(), 5)
	require.NoError(t, err)
	for _, g := range list {
		if *g.Table.Name == table {
			return g.Line
		}
	}
	require.Fail(t, "no guess about "+table)
	return ""
}

func TestAPoorGuessIsShownToNobody(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	guess := b.seenBy("shop_id")
	require.NotNil(t, guess)
	asked, err := b.reader.Guesses(t.Context(), allBut(), 5)
	require.NoError(t, err)
	require.NotEmpty(t, asked)

	// Another table fits as well
	b.exec(`UPDATE asset_facts SET fact = jsonb_set(fact, '{0,doubts}', fact->0->'doubts' || '["another table fits as well"]') WHERE asset_id = $1 AND kind = 'join' AND field_path = '["shop_id"]'`, b.orders.ID)
	assert.Nil(t, b.seenBy("shop_id"))
	require.ErrorIs(t, b.sayRight(guess.ID, "Ana"), ErrNoLine, "nor settled by who still has its id")
	left, err := b.reader.Guesses(t.Context(), allBut(), 5)
	require.NoError(t, err)
	assert.Len(t, left, len(asked)-1)
}
