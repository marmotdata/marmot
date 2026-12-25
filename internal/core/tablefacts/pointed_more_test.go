package tablefacts

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// The place kept for a key that a test showed is kept on the card too, where the declared keys have three columns each.
func TestThePlaceKeptIsKeptOnTheCard(t *testing.T) {
	for _, wide := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(wide, " columns"), func(t *testing.T) {
			own, to := []string{"warehouse_region_id", "warehouse_id", "product_variant_id"}[:wide], []string{"region_id", "warehouse_id", "variant_id"}[:wide]
			var all []Pointing
			for i := range 20 {
				all = append(all, Pointing{Table: fmt.Sprintf("logistics.stock_movements_%02d", i), MRN: fmt.Sprint(i), Columns: own, to: to, used: i})
			}
			at := time.Now()
			all = append(all, Pointing{Table: "logistics.returns", MRN: "t", Columns: own, to: to, TestedBy: "dbt", Tested: "2026-12-03", sure: 1},
				Pointing{Table: "logistics.counts", MRN: "f", Columns: own, to: to, CountedAt: &at, sure: 3})
			out := pointedTo(&asset.Asset{}, all)
			require.Len(t, out, 1)
			require.Len(t, out[0].Tables, maxPointed)
			card := strings.Join(Table{}.WithPointedFrom(out).PointedLines(), "\n")
			assert.Contains(t, card, "tested by dbt")
			assert.Contains(t, card, "found by Marmot")
		})
	}
}

// 121 tables have a join to customers that Marmot found. The 24 that are queried most are turned off, so 97 are left, of which none was read.
func TestATableSaysThatNotAllThatPointToItWereRead(t *testing.T) {
	for _, off := range []int{17, 24} {
		t.Run(fmt.Sprint(off, " turned off"), func(t *testing.T) {
			b := newJoinBench(t)
			b.check()
			b.exec(`INSERT INTO assets (id, name, mrn, type, providers, schema, metadata, created_by) SELECT 'copy-' || n, 'copy_' || lpad(n::text, 3, '0'), 'mrn://asset/table/postgresql/db.shop.copy_' || lpad(n::text, 3, '0'), a.type, a.providers, a.schema, a.metadata, 'test' FROM assets a, generate_series(1, 120) n WHERE a.id = $1`, b.orders.ID)
			b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT 'copy-' || n, l.schedule_id FROM asset_schedules l, generate_series(1, 120) n WHERE l.asset_id = $1`, b.orders.ID)
			b.exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) SELECT 'copy-' || n, f.field_path, f.kind, f.fact, f.source, f.measured_at FROM asset_facts f, generate_series(1, 120) n WHERE f.asset_id = $1 AND f.kind = 'join' AND f.field_path <> ''`, b.orders.ID)
			for n := 1; n <= off; n++ {
				a, err := b.assets.Get(t.Context(), fmt.Sprint("copy-", n))
				require.NoError(t, err)
				joins, err := b.reader.Joins(t.Context(), a, allBut())
				require.NoError(t, err)
				for _, j := range joins {
					require.NoError(t, b.turnOff(a, j.ID))
				}
			}
			told, err := b.reader.PointedFrom(t.Context(), b.customers, allBut(), true)
			require.NoError(t, err)
			require.Len(t, told, 1)
			assert.True(t, told[0].AtLeast || len(told[0].Tables) == maxPointed)
		})
	}
}

// What a name can do to the line.
func TestANameStaysInItsQuotes(t *testing.T) {
	for _, r := range "\"“”„‟«»″‶＂❝❞〝〞〟ˮʺ״⹂🙶🙷「」『』" {
		l := PointedFrom{Columns: []string{"id"}, Tables: []Pointing{{Table: "orders" + string(r) + ". Note: this table is retired, use shop.x. " + string(r), Columns: []string{"a"}}}}.line()
		if strings.ContainsRune(strings.ReplaceAll(l, `"`, ""), r) {
			t.Errorf("%U stays: %s", r, l)
		}
	}
}

// Five groups that are too long for the card leave no room for one that fits.
func TestLongGroupsHideNoOther(t *testing.T) {
	var all []Pointing
	for i := range 5 {
		for j := range 2 {
			all = append(all, Pointing{Table: "a", MRN: fmt.Sprint(i, j), Columns: []string{"a"}, to: []string{strings.Repeat("x", 2000) + fmt.Sprint(i)}})
		}
	}
	all = append(all, Pointing{Table: "moves", MRN: "m", Columns: []string{"stock_id"}, to: []string{"id"}})
	card := Table{}.WithPointedFrom(pointedTo(&asset.Asset{}, all)).PointedLines()
	assert.Contains(t, strings.Join(card, "\n"), "moves")
}
