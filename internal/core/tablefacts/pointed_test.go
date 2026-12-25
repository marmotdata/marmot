package tablefacts

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// from is what points to a table as the card says it, to someone who may not view what hidden names.
func (b *bench) from(a *asset.Asset, hidden ...string) string {
	b.Helper()
	a, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	from, err := b.reader.PointedFrom(context.Background(), a, allBut(hidden...), true)
	require.NoError(b, err)
	return strings.Join(Table{}.WithPointedFrom(from).PointedLines(), "\n")
}

// link is a foreign key as the lineage of its source has it.
func (b *bench) link(from, to *asset.Asset) {
	b.Helper()
	b.exec(`INSERT INTO lineage_events (event_id, event_type, event_time, event_data) VALUES ('00000000-0000-0000-0000-000000000002', 'COMPLETE', now(), '{}') ON CONFLICT DO NOTHING`)
	b.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) VALUES ($1, $2, '00000000-0000-0000-0000-000000000002', 'FOREIGN_KEY')`, *from.MRN, *to.MRN)
}

func declares(to string, pairs ...string) map[string]any {
	k := map[string]any{"referenced_table": to}
	var own, others []any
	for pair := range slices.Chunk(pairs, 2) {
		own, others = append(own, pair[0]), append(others, pair[len(pair)-1])
	}
	k["columns"], k["referenced_columns"] = own, others
	return k
}

func TestAJoinIsToldOnBothTablesAndGoneFromBoth(t *testing.T) {
	b := newJoinBench(t)
	b.check()
	const line = "id <- found by Marmot: shop.orders.customer_id"
	assert.Equal(t, line, b.from(b.customers))
	none, err := b.reader.PointedFrom(t.Context(), b.customers, allBut(), false)
	require.NoError(t, err)
	assert.Empty(t, none, "to one who is not told what Marmot found")
	assert.Empty(t, b.from(b.shops), "a guess is told on neither")
	assert.Empty(t, b.from(b.orders))
	assert.Empty(t, b.from(b.customers, *b.orders.MRN))
	assert.Empty(t, b.from(b.customers, *b.customers.MRN))

	j := b.told()["customer_id"]
	require.NoError(t, b.turnOff(b.orders, j.ID))
	assert.Empty(t, b.from(b.customers))
	require.NoError(t, b.reader.TurnOn(context.Background(), b.orders, allBut(), j.ID))
	assert.Equal(t, line, b.from(b.customers))

	mark := func(a *asset.Asset, column string, is bool) {
		require.NoError(t, b.marks.SetFieldAnnotation(context.Background(), a.ID, assetdetail.FieldAnnotationInput{Schema: "columns", Path: column, PII: new(is)}, "alice"))
	}
	for _, at := range []struct {
		table  *asset.Asset
		column string
	}{{b.orders, "customer_id"}, {b.customers, "id"}} {
		mark(at.table, at.column, true)
		assert.Empty(t, b.from(b.customers), at.column)
		assert.Empty(t, b.told())
		mark(at.table, at.column, false)
		for range 3 {
			b.next(24 * time.Hour)
		}
		assert.Equal(t, line, b.from(b.customers), at.column)
	}
	b.now = b.now.Add(toldAge + time.Hour)
	assert.Empty(t, b.from(b.customers), "counted too long ago")
}

func TestADeclaredKeyIsToldOnTheTableItLeadsTo(t *testing.T) {
	b := newBench(t)
	stock := b.table("stock", "warehouse text!", "code text!", "note text")
	lines := b.table("lines", "id integer!", "bin text", "wh text")
	moves := b.table("moves", "id integer!", "code text")
	b.say(stock, map[string]any{"schema": "shop"})
	b.say(lines, map[string]any{"schema": "shop", "foreign_keys": []any{declares("shop.stock", "bin", "code", "wh", "warehouse")}})
	b.say(moves, map[string]any{"schema": "shop", "foreign_keys": []any{
		map[string]any{"columns": []any{"code"}, "referenced_table": "SHOP.STOCK", "referenced_columns": []any{"CODE"}, "source": "dbt", "tested": "2026-12-03"},
	}})
	assert.Equal(t, "warehouse and code together <- declared: shop.lines on wh = warehouse AND bin = code\ncode <- tested by dbt on 3 December 2026: shop.moves.code", b.from(stock))

	require.NoError(t, b.turnOff(moves, b.page(moves).References[0].ID))
	assert.NotContains(t, b.from(stock), "moves")
}

func TestATableOfTheSameNameElsewhereIsNotTheOne(t *testing.T) {
	b := newBench(t)
	stock := b.table("stock", "id integer!")
	b.say(stock, map[string]any{"schema": "shop"})
	for i, mrn := range []string{"mrn://asset/table/postgresql/other.shop.lines", "mrn://asset/table/postgresql@eu/db.shop.lines", "mrn://asset/table/mysql/db.shop.lines", "mrn://asset/table/postgresql/db.sales.lines"} {
		to := "shop.stock"
		if i == 3 {
			to = "stock"
		}
		name := "lines"
		_, err := b.assets.Create(t.Context(), asset.CreateInput{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Schema: schemaOf("stock_id integer"), Metadata: map[string]any{"foreign_keys": []any{declares(to, "stock_id", "id")}}, CreatedBy: "test"})
		require.NoError(t, err)
	}
	assert.Empty(t, b.from(stock))
	near := b.table("near", "stock_id integer", "own_id integer")
	b.say(near, map[string]any{"schema": "shop", "foreign_keys": []any{declares("stock", "stock_id", "id"), declares("near", "own_id", "own_id")}})
	assert.Equal(t, "id <- declared: shop.near.stock_id", b.from(stock))
	assert.Empty(t, b.from(near), "its own key is told once")
}

func TestATableThatOnlyLineageLinksIsToldWithoutColumns(t *testing.T) {
	b := newBench(t)
	stock, old, listed, wrong := b.table("stock", "id integer!"), b.table("old", "stock_id integer"), b.table("listed", "stock_id integer"), b.table("wrong", "stock_id integer")
	b.say(stock, map[string]any{"primary_key": []any{"id"}})
	b.link(old, stock)
	b.link(listed, stock)
	b.link(wrong, stock)
	b.say(listed, map[string]any{"foreign_keys": []any{declares("shop.other", "stock_id", "id")}})
	b.say(wrong, map[string]any{"foreign_keys": []any{wrongKey("shop.stock", "stock_id")}})
	require.NoError(t, b.turnOff(wrong, b.page(wrong).References[0].ID))
	assert.Equal(t, "id <- declared: listed, old", b.from(stock), "a list may leave a key out, and one turned off is gone")
}

func TestOfManyThatPointTheSurestAndMostUsedAreTold(t *testing.T) {
	b := newBench(t)
	stock := b.table("stock", "id integer!", "code text")
	b.say(stock, map[string]any{"schema": "shop"})
	for i := range 50 {
		name := fmt.Sprintf("feed_%02d", i)
		a := b.table(name, "stock_id integer")
		key := declares("shop.stock", "stock_id", "id")
		if i < 3 {
			key["source"], key["tested"] = "dbt", "2026-12-03"
		}
		b.say(a, map[string]any{"schema": "shop", "foreign_keys": []any{key}})
		b.exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) VALUES (now(), $1, 'user', 'ana', 'ana', 'allowed', $2)`, *a.MRN, i%40)
	}
	told, err := b.reader.PointedFrom(t.Context(), stock, allBut(), true)
	require.NoError(t, err)
	require.Len(t, told, 1)
	assert.Equal(t, 42, told[0].More)
	var names []string
	for _, p := range told[0].Tables {
		names = append(names, p.Table)
	}
	assert.Equal(t, []string{"shop.feed_39", "shop.feed_38", "shop.feed_37", "shop.feed_36", "shop.feed_35", "shop.feed_34", "shop.feed_33", "shop.feed_02"}, names)
	assert.Contains(t, b.from(stock), "shop.feed_33.stock_id; tested by dbt on 3 December 2026: shop.feed_02.stock_id; and 42 more")
}

