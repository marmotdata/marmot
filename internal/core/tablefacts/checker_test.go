package tablefacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// database is a source whose tables are in the test's own database, asked by the statements the checker writes.
type database struct {
	db     *pgxpool.Pool
	off    bool
	tables []dataquery.CheckTable
	asked  []string
	// answer replaces the database's.
	answer func(statement string) error
	// together refuses a statement for the tables it reads, and refused counts those.
	together func(tables []dataquery.CheckTable) error
	refused  int
}

func (d *database) TablesToCheck(context.Context, string) ([]dataquery.CheckTable, func(string) string, error) {
	if d.off {
		return nil, nil, dataquery.ErrCheckOff
	}
	return d.tables, func(s string) string { return `"` + s + `"` }, nil
}

func (d *database) RunCheck(ctx context.Context, _, statement string, most int64, _ *int64, tables ...dataquery.CheckTable) (*dataquery.QueryResult, error) {
	d.asked = append(d.asked, statement)
	if d.together != nil {
		if err := d.together(tables); err != nil {
			d.refused++
			return nil, err
		}
	}
	if d.answer != nil {
		if err := d.answer(statement); err != nil {
			return nil, err
		}
	}
	rows, err := d.db.Query(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", dataquery.ErrCheckFailed, err)
	}
	defer rows.Close()
	res := &dataquery.QueryResult{QueryID: "00000000-0000-0000-0000-000000000001"}
	for rows.Next() {
		if int64(len(res.Rows)) == most {
			res.Truncated = true
			break
		}
		row, err := rows.Values()
		if err != nil {
			return nil, err
		}
		for i, cell := range row {
			// Its plugin sends one as a number in JSON, which is read as text
			if n, ok := cell.(pgtype.Numeric); ok {
				row[i], err = n.Value()
				if err != nil {
					return nil, err
				}
			}
		}
		res.Rows = append(res.Rows, row)
	}
	return res, rows.Err()
}

type quiet struct{ metrics.Recorder }

func (quiet) RecordDBQuery(context.Context, string, time.Duration, bool) {}

type bench struct {
	*testing.T
	db      *pgxpool.Pool
	source  *database
	assets  asset.Service
	marks   *assetdetail.Store
	checker *Checker
	reader  *Reader
	now     time.Time
}

