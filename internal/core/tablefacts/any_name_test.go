package tablefacts

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

// named is a table with text columns of any names, all of them empty in its 20 rows but the first.
func (b *bench) named(name string, columns ...string) *asset.Asset {
	b.Helper()
	a := b.table(name, "first text")
	list := []map[string]any{}
	for i, c := range append([]string{"first"}, columns...) {
		if i > 0 && len(c) <= 63 {
			b.exec(`ALTER TABLE shop.` + name + ` ADD COLUMN "` + c + `" text`)
		}
		list = append(list, map[string]any{"column_name": c, "data_type": "text", "is_nullable": true})
	}
	b.exec(`INSERT INTO shop.` + name + ` (first) SELECT 'x' FROM generate_series(1, 20)`)
	raw, err := json.Marshal(list)
	require.NoError(b, err)
	b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', $2::text) WHERE id = $1`, a.ID, string(raw))
	return a
}

func TestAColumnOfAnyNameLeavesTheOthersOfItsTable(t *testing.T) {
	t.Parallel()
	names := []string{"b-status", "über status", "größe", "état", "état client", "año", "país", "część", "durum_ı", "статус", "κατάσταση", "状态", "ステータス", "상태", "סטטוס", "الحالة", "स्थिति", "order status", "order#", "a$b", "2nd", "it's", "a.b", "naïve-état"}
	b := newBench(t)
	tables := make([]*asset.Asset, len(names))
	for i, n := range names {
		tables[i] = b.named("jobs_"+string(rune('a'+i)), n, "closed_at")
	}
	for range names {
		b.check()
	}
	left := []string{}
	for i, n := range names {
		got := b.facts(tables[i])
		assert.Contains(t, got, "closed_at", "beside %s", n)
		if _, ok := got[n]; !ok {
			left = append(left, n)
		}
		assert.Empty(t, got[n].Values, "how often %s is empty is counted and its values are not", n)
	}
	assert.Equal(t, []string{"b-status", "order#", "a$b", "2nd", "it's", "a.b", "naïve-état"}, left)
}

func TestAVeryLongNameLeavesTheOthersOfItsTable(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	long := b.named("jobs", strings.Repeat("long_name", 700), "closed_at")
	b.check()
	assert.Contains(t, b.facts(long), "closed_at")
}

func TestATableThatCannotBeKeptIsNotInTheWayOfTheNext(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	tables := b.paid("one", "two", "three")
	b.exec(`ALTER TABLE asset_facts ADD CHECK (asset_id <> '` + tables[0].ID + `')`)
	b.checker.Check(context.Background(), "shop") //nolint:errcheck // that it could not be kept may be said
	assert.Contains(t, b.facts(tables[1]), "status")
	assert.Contains(t, b.facts(tables[2]), "status")
}

// panicsOnce is a source that breaks the first time it is asked for its tables.
type panicsOnce struct {
	*database
	panicked atomic.Bool
}

func (p *panicsOnce) TablesToCheck(ctx context.Context, source string) ([]dataquery.CheckTable, func(string) string, error) {
	if p.panicked.CompareAndSwap(false, true) {
		panic("a driver's")
	}
	return p.database.TablesToCheck(ctx, source)
}

func TestAPanicEndsOneCheckOnly(t *testing.T) {
	b := newBench(t)
	a := b.paid("jobs")[0]
	source := &panicsOnce{database: b.source}
	b.checker.checks = source
	b.checker.Start(context.Background())
	defer b.checker.Stop()
	for range 2 {
		b.checker.IngestionFinished(context.Background(), &plugin.Run{PipelineName: "shop", Status: plugin.StatusCompleted})
		require.Eventually(t, source.panicked.Load, 5*time.Second, 10*time.Millisecond)
	}
	require.Eventually(t, func() bool { return b.stored(a) > 0 }, 5*time.Second, 10*time.Millisecond)
}

func TestSwitchedOffDuringACheckKeepsNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("jobs")[0]
	b.source.answer = func(statement string) error {
		if strings.Contains(statement, "GROUP BY") {
			b.source.off = true
			b.exec(`DELETE FROM asset_facts`)
		}
		return nil
	}
	b.check()
	assert.Zero(t, b.stored(a), "switched off after the last statement was asked")

	b.source.off = false
	b.now = b.now.Add(minAge)
	b.source.answer = nil
	b.check()
	require.NotZero(t, b.stored(a))
	b.now = b.now.Add(minAge)
	b.source.answer = func(string) error { b.source.off = true; return dataquery.ErrCheckOff }
	b.check()
	assert.Zero(t, b.stored(a), "switched off before a statement was asked")
}

func TestATableThatCouldNotBeKeptOnceIsKeptTheNextDay(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("jobs")[0]
	b.exec(`ALTER TABLE asset_facts ADD CONSTRAINT passing CHECK (kind <> 'values')`)
	b.check()
	require.Zero(t, b.stored(a))
	b.exec(`ALTER TABLE asset_facts DROP CONSTRAINT passing`)
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.NotZero(t, b.stored(a))
}

// Deleting comes with the switch, but what is left for any reason is told nobody either.
func TestOnlyWhatASourceCheckedNowGaveIsTold(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("jobs")[0]
	b.check()
	for name, change := range map[string]string{
		"switched off":           `check_tables = false`,
		"answers no queries":     `queryable = false`,
		"served from elsewhere":  `served_by_type = 'operator', served_by_id = '00000000-0000-0000-0000-000000000001'`,
		"a plugin never checked": `plugin_id = 'trino'`,
		"another name":           `name = 'shop 2'`,
	} {
		t.Run(name, func(t *testing.T) {
			b.T = t
			require.NotEmpty(t, b.facts(a))
			b.exec(`UPDATE ingestion_schedules SET ` + change + ` WHERE name = 'shop'`)
			assert.Empty(t, b.facts(a))
			b.exec(`UPDATE ingestion_schedules SET name = 'shop', plugin_id = 'postgresql', queryable = true, check_tables = true, served_by_type = NULL, served_by_id = NULL WHERE name IN ('shop', 'shop 2')`)
		})
	}
	b.exec(`UPDATE ingestion_schedules SET enabled = false`)
	assert.NotEmpty(t, b.facts(a), "a paused pipeline's stay")
	b.exec(`UPDATE ingestion_schedules SET check_tables = NULL`)
	assert.NotEmpty(t, b.facts(a), "nobody chose, and it is on by default")
}

func TestAStatementNamesAColumnOfAnyLetters(t *testing.T) {
	t.Parallel()
	for statement, want := range map[string]bool{
		`select count("état") from jobs`:   true,
		`select état from jobs`:            true,
		`select "états" from jobs`:         false,
		`select "l_état" from jobs`:        false,
		`select "étaté" from jobs`:         false,
		`select "éétat" from jobs`:         false,
		`select "éétat", "état" from jobs`: true,
	} {
		assert.Equal(t, want, Names(statement, "état"), statement)
	}
	assert.False(t, Names(`select "статусы" from jobs`, "статус"))
	assert.False(t, Names(`select "注文状态" from jobs`, "状态"))
}

// tableNamed is a table of any name and its asset, with a row for each status that stands n times.
func (b *bench) tableNamed(schema, name string, statuses map[string]int) *asset.Asset {
	b.Helper()
	path := `"` + schema + `"."` + name + `"`
	b.exec(`CREATE SCHEMA IF NOT EXISTS "` + schema + `"`)
	b.exec(`CREATE TABLE ` + path + ` (status text, closed_at timestamp)`)
	for status, n := range statuses {
		b.exec(`INSERT INTO `+path+` SELECT $1, NULL FROM generate_series(1, $2::int)`, status, n)
	}
	mrn := "mrn://asset/table/postgresql/db." + strings.ToLower(schema+"."+name)
	a, err := b.assets.Create(context.Background(), asset.CreateInput{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Schema: schemaOf("status text", "closed_at timestamp"), CreatedBy: "test"})
	require.NoError(b, err)
	b.source.tables = append(b.source.tables, dataquery.CheckTable{AssetID: a.ID, MRN: *a.MRN, From: path, Queries: 1})
	return a
}

