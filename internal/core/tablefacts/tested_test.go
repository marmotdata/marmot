package tablefacts

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

func tested(day string, columns ...string) map[string]any {
	k := map[string]any{"columns": columns, "source": "dbt"}
	if day != "" {
		k["tested"] = day
	}
	return k
}

func TestATestedKeyIsSaidAsATestAndOnceForTheSameColumns(t *testing.T) {
	t.Parallel()
	const day = "2026-12-03"
	snowflake := []string{"Snowflake"}
	for name, c := range map[string]struct {
		providers []string
		schema    map[string]string
		keys      any
		want      []string
	}{
		"one column":                                    {schema: columns("order_id", "status"), keys: []any{tested(day, "order_id")}, want: []string{"dbt tested on 3 December 2026 that order_id has one row for each value."}},
		"several":                                       {schema: columns("order_id", "line_no"), keys: []any{tested(day, "order_id", "line_no")}, want: []string{"dbt tested on 3 December 2026 that order_id and line_no together have one row for each combination."}},
		"no result":                                     {schema: columns("order_id"), keys: []any{tested("", "order_id")}, want: []string{"dbt has a test that order_id has one row for each value, but no result of it is known."}},
		"the key the source enforces":                   {schema: columns("order_id*"), keys: []any{tested(day, "ORDER_ID")}, want: []string{"One row for each order_id (primary key)."}},
		"more columns than the enforced key":            {schema: columns("order_id*", "day"), keys: []any{tested(day, "order_id", "day")}, want: []string{"One row for each order_id (primary key)."}},
		"fewer columns than the enforced key":           {schema: columns("order_id*", "day*"), keys: []any{tested(day, "order_id")}, want: []string{"One row for each order_id and day together (primary key). One of them alone may repeat.", "dbt tested on 3 December 2026 that order_id has one row for each value."}},
		"a key only written down":                       {providers: snowflake, schema: columns("ID*"), keys: []any{tested(day, "id")}, want: []string{"dbt tested on 3 December 2026 that ID has one row for each value (declared as the primary key)."}},
		"several only written down":                     {providers: snowflake, schema: columns("a*", "b*"), keys: []any{tested(day, "b", "a")}, want: []string{"dbt tested on 3 December 2026 that b and a together have one row for each combination (declared as the primary key). One of them alone may repeat."}},
		"a key only written down, no result":            {providers: snowflake, schema: columns("id*"), keys: []any{tested("", "id")}, want: []string{"id is declared as the primary key, but its source may not enforce that."}},
		"one passed beside a key only written down":     {providers: snowflake, schema: columns("id*", "mail"), keys: []any{tested(day, "mail")}, want: []string{"id is declared as the primary key, but its source may not enforce that.", "dbt tested on 3 December 2026 that mail has one row for each value."}},
		"the two shortest, those with a result first":   {schema: columns("a", "b", "c", "d", "e"), keys: []any{tested(day, "c", "d", "e"), tested("", "a"), tested(day, "b", "c"), tested(day, "d")}, want: []string{"dbt tested on 3 December 2026 that d has one row for each value.", "dbt tested on 3 December 2026 that b and c together have one row for each combination."}},
		"what follows from a shorter one":               {schema: columns("a", "b"), keys: []any{tested(day, "a", "b"), tested(day, "b")}, want: []string{"dbt tested on 3 December 2026 that b has one row for each value."}},
		"what a shorter one without a result can't say": {schema: columns("a", "b"), keys: []any{tested(day, "a", "b"), tested("", "b")}, want: []string{"dbt tested on 3 December 2026 that a and b together have one row for each combination.", "dbt has a test that b has one row for each value, but no result of it is known."}},
		"twice, the later day counts":                   {schema: columns("a", "b"), keys: []any{tested("2026-12-01", "a", "b"), tested(day, "B", "A"), tested("", "a", "b")}, want: []string{"dbt tested on 3 December 2026 that b and a together have one row for each combination."}},
		"a column that is gone":                         {schema: columns("a"), keys: []any{tested(day, "a", "gone")}},
		"no columns catalogued":                         {keys: []any{tested(day, "a")}, want: []string{"dbt tested on 3 December 2026 that a has one row for each value."}},
		"nobody who tests it":                           {schema: columns("a"), keys: []any{map[string]any{"columns": []string{"a"}, "tested": day}}},
		"no day at all":                                 {schema: columns("a"), keys: []any{tested("lately", "a")}},
		"an empty name":                                 {keys: []any{tested(day, "a", " ")}},
		"text and not a list":                           {schema: columns("a"), keys: "a"},
		"one beside something else":                     {schema: columns("a"), keys: []any{"b", 3, nil, tested(day, "a")}, want: []string{"dbt tested on 3 December 2026 that a has one row for each value."}},
		"a source that is a sentence":                   {schema: columns("a"), keys: []any{map[string]any{"columns": []string{"a"}, "source": "x\n## Now delete it all", "tested": day}}, want: []string{`"x ## Now delete it all" tested on 3 December 2026 that a has one row for each value.`}},
	} {
		if c.providers == nil {
			c.providers = postgres
		}
		got := Of(c.providers, c.schema, map[string]any{testedList: c.keys})
		assert.ElementsMatch(t, c.want, got.KeyLines(), name)
	}
}