func newBench(t *testing.T) *bench {
	t.Helper()
	db := pgtest.TempDB(t)
	b := &bench{T: t, db: db, source: &database{db: db}, assets: asset.NewService(asset.NewPostgresRepository(db, quiet{})), marks: assetdetail.NewStore(db), now: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}
	judge := sensitivity.NewClassifier(sensitivity.NewLookup(b.assets, b.marks, nil))
	b.checker = NewChecker(db, b.source, b.assets, b.marks, judge)
	b.reader = NewReader(db, b.assets, b.marks, judge)
	b.exec("CREATE SCHEMA shop")
	for _, source := range []string{"shop", "old name", "new name", "live", "staging"} {
		b.exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ($1, 'postgresql', '{}', '', true, true, true)`, source)
	}
	b.checker.now = func() time.Time { return b.now }
	b.reader.now = b.checker.now
	return b
}

func (b *bench) exec(statement string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(context.Background(), statement, args...)
	require.NoError(b, err)
}

func schemaOf(columns ...string) map[string]string {
	var list []map[string]any
	for _, c := range columns {
		name, kind, _ := strings.Cut(c, " ")
		kind, required := strings.CutSuffix(kind, "!")
		list = append(list, map[string]any{"column_name": name, "data_type": kind, "is_nullable": !required})
	}
	raw, _ := json.Marshal(list) //nolint:errchkjson // strings and booleans
	return map[string]string{"columns": string(raw)}
}

// table creates a table and its asset, with the same columns.
func (b *bench) table(name string, columns ...string) *asset.Asset {
	b.Helper()
	var defs []string
	for _, c := range columns {
		defs = append(defs, strings.TrimSuffix(c, "!"))
	}
	b.exec("CREATE TABLE shop." + name + " (" + strings.Join(defs, ", ") + ")")
	mrn := "mrn://asset/table/postgresql/db.shop." + name
	a, err := b.assets.Create(context.Background(), asset.CreateInput{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Schema: schemaOf(columns...), CreatedBy: "test"})
	require.NoError(b, err)
	b.source.tables = append(b.source.tables, dataquery.CheckTable{AssetID: a.ID, MRN: *a.MRN, From: "shop." + name, Queries: 1})
	return a
}

func (b *bench) check() {
	b.Helper()
	b.source.asked = nil
	require.NoError(b, b.checker.Check(context.Background(), "shop"))
}

func (b *bench) facts(a *asset.Asset) map[string]Measured {
	b.Helper()
	a, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	measured, err := b.reader.Of(context.Background(), a)
	require.NoError(b, err)
	out := map[string]Measured{}
	for _, m := range measured {
		out[m.Column] = m
	}
	return out
}

func (b *bench) stored(a *asset.Asset) (n int) {
	b.Helper()
	require.NoError(b, b.db.QueryRow(context.Background(), "SELECT count(*) FROM asset_facts WHERE asset_id = $1 AND field_path <> ''", a.ID).Scan(&n))
	return n
}

func TestAPipelineRunMeasuresATable(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	orders := b.table("orders", "id integer!", "status text", "shipped_at timestamp", "customer_email text", "note text")
	b.exec(`INSERT INTO shop.orders SELECT n, CASE WHEN n <= 70 THEN 'paid' WHEN n <= 90 THEN 'open' WHEN n <= 93 THEN 'lost' END, CASE WHEN n > 35 THEN now() END, 'ada' || n || '@example.com', 'x' FROM generate_series(1, 100) n`)
	b.check()

	got := b.facts(orders)
	assert.Equal(t, []Value{{Value: "paid", Rows: 70}, {Value: "open", Rows: 20}}, got["status"].Values)
	assert.Equal(t, `had "paid" (70%), "open" (20%), 1 more value, no value (NULL) in 7% of rows (counted on 20 December 2026 in shop)`, got["status"].Said(maxMeasured))
	assert.Equal(t, `had no value (NULL) in 35% of rows (counted on 20 December 2026 in shop)`, got["shipped_at"].Said(maxMeasured))
	assert.Empty(t, got["note"].Said(maxMeasured), "nothing is empty, so nothing is said")
	assert.NotContains(t, got, "customer_email")
	assert.NotContains(t, got, "id", "it cannot be empty")
	assert.Len(t, b.source.asked, 2)
	for _, s := range b.source.asked {
		assert.NotContains(t, s, "email")
	}

	// The next run an hour later asks nothing, and a day later asks again
	b.now = b.now.Add(time.Hour)
	b.check()
	assert.Empty(t, b.source.asked)
	b.exec(`UPDATE shop.orders SET status = 'open'`)
	b.now = b.now.Add(minAge)
	b.check()
	assert.Equal(t, []Value{{Value: "open", Rows: 100}}, b.facts(orders)["status"].Values, "the old values are gone with the old measurement")

	// What was measured is not told for ever
	b.now = b.now.Add(toldAge + time.Hour)
	assert.Empty(t, b.facts(orders))
	assert.Zero(t, b.stored(orders))
}

func TestSwitchingItOffForgetsWhatWasMeasured(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "status text")
	b.exec(`INSERT INTO shop.orders SELECT 'paid' FROM generate_series(1, 20)`)
	b.check()
	require.NotZero(t, b.stored(a))
	b.source.off = true
	b.check()
	assert.Zero(t, b.stored(a))
}

func (b *bench) part(whole, part *asset.Asset) {
	b.exec(`UPDATE assets SET metadata = '{"partition_key": "RANGE (day)"}' WHERE id = $1`, whole.ID)
	b.exec(`INSERT INTO lineage_events (event_id, event_type, event_time, event_data) VALUES ('00000000-0000-0000-0000-000000000001', 'COMPLETE', now(), '{}') ON CONFLICT DO NOTHING`)
	b.exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) VALUES ($1, $2, '00000000-0000-0000-0000-000000000001', 'CONTAINS')`, *whole.MRN, *part.MRN)
}