func TestATableOfAnyNameIsMeasured(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	statuses := map[string]int{"paid": 40, "open": 20}
	latin := b.tableNamed("shop", "Aufträge", statuses)
	schema := b.tableNamed("größe", "jobs", statuses)
	other := b.tableNamed("shop", "заказы", statuses)
	for range 3 {
		b.check()
	}
	for _, a := range []*asset.Asset{latin, schema, other} {
		got := b.facts(a)
		assert.Equal(t, []Value{{Value: "paid", Rows: 40}, {Value: "open", Rows: 20}}, got["status"].Values, *a.MRN)
		assert.Contains(t, got, "closed_at", *a.MRN)
	}
}

func TestATableThatPanicsHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	tables := b.paid("one", "two")
	b.source.answer = func(statement string) error {
		if strings.Contains(statement, "shop.one") {
			panic("the row of Ada")
		}
		return nil
	}
	b.check()
	assert.Zero(t, b.stored(tables[0]))
	assert.Contains(t, b.facts(tables[1]), "status")
	assert.Zero(t, b.db.Stat().AcquiredConns(), "no connection is kept")
	var locks int
	require.NoError(t, b.db.QueryRow(context.Background(), "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())").Scan(&locks))
	assert.Zero(t, locks, "nor the lock on the source")

	b.source.answer = nil
	b.now = b.now.Add(minAge + time.Hour)
	b.check()
	assert.Contains(t, b.facts(tables[0]), "status", "it has its turn again")
}

// A table that Marmot breaks on, on the way to the source or on its answer, was asked about, so it counts against what one run may ask and has its next turn after the others.
func TestTablesThatAlwaysBreakLeaveTheOthersTheirTurnAndTheSourceItsRest(t *testing.T) {
	t.Parallel()
	for what, breaks := range map[string]func() error{
		"in the check":    func() error { return fault.Err },
		"with its answer": func() error { panic("the row of Ada") },
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			b := newBench(t)
			var names []string
			for i := range maxTablesARun + 5 {
				names = append(names, fmt.Sprintf("bad%02d", i))
			}
			bad := b.paid(names...)
			good := b.paid("zgood")[0]
			b.source.answer = func(statement string) error {
				if strings.Contains(statement, "shop.bad") {
					return breaks()
				}
				return nil
			}
			b.check()
			assert.LessOrEqual(t, len(b.source.asked), 2*maxTablesARun)
			assert.Empty(t, b.facts(good))
			var why string
			require.NoError(t, b.db.QueryRow(context.Background(), "SELECT fact->>'why' FROM asset_facts WHERE asset_id = $1", bad[0].ID).Scan(&why))
			assert.Equal(t, brokeInMarmot, why)
			b.now = b.now.Add(time.Hour)
			b.check()
			assert.NotEmpty(t, b.facts(good), "those that broke rest meanwhile")
			b.now = b.now.Add(time.Hour)
			b.check()
			assert.Empty(t, b.source.asked)
		})
	}
}

// brokenMarks breaks on what people said of one table.
type brokenMarks struct {
	Marks
	assetID string
}

func (m brokenMarks) ListFieldAnnotationsOf(ctx context.Context, assetIDs []string) (map[string][]assetdetail.FieldAnnotation, error) {
	if slices.Contains(assetIDs, m.assetID) {
		panic("the row of Ada")
	}
	return m.Marks.ListFieldAnnotationsOf(ctx, assetIDs)
}

func TestAMeasuredTableThatCannotBeReadHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	one := b.paid("one")[0]
	b.check()
	require.NotZero(t, b.stored(one))
	two := b.paid("two")[0]
	b.checker.reader.marks = brokenMarks{b.checker.reader.marks, one.ID}
	b.now = b.now.Add(minAge + time.Hour)
	b.check()
	assert.NotZero(t, b.stored(two))
	assert.NotZero(t, b.stored(one), "what was measured of it stays")
}