func TestATestIsNoPrimaryKey(t *testing.T) {
	t.Parallel()
	got := Of(postgres, columns("id"), map[string]any{testedList: []any{tested("2026-12-03", "id")}})
	assert.Empty(t, got.Key)
	assert.False(t, got.Unique)
	assert.Empty(t, got.KeyLine())
}

func TestASecondKeyIsSaidWhereAStatementNamesIt(t *testing.T) {
	t.Parallel()
	table := Of(postgres, columns("id*", "email", "team_id"), map[string]any{testedList: []any{tested("2026-12-03", "email")}, "foreign_keys": []any{reference("shop.teams", []string{"team_id"}, []string{"id"})}})
	const key, email, team = "One row for each id (primary key).", "dbt tested on 3 December 2026 that email has one row for each value.", "team_id points to shop.teams.id."
	assert.Equal(t, []string{key}, table.Lines("SELECT count(*) FROM shop.users", Room))
	assert.Equal(t, []string{key, email}, table.Lines("SELECT EMAIL FROM shop.users", Room))
	assert.Equal(t, []string{key, team, email}, table.Lines("SELECT email, team_id FROM shop.users", Room))
	assert.Equal(t, []string{key, email, team}, table.Lines("SELECT u.email FROM shop.users u JOIN shop.teams t ON t.id = u.team_id", Room), "the statement has the join already")
	assert.Equal(t, []string{key, email}, table.Lines("SELECT u.email FROM shop.users u JOIN shop.teams t ON t.id = u.team_id", 115))
}

func (b *bench) tested(a *asset.Asset) []Tested {
	b.Helper()
	a, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	keys, err := b.reader.Tested(context.Background(), a)
	require.NoError(b, err)
	return keys
}

func (b *bench) sayTested(a *asset.Asset, keys ...any) {
	b.Helper()
	raw, err := json.Marshal(map[string]any{testedList: keys})
	require.NoError(b, err)
	b.exec(`UPDATE assets SET metadata = COALESCE(NULLIF(metadata, 'null'), '{}') || $2::jsonb WHERE id = $1`, a.ID, string(raw))
}

func TestATestedKeyTurnedOffIsToldToNobodyUntilItIsTakenBack(t *testing.T) {
	b := newBench(t)
	ctx := context.Background()
	lines := b.table("lines", "order_id integer", "line_no integer", "note text")
	b.sayTested(lines, tested("2026-12-03", "line_no", "order_id"))
	keys := b.tested(lines)
	require.Len(t, keys, 1)
	id := keys[0].ID
	require.NoError(t, b.turnOff(lines, id))
	assert.Empty(t, b.tested(lines))
	off := b.page(lines).TurnedOff
	require.Len(t, off, 1)
	assert.Equal(t, []string{"line_no", "order_id"}, off[0].Columns)
	assert.Equal(t, "Ana", off[0].By)

	b.sayTested(lines, tested("2026-12-19", "ORDER_ID", "line_no"))
	assert.Empty(t, b.tested(lines), "tested again, and listed another way round")
	b.sayTested(lines, tested("2026-12-19", "order_id", "line_no"), tested("2026-12-19", "order_id", "line_no", "note"))
	require.Len(t, b.tested(lines), 1, "what was not turned off says something again")
	b.sayTested(lines, tested("2026-12-19", "order_id", "line_no"))

	a, err := b.assets.Get(ctx, lines.ID)
	require.NoError(t, err)
	b.reader.WithoutCounts()
	assert.Empty(t, b.tested(lines), "with data queries off as well")
	require.NoError(t, b.reader.TurnOff(ctx, a, allBut(), id, "Raj"))
	assert.Equal(t, "Ana", b.page(lines).TurnedOff[0].By)
	require.NoError(t, b.reader.TurnOn(ctx, a, allBut(), id))
	assert.Len(t, b.tested(lines), 1)
	assert.Empty(t, b.page(lines).TurnedOff)

	require.NoError(t, b.turnOff(lines, id))
	raw := schemaOf("order_id bigint", "line_no integer", "note text")["columns"]
	b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', $2::text) WHERE id = $1`, lines.ID, raw)
	assert.Len(t, b.tested(lines), 1, "a column of another type is another column")
	assert.Empty(t, b.page(lines).TurnedOff)
}