func TestAPartitionIsNotToldBesideItsTable(t *testing.T) {
	b := newBench(t)
	stock, moves, part, lone := b.table("stock", "id integer!"), b.table("moves", "stock_id integer"), b.table("moves_2026", "stock_id integer"), b.table("moves_2027", "stock_id integer")
	b.part(moves, part)
	b.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) VALUES ($1, $2, '00000000-0000-0000-0000-000000000001', 'CONTAINS')`, *moves.MRN, *lone.MRN)
	b.say(stock, map[string]any{"schema": "shop"})
	keys := []any{declares("shop.stock", "stock_id", "id")}
	b.say(moves, map[string]any{"schema": "shop", "partition_key": "RANGE (day)"})
	b.say(part, map[string]any{"schema": "shop", "foreign_keys": keys})
	assert.Equal(t, "id <- declared: shop.moves_2026.stock_id", b.from(stock), "a key of its own")
	b.say(moves, map[string]any{"schema": "shop", "partition_key": "RANGE (day)", "foreign_keys": keys})
	b.say(lone, map[string]any{"schema": "shop", "foreign_keys": keys})
	assert.Equal(t, "id <- declared: shop.moves.stock_id", b.from(stock))
}

// The metadata may be written by a person, who can put anything there.
func TestAKeyThatDoesNotFitLeavesNoEmptyGroup(t *testing.T) {
	b := newBench(t)
	stock, moves := b.table("stock", "id integer!", "code text"), b.table("moves", "stock_id integer", "code text")
	b.say(stock, map[string]any{"primary_key": []any{"id"}})
	key := func(own, others any) map[string]any {
		return map[string]any{"columns": own, "referenced_table": "stock", "referenced_columns": others}
	}
	b.say(moves, map[string]any{"foreign_keys": []any{
		declares("stock", "dropped", "id"),
		declares("stock", "code", "gone"),
		key([]any{"code"}, []any{"code", "id"}),
		key([]any{"code", "stock_id"}, []any{"code"}),
		key([]any{}, []any{"code"}),
		key(nil, []any{"code"}),
		key("code", "code"),
	}})
	told, err := b.reader.PointedFrom(t.Context(), stock, allBut(), true)
	require.NoError(t, err)
	assert.Empty(t, told)
	assert.Empty(t, pointedTo(stock, []Pointing{{Table: "moves", MRN: *moves.MRN, Columns: []string{"code"}, to: []string{"code", "id"}}, {Table: "moves", MRN: *moves.MRN, to: []string{"id"}}}))

	b.say(moves, map[string]any{"foreign_keys": []any{declares("stock", "dropped", "id"), key([]any{"code"}, []any{""})}})
	assert.Equal(t, "id <- declared: moves.code", b.from(stock), "a key that names no columns leads to the key")
}

func TestALongKeyDoesNotFillTheCardOfAnother(t *testing.T) {
	b := newBench(t)
	stock, bare, moves := b.table("stock", "id integer!"), b.table("bare"), b.table("moves", "code text")
	long := strings.Repeat("x", 50000)
	b.say(moves, map[string]any{"foreign_keys": []any{declares("stock", "code", long), declares("bare", "code", long)}})
	assert.Empty(t, b.from(stock))
	assert.Empty(t, b.from(bare), "nor where the columns of the table are not known")
}

func TestAWideTableWithManyKeysIsReadOnce(t *testing.T) {
	columns := make([]string, 3000)
	for i := range columns {
		columns[i] = fmt.Sprintf("c%d integer", i)
	}
	mrn := "mrn://asset/table/postgresql/shop.wide"
	wide := &asset.Asset{MRN: &mrn, Schema: schemaOf(columns...)}
	var all []Pointing
	for i := range 200 {
		all = append(all, Pointing{Table: "wide", MRN: mrn, from: wide, Columns: []string{"gone"}, to: []string{fmt.Sprintf("c%d", i)}})
	}
	start := time.Now()
	assert.Empty(t, pointedTo(wide, all))
	assert.Less(t, time.Since(start), time.Second)
}

func TestWhichTableIsQueriedMoreIsNotForAVisitor(t *testing.T) {
	b := newBench(t)
	stock := b.table("stock", "id integer!")
	b.say(stock, map[string]any{"primary_key": []any{"id"}})
	var last *asset.Asset
	for i := range 3 {
		last = b.table(fmt.Sprintf("feed_%d", i), "stock_id integer")
		b.say(last, map[string]any{"foreign_keys": []any{declares("stock", "stock_id", "id")}})
	}
	b.exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) VALUES (date_trunc('hour', $2::timestamptz), $1, 'user', 'ana', 'ana', 'allowed', 5)`, *last.MRN, b.now.Add(-2*time.Hour))
	for found, first := range map[bool]string{true: "feed_2", false: "feed_0"} {
		told, err := b.reader.PointedFrom(t.Context(), stock, allBut(), found)
		require.NoError(t, err)
		require.Len(t, told, 1)
		assert.Equal(t, first, told[0].Tables[0].Table)
	}
}