func TestWhatIsMarkedOnAPartitionHoldsItsTable(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	whole, part := b.table("events", "status text", "stage text"), b.table("events_1", "status text", "stage text")
	b.source.tables = b.source.tables[:1]
	b.part(whole, part)
	b.exec(`INSERT INTO shop.events SELECT 'open', 'late' FROM generate_series(1, 60)`)
	b.check()
	assert.Len(t, b.facts(whole), 2)

	b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'stage', true)`, part.ID)
	assert.NotContains(t, b.facts(whole), "stage")
	assert.Contains(t, b.facts(whole), "status")
	b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, part.ID)
	assert.Empty(t, b.facts(whole))
}

func TestOnlyTheKindsOfATableAboutCustomersAreCounted(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	orders := b.table("customer_orders", "id integer", "status text", "city text", "note text", "ship_name text", "placed_at timestamp", "grade text")
	b.exec(`INSERT INTO shop.customer_orders SELECT n, CASE WHEN n <= 60 THEN 'paid' WHEN n <= 109 THEN 'lost' END, 'Leeds', 'call Ada', 'Ada', now(), 'a' FROM generate_series(1, 120) n`)
	few := b.table("user_subscriptions", "plan text")
	b.exec(`INSERT INTO shop.user_subscriptions SELECT 'pro' FROM generate_series(1, 49)`)
	b.check()

	got := b.facts(orders)
	assert.Len(t, got, 1)
	assert.Equal(t, []Value{{Value: "paid", Rows: 60}}, got["status"].Values)
	assert.Equal(t, 1, got["status"].OtherValues)
	assert.Empty(t, b.facts(few), "it has fewer rows than must share a value")
	assert.Zero(t, b.stored(few))
	assert.NotRegexp(t, "city|note|name|placed_at|grade|\"id\"", strings.Join(b.source.asked, "\n"))
}

func TestATableRenamedAfterCustomersKeepsOnlyWhatItMay(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "status text", "size text", "state text")
	b.exec(`INSERT INTO shop.orders SELECT CASE WHEN n <= 60 THEN 'paid' ELSE 'lost' END, 'xl', 'open' FROM generate_series(1, 90) n`)
	b.check()
	assert.Len(t, b.facts(a)["status"].Values, 2)
	b.exec(`UPDATE assets SET name = 'customers' WHERE id = $1`, a.ID)
	assert.Empty(t, b.facts(a)["status"].Values)
	assert.NotContains(t, b.facts(a), "size")
	assert.Len(t, b.facts(a)["state"].Values, 1)
	b.exec(`UPDATE assets SET name = 'patients' WHERE id = $1`, a.ID)
	assert.Empty(t, b.facts(a))
}

func TestATableNobodyQueriesIsMeasuredOnceAMonthAndNeverExpires(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	quietOne, busy := b.table("suppliers", "status text"), b.table("orders", "status text")
	for _, name := range []string{"suppliers", "orders"} {
		b.exec("INSERT INTO shop." + name + " SELECT 'open' FROM generate_series(1, 60)")
	}
	b.source.tables[0].Queries = 0
	looks := 0
	for range 60 {
		b.check()
		looks += strings.Count(strings.Join(b.source.asked, "\n"), "GROUP BY") - 1
		assert.NotEmpty(t, b.facts(quietOne))
		assert.NotEmpty(t, b.facts(busy))
		b.now = b.now.Add(24 * time.Hour)
	}
	assert.Equal(t, 2, looks)
}

func TestNoMoreThanTwoHundredTables(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	tables := b.many(maxTables+3, "t%03d")
	b.exec("UPDATE assets SET name = 'patients' WHERE id = $1", tables[0].ID)
	for range maxTables/maxTablesARun + 2 {
		b.check()
		b.now = b.now.Add(time.Hour)
	}
	assert.Empty(t, b.facts(tables[0]))
	assert.NotEmpty(t, b.facts(tables[maxTables]), "one that may not be read takes no place")
	assert.Empty(t, b.facts(tables[maxTables+1]))
}

func TestNothingIsAskedWhereItIsSwitchedOff(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.table("orders", "status text")
	b.source.off = true
	b.check()
	assert.Empty(t, b.source.asked)
}

func TestWhatIsMarkedLaterIsForgotten(t *testing.T) {
	t.Parallel()
	for name, mark := range map[string]func(b *bench, a *asset.Asset){
		"a column marked": func(b *bench, a *asset.Asset) {
			b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'status', true)`, a.ID)
		},
		"the table marked": func(b *bench, a *asset.Asset) {
			_, err := b.assets.AddTag(context.Background(), a.ID, "pii")
			require.NoError(b, err)
		},
		"a column gone": func(b *bench, a *asset.Asset) {
			_, err := b.assets.Update(context.Background(), a.ID, asset.UpdateInput{Schema: schemaOf("state text")})
			require.NoError(b, err)
		},
		"another type": func(b *bench, a *asset.Asset) {
			_, err := b.assets.Update(context.Background(), a.ID, asset.UpdateInput{Schema: schemaOf("status integer")})
			require.NoError(b, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			orders := b.table("orders", "status text")
			b.exec(`INSERT INTO shop.orders SELECT 'paid' FROM generate_series(1, 20)`)
			b.check()
			require.Contains(t, b.facts(orders), "status")
			mark(b, orders)
			assert.Empty(t, b.facts(orders))
			assert.Zero(t, b.stored(orders), "it is deleted and not only hidden")
		})
	}
}