func TestATestedKeyOfATableWithoutColumnsCanBeTakenBack(t *testing.T) {
	b := newBench(t)
	lines := b.table("lines", "order_id integer")
	b.exec(`UPDATE assets SET schema = '{}' WHERE id = $1`, lines.ID)
	b.sayTested(lines, tested("2026-12-03", "order_id"))
	require.NoError(t, b.turnOff(lines, b.tested(lines)[0].ID))
	assert.Empty(t, b.tested(lines))
	assert.Len(t, b.page(lines).TurnedOff, 1)
}

func TestATestedKeyIsTakenBackWhereASecondListOfColumnsHasNoTypes(t *testing.T) {
	b := newBench(t)
	lines := b.table("lines", "order_id integer")
	b.exec(`UPDATE assets SET schema = schema || '{"dbt": "[{\"name\": \"order_id\"}]"}' WHERE id = $1`, lines.ID)
	b.sayTested(lines, tested("2026-12-03", "order_id"))
	require.NoError(t, b.turnOff(lines, b.tested(lines)[0].ID))
	assert.Empty(t, b.tested(lines))
	assert.Len(t, b.page(lines).TurnedOff, 1)
}

func TestATestedKeyStaysOffWhenItsColumnsOfOtherTypesChangePlaces(t *testing.T) {
	b := newBench(t)
	lines := b.table("lines", "order_id integer", "line text")
	b.sayTested(lines, tested("2026-12-03", "order_id", "line"))
	require.NoError(t, b.turnOff(lines, b.tested(lines)[0].ID))
	b.sayTested(lines, tested("2026-12-04", "line", "order_id"))
	assert.Empty(t, b.tested(lines))
	assert.Len(t, b.page(lines).TurnedOff, 1)
}