func TestOfManyFoundJoinsOnlySomeAreRead(t *testing.T) {
	assert.Equal(t, "id <- found by Marmot: a.stock_id; and 42+ more", PointedFrom{Columns: []string{"id"}, Tables: []Pointing{{Table: "a", Columns: []string{"stock_id"}, CountedAt: new(time.Now())}}, More: 42, AtLeast: true}.line())
	b := newJoinBench(t)
	b.check()
	b.exec(`INSERT INTO assets (id, name, mrn, type, providers, schema, metadata, created_by) SELECT 'copy-' || n, 'copy_' || n, 'mrn://asset/table/postgresql/db.shop.copy_' || n, a.type, a.providers, a.schema, a.metadata, 'test' FROM assets a, generate_series(1, 120) n WHERE a.id = $1`, b.orders.ID)
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT 'copy-' || n, l.schedule_id FROM asset_schedules l, generate_series(1, 120) n WHERE l.asset_id = $1`, b.orders.ID)
	b.exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) SELECT 'copy-' || n, f.field_path, f.kind, f.fact, f.source, f.measured_at FROM asset_facts f, generate_series(1, 120) n WHERE f.asset_id = $1 AND f.kind = 'join' AND f.field_path <> ''`, b.orders.ID)
	told, err := b.reader.PointedFrom(t.Context(), b.customers, allBut(), true)
	require.NoError(t, err)
	require.Len(t, told, 1)
	assert.Len(t, told[0].Tables, maxPointed)
	assert.Equal(t, maxFound-maxPointed, told[0].More)
	assert.True(t, told[0].AtLeast)
}

func TestManyDeclaredKeysLeaveAPlaceForWhatIsKnownOtherwise(t *testing.T) {
	var all []Pointing
	for i := range 20 {
		all = append(all, Pointing{Table: fmt.Sprintf("feed_%02d", i), MRN: fmt.Sprint(i), Columns: []string{"stock_id"}, to: []string{"id"}, used: i})
	}
	for i, p := range []Pointing{{Table: "lines", sure: 1}, {Table: "moves", sure: 1}, {Table: "views", sure: 2}, {Table: "cards", sure: 3}} {
		p.MRN, p.Columns, p.to, p.used = fmt.Sprint("o", i), []string{"stock_id"}, []string{"id"}, i
		all = append(all, p)
	}
	out := pointedTo(&asset.Asset{}, all)
	require.Len(t, out, 1)
	var names []string
	for _, p := range out[0].Tables {
		names = append(names, p.Table)
	}
	assert.Equal(t, []string{"feed_00", "feed_01", "feed_02", "feed_03", "feed_04", "feed_05", "lines", "views"}, names)
	assert.Equal(t, 16, out[0].More)
}