func TestASensitiveTableIsNeverRead(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("patients", "status text", "diagnosis text")
	_, err := b.assets.AddTag(context.Background(), a.ID, "confidential")
	require.NoError(t, err)
	b.check()
	assert.Empty(t, b.source.asked)
}

func TestNamesAndLongListsAreNoCategories(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("tickets", "channel text", "assigned_agent text", "region text", "type text", "priority integer", "source text")
	b.exec(`INSERT INTO shop.tickets SELECT CASE n % 3 WHEN 0 THEN 'Ada Lovelace' WHEN 1 THEN 'Grace Hopper' ELSE 'web' END, 'Alan Turing', 'region ' || (n % 60), 'a sentence that somebody wrote and that goes on for long', n % 2, CASE n % 4 WHEN 0 THEN 'Ada Lovelace' WHEN 1 THEN 'web' WHEN 2 THEN 'email' ELSE 'phone' END FROM generate_series(1, 6000) n`)
	b.check()
	got := b.facts(a)
	for _, column := range []string{"channel", "assigned_agent", "region", "type", "source"} {
		assert.Empty(t, got[column].Values, column)
	}
	assert.Equal(t, `had 0 (50%), 1 (50%) (counted on 20 December 2026 in shop)`, got["priority"].Said(maxMeasured))
	for _, s := range b.source.asked {
		assert.False(t, strings.Contains(s, "GROUP BY") && strings.Contains(s, "agent"), s)
	}

	// Columns that are none are not listed again the next day
	b.now = b.now.Add(minAge)
	b.check()
	assert.Len(t, b.source.asked, 2)
	b.now = b.now.Add(maxAge)
	b.check()
	assert.Len(t, b.source.asked, 4)
}

func TestASourceThatIsSlowOrBreaks(t *testing.T) {
	t.Parallel()
	five := func(b *bench) (out []*asset.Asset) {
		for _, n := range []string{"a", "b", "c", "d", "e"} {
			out = append(out, b.table(n, "status text"))
			b.exec(`INSERT INTO shop.` + n + ` SELECT 'paid' FROM generate_series(1, 20)`)
		}
		return out
	}
	t.Run("a slow table ends the run and is not asked again", func(t *testing.T) {
		b := newBench(t)
		tables := five(b)
		b.source.answer = func(string) error { return dataquery.ErrCheckTimeout }
		b.check()
		assert.Len(t, b.source.asked, 1)
		b.source.answer = nil
		b.now = b.now.Add(minAge)
		b.check()
		assert.Empty(t, b.facts(tables[0]))
		assert.NotContains(t, strings.Join(b.source.asked, "\n"), "shop.a")
		assert.NotEmpty(t, b.facts(tables[1]))
	})
	t.Run("a source that is down is left alone after three tables and tried again", func(t *testing.T) {
		b := newBench(t)
		tables := five(b)
		b.source.answer = func(string) error { return dataquery.ErrCheckFailed }
		b.check()
		assert.Len(t, b.source.asked, maxFailures)
		b.source.answer = nil
		b.now = b.now.Add(minAge)
		b.check()
		assert.NotEmpty(t, b.facts(tables[0]))
	})
	t.Run("one broken table among others is settled", func(t *testing.T) {
		b := newBench(t)
		tables := five(b)
		b.source.answer = func(s string) error {
			if strings.Contains(s, "shop.a") {
				return dataquery.ErrCheckFailed
			}
			return nil
		}
		b.check()
		assert.NotEmpty(t, b.facts(tables[4]))
		b.now = b.now.Add(minAge)
		b.check()
		assert.NotContains(t, strings.Join(b.source.asked, "\n"), "shop.a")
	})
	t.Run("a failure keeps what was measured before", func(t *testing.T) {
		b := newBench(t)
		tables := five(b)
		b.check()
		b.source.answer = func(string) error { return dataquery.ErrCheckFailed }
		b.now = b.now.Add(minAge)
		b.check()
		assert.Len(t, b.facts(tables[0])["status"].Values, 1)
	})
	t.Run("breaking halfway keeps only what was answered", func(t *testing.T) {
		b := newBench(t)
		tables := five(b)
		b.source.answer = func(s string) error {
			if strings.Contains(s, "GROUP BY") {
				return dataquery.ErrCheckFailed
			}
			return nil
		}
		b.check()
		got := b.facts(tables[0])
		assert.Equal(t, int64(20), got["status"].Rows)
		assert.Empty(t, got["status"].Values)
	})
	t.Run("a failure of Marmot's own is an error", func(t *testing.T) {
		b := newBench(t)
		five(b)
		b.source.answer = func(string) error { return errors.New("no database") }
		require.Error(t, b.checker.Check(context.Background(), "shop"))
	})
}