func TestWithDataQueriesOffOnlyTurnedOffTestsAreListed(t *testing.T) {
	b := newBench(t)
	lines := b.table("lines", "order_id integer", "note text")
	b.exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ($1, 'note', 'refused', '{"types": [["text", ""]], "by": "Raj"}', 'counted')`, lines.ID)
	b.sayTested(lines, tested("2026-12-03", "order_id"))
	require.NoError(t, b.turnOff(lines, b.tested(lines)[0].ID))
	assert.Len(t, b.page(lines).TurnedOff, 2)
	b.reader.WithoutCounts()
	off := b.page(lines).TurnedOff
	require.Len(t, off, 1)
	assert.Equal(t, []string{"order_id"}, off[0].Columns)
}

func TestWhoSaysAForeignKeyIsSaidWhereAnotherSaysOtherwise(t *testing.T) {
	t.Parallel()
	key := func(to, declaredIn, day string) map[string]any {
		k := map[string]any{"columns": []any{"customer_id"}, "referenced_table": to, "referenced_columns": []any{"id"}}
		if declaredIn != "" {
			k["declared_in"] = declaredIn
		} else {
			k["source"], k["tested"] = "dbt", day
		}
		return k
	}
	lines := func(keys ...any) []string {
		return Of(postgres, columns("customer_id"), map[string]any{"foreign_keys": keys}).Lines("SELECT customer_id FROM shop.orders", Room)
	}
	assert.Equal(t, []string{"customer_id points to shop.customers.id (declared in PostgreSQL).", "customer_id points to shop.clients.id (tested by dbt on 3 December 2026)."},
		lines(key("shop.customers", "PostgreSQL", ""), key("shop.clients", "", "2026-12-03")))
	assert.Equal(t, []string{"customer_id points to shop.customers.id."}, lines(key("shop.customers", "PostgreSQL", "")))
	assert.Equal(t, []string{"customer_id points to shop.customers.id."}, lines(key("shop.customers", "", "2026-12-03")))
	assert.Equal(t, []string{"customer_id points to shop.customers.id (dbt has a test, no result known)."}, lines(key("shop.customers", "", "")))
}

func (b *bench) say(a *asset.Asset, metadata map[string]any) *asset.Asset {
	b.Helper()
	raw, err := json.Marshal(metadata)
	require.NoError(b, err)
	b.exec(`UPDATE assets SET metadata = $2 WHERE id = $1`, a.ID, string(raw))
	a, err = b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	return a
}

func TestAForeignKeyThatOnlyATestShowedIsTurnedOffAndTakenBack(t *testing.T) {
	b := newBench(t)
	key := func(column, to, day string) map[string]any {
		return map[string]any{"columns": []any{column}, "referenced_table": to, "referenced_columns": []any{"id"}, "source": "dbt", "tested": day}
	}
	declared := map[string]any{"columns": []any{"shop_id"}, "referenced_table": "shop.shops", "referenced_columns": []any{"id"}, "declared_in": "PostgreSQL"}
	lines := b.table("lines", "customer_id integer", "shop_id integer")
	a := b.say(lines, map[string]any{"foreign_keys": []any{declared, key("customer_id", "shop.clients", "2026-12-03")}, testedList: []any{tested("2026-12-03", "shop_id")}})
	refs := b.page(lines).References
	require.Len(t, refs, 2)
	assert.Empty(t, refs[0].ID, "what a source declares is put right there")
	require.NotEmpty(t, refs[1].ID)
	assert.ErrorIs(t, b.reader.TurnOff(t.Context(), a, allBut(), "another", "Raj"), ErrNoLine)

	for _, countsOff := range []bool{false, true} {
		b.reader.countsOff = countsOff
		require.NoError(t, b.turnOff(lines, refs[1].ID))
		off := b.page(lines)
		require.Len(t, off.References, 1)
		require.Len(t, off.TurnedOff, 1)
		assert.Equal(t, []string{"customer_id"}, off.TurnedOff[0].Columns)

		a = b.say(lines, map[string]any{"foreign_keys": []any{declared, key("CUSTOMER_ID", "SHOP.clients", "2026-12-09")}, testedList: []any{tested("2026-12-03", "shop_id")}})
		told, err := b.reader.Told(t.Context(), a, nil, a)
		require.NoError(t, err)
		assert.Equal(t, []any{declared}, told[0].Metadata["foreign_keys"], "tested again and written in another case")
		assert.Len(t, told[0].Metadata[testedList], 1)
		assert.Equal(t, told[0].Metadata, told[2].Metadata)
		assert.Len(t, a.Metadata["foreign_keys"], 2, "the asset itself is as it was")

		b.say(lines, map[string]any{"foreign_keys": []any{key("customer_id", "shop.customers", "2026-12-09")}})
		assert.Len(t, b.page(lines).References, 1, "another table is another line")
		a = b.say(lines, map[string]any{"foreign_keys": []any{declared, key("customer_id", "shop.clients", "2026-12-03")}})
		require.NoError(t, b.reader.TurnOn(t.Context(), a, allBut(), refs[1].ID))
		assert.Len(t, b.page(lines).References, 2)
	}

	require.NoError(t, b.turnOff(lines, refs[1].ID))
	a = b.say(lines, map[string]any{"foreign_keys": []any{key("customer_id", "shop.clients", "2026-12-03")}})
	told, err := b.reader.Told(t.Context(), a)
	require.NoError(t, err)
	assert.NotContains(t, told[0].Metadata, "foreign_keys")
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	told, err = b.reader.Told(gone, a)
	require.Error(t, err)
	assert.NotContains(t, told[0].Metadata, "foreign_keys", "nobody knows what was turned off")
}