func TestOnlyTwentyTablesARun(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	for i := range 25 {
		b.table(fmt.Sprintf("t%d", i), "note text")
	}
	big := int64(maxTableRows + 1)
	b.source.tables[0].RowCount = &big
	b.check()
	assert.Len(t, b.source.asked, maxTablesARun)
	assert.NotContains(t, b.source.asked[0], "shop.t0")
	b.now = b.now.Add(time.Hour)
	b.check()
	assert.Len(t, b.source.asked, 4, "the rest are for the next run")
}

func TestOnlyOneServerChecksASource(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.table("a", "note text")
	b.source.answer = func(string) error {
		other := NewChecker(b.db, &database{db: b.db, tables: b.source.tables, answer: func(string) error {
			t.Error("asked twice")
			return nil
		}}, b.assets, b.marks, b.checker.judge)
		return other.Check(context.Background(), "shop")
	}
	b.check()
	assert.Len(t, b.source.asked, 1)
}

func TestARunThatEndedWellWakesTheChecker(t *testing.T) {
	b := newBench(t)
	a := b.table("a", "status text")
	b.exec(`INSERT INTO shop.a SELECT 'paid' FROM generate_series(1, 20)`)
	b.checker.IngestionFinished(context.Background(), &plugin.Run{Status: plugin.StatusFailed, PipelineName: "shop"})
	assert.Empty(t, b.checker.waiting)
	b.checker.Start(context.Background())
	b.checker.IngestionFinished(context.Background(), &plugin.Run{Status: plugin.StatusCompleted, PipelineName: "shop"})
	require.Eventually(t, func() bool { return b.stored(a) == 2 }, 10*time.Second, 20*time.Millisecond)
	b.checker.Stop()
	(*Checker)(nil).Stop()
}

func TestMeasuredValuesBesideAResult(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "status text", "note text")
	b.exec(`INSERT INTO shop.orders SELECT 'paid' FROM generate_series(1, 20)`)
	b.check()
	measured, err := b.reader.Of(context.Background(), a)
	require.NoError(t, err)
	facts := Of(a.Providers, a.Schema, a.Metadata).WithMeasured(measured)
	judge := func(o sensitivity.Origin) sensitivity.Held { return b.checker.judge.Classify(context.Background(), o) }
	statement := "SELECT status FROM orders"
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: statement, Columns: []string{"status"}, MRNs: []string{*a.MRN}}

	told, with := facts.Told(statement, *a.MRN, from, judge)
	assert.Equal(t, []string{`status had "paid" (100%) (counted on 20 December 2026 in shop).`}, told.Lines(statement, Room))
	assert.Len(t, with.Beside, 1, "the values are judged with the result from now on")

	told, with = facts.Told("SELECT id FROM orders", *a.MRN, from, judge)
	assert.Empty(t, told.Measured)
	assert.Empty(t, with.Beside)

	from.MRNs = []string{"mrn://table/postgresql/other"}
	told, _ = facts.Told(statement, *a.MRN, from, judge)
	assert.Empty(t, told.Lines(statement, Room), "values never stand beside a result that is not of their table")
}
