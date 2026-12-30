package tablefacts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
	"github.com/marmotdata/marmot/internal/fault"
)

// joinBench is a shop whose orders name their customers by numbers with gaps, which the count settles alone, and their shops by a few that count up, which it does not.
type joinBench struct {
	*bench
	orders, customers, shops *asset.Asset
	seen                     []joinfinder.Seen
	unseen                   error
}

func newJoinBench(t *testing.T) *joinBench {
	t.Helper()
	b := &joinBench{bench: newBench(t)}
	b.customers = b.joinTable("customers", "id integer!", "town text")
	b.shops = b.joinTable("shops", "id integer!")
	b.orders = b.joinTable("orders", "id integer!", "customer_id integer", "shop_id integer")
	b.exec(`INSERT INTO shop.customers SELECT n * n + 7, 'x' FROM generate_series(1, 200) n`)
	b.exec(`INSERT INTO shop.shops SELECT n FROM generate_series(1, 9) n`)
	b.exec(`INSERT INTO shop.orders SELECT n, (n % 150 + 1) * (n % 150 + 1) + 7, n % 9 + 1 FROM generate_series(1, 900) n`)
	b.checker.seen = func(context.Context, []sqlwitness.Table) ([]joinfinder.Seen, error) { return b.seen, b.unseen }
	return b
}

// joinTable is a table of a PostgreSQL source in the schema shop.
func (b *joinBench) joinTable(name string, columns ...string) *asset.Asset {
	b.Helper()
	a := b.table(name, columns...)
	b.source.tables[len(b.source.tables)-1].Plugin = "postgresql"
	b.exec(`UPDATE assets SET metadata = '{"schema": "shop"}' WHERE id = $1`, a.ID)
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
	return a
}

func (b *joinBench) places(columns string) joinfinder.Seen {
	return joinfinder.Seen{A: joinfinder.Side{Table: b.orders.ID, Columns: []string{columns}}, B: joinfinder.Side{Table: b.shops.ID, Columns: []string{"id"}}, Where: "the view shop.open_orders", Asset: b.customers.ID}
}

// told are the joins of orders told to someone who may not view what hidden names.
func (b *joinBench) told(hidden ...string) map[string]KnownJoin {
	b.Helper()
	a, err := b.assets.Get(context.Background(), b.orders.ID)
	require.NoError(b, err)
	list, err := JoinReader{b.reader}.Of(context.Background(), a, allBut(hidden...))
	require.NoError(b, err)
	out := map[string]KnownJoin{}
	for _, j := range list {
		out[strings.Join(j.Columns, ",")] = j
	}
	return out
}

func (b *joinBench) next(d time.Duration) {
	b.Helper()
	b.now = b.now.Add(d)
	b.check()
}

// counts are the statements that counted a join.
func (b *joinBench) counts() (n int) {
	for _, s := range b.source.asked {
		if strings.HasPrefix(s, "WITH") {
			n++
		}
	}
	return n
}

func TestARunFindsTheJoinsOfATable(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	told := b.told()
	require.Len(t, told, 1, "the shops may match by chance")
	j := told["customer_id"]
	assert.Equal(t, b.customers.ID, j.To.ID)
	assert.Equal(t, []string{"id"}, j.ToColumns)
	assert.Equal(t, "the name fits and the values are there", j.Why)
	assert.Equal(t, "shop", j.Source)
	assert.True(t, b.now.Equal(j.CheckedAt))
	assert.NotContains(t, b.facts(b.orders), `["customer_id"]`, "a join is no measurement of a column")
	assert.Equal(t, 2, b.counts())

	b.next(time.Hour)
	assert.Zero(t, b.counts(), "it was looked at an hour ago")
	assert.Len(t, b.told(), 1, "what is measured of the columns takes no join away")
	b.next(24 * time.Hour)
	assert.Equal(t, 2, b.counts())
	assert.Len(t, b.told(), 1)
}

func TestPeoplesSQLSettlesAJoin(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.seen = []joinfinder.Seen{b.places("shop_id")}
	b.check()
	assert.Equal(t, "also joined this way in the view shop.open_orders", b.told()["shop_id"].Why)
	assert.Empty(t, b.told(*b.shops.MRN)["shop_id"], "who may not view the other table is told nothing")
	assert.Empty(t, b.told(*b.orders.MRN))

	// The place is the customers' table here, so whoever may not view that loses the join to it as well
	told := b.told(*b.customers.MRN)
	assert.Equal(t, "also joined this way in a query", told["shop_id"].Why)
	assert.Len(t, told, 1)

	b.unseen = errors.New("no answer")
	b.now = b.now.Add(24 * time.Hour)
	require.Error(t, b.checker.Check(context.Background(), "shop"))
	assert.Contains(t, b.told(), "shop_id", "not seen this time says nothing")
	b.unseen, b.seen = nil, nil
	b.next(0)
	assert.NotContains(t, b.told(), "shop_id", "the place is gone, and with it what it added")
	assert.Contains(t, b.told(), "customer_id")

	// The other way round
	b.seen = []joinfinder.Seen{b.places("customer_id")}
	b.next(24 * time.Hour)
	assert.Empty(t, b.told(), "people join it to another table")
	b.seen = nil
	b.next(24 * time.Hour)
	assert.Contains(t, b.told(), "customer_id")
}

func TestAWitnessThatIsGoneTellsNothing(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	place := b.table("open_orders", "id integer")
	seen := b.places("shop_id")
	seen.Asset = place.ID
	b.seen = []joinfinder.Seen{seen}
	b.check()
	require.Contains(t, b.told(), "shop_id")
	b.exec("DELETE FROM assets WHERE id = $1", place.ID)
	assert.NotContains(t, b.told(), "shop_id")
}

func TestATableNobodyQueriesIsSettledDailyAndCountedMonthly(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	for i := range b.source.tables {
		b.source.tables[i].Queries = 0
	}
	b.check()
	require.Equal(t, 2, b.counts())
	b.seen = []joinfinder.Seen{b.places("shop_id")}
	b.next(24 * time.Hour)
	assert.Zero(t, b.counts())
	assert.Contains(t, b.told(), "shop_id")
	b.joinTable("couriers", "id integer!")
	b.next(24 * time.Hour)
	assert.Equal(t, 2, b.counts(), "another table may be the one that is meant")
	b.next(31 * 24 * time.Hour)
	assert.Equal(t, 2, b.counts())
}

func TestWhatNoLongerFitsAJoinIsDeleted(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(b *joinBench){
		"the other table is gone":  func(b *joinBench) { b.exec("DELETE FROM assets WHERE id = $1", b.customers.ID) },
		"its column has a type":    func(b *joinBench) { b.schema(b.customers, "id text!") },
		"the column has a type":    func(b *joinBench) { b.schema(b.orders, "id integer!", "customer_id text") },
		"the column is gone":       func(b *joinBench) { b.schema(b.orders, "id integer!") },
		"the other column is held": func(b *joinBench) { b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, b.customers.ID) },
		"the source declares it": func(b *joinBench) {
			b.exec(`UPDATE assets SET metadata = '{"schema": "shop", "foreign_keys": [{"columns": ["customer_id"], "referenced_table": "customers", "referenced_columns": ["id"]}]}' WHERE id = $1`, b.orders.ID)
		},
		"it is old": func(b *joinBench) { b.now = b.now.Add(toldAge + time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			b := newJoinBench(t)
			b.check()
			require.Contains(t, b.told(), "customer_id")
			kept := func() (n int) {
				require.NoError(t, b.db.QueryRow(context.Background(), `SELECT count(*) FROM asset_facts WHERE kind = 'join' AND field_path = '["customer_id"]'`).Scan(&n))
				return n
			}
			require.Equal(t, 1, kept())
			change(b)
			assert.NotContains(t, b.told(), "customer_id")
			assert.Zero(t, kept())
		})
	}
}

// schema replaces the columns the catalogue has of a table.
func (b *joinBench) schema(a *asset.Asset, columns ...string) {
	b.Helper()
	b.exec(`UPDATE assets SET schema = jsonb_build_object('columns', $2::text) WHERE id = $1`, a.ID, schemaOf(columns...)["columns"])
}

func TestWhatIsNotCountedForAJoin(t *testing.T) {
	t.Parallel()
	big := int64(maxTableRows + 1)
	for name, c := range map[string]struct {
		change func(b *joinBench)
		left   int
	}{
		"nothing":        {func(*joinBench) {}, 2},
		"a large table":  {func(b *joinBench) { b.source.tables[2].RowCount = &big }, 0},
		"a large other":  {func(b *joinBench) { b.source.tables[0].RowCount = &big }, 1},
		"a marked table": {func(b *joinBench) { b.exec(`UPDATE assets SET tags = '{confidential}' WHERE id = $1`, b.orders.ID) }, 0},
		"a described column": {func(b *joinBench) {
			b.exec(`INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, '', 'customer_id', true)`, b.orders.ID)
		}, 1},
		"a declared key": {func(b *joinBench) {
			b.exec(`UPDATE assets SET metadata = '{"schema": "shop", "foreign_keys": [{"columns": ["customer_id"], "referenced_table": "customers"}]}' WHERE id = $1`, b.orders.ID)
		}, 1},
		"another engine": {func(b *joinBench) {
			for i := range b.source.tables {
				b.source.tables[i].Plugin = "mysql"
			}
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			b := newJoinBench(t)
			c.change(b)
			b.check()
			assert.Equal(t, c.left, b.counts())
		})
	}
}

func TestATableThatMayNotBeReadStandsInTheWay(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	other := b.joinTable("customer", "id integer!", "town text")
	b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, other.ID)
	b.check()
	assert.NotContains(t, b.told(), "customer_id", "it may be the one that is meant")
}

func TestACountThatFailsLeavesWhatIsKnown(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	require.Contains(t, b.told(), "customer_id")
	first := b.told()["customer_id"].CheckedAt
	for _, failure := range []error{dataquery.ErrCheckFailed, dataquery.ErrCheckRefused, dataquery.ErrCheckUnplanned, dataquery.ErrCheckBusy, dataquery.ErrCheckTableBusy, dataquery.ErrCheckTimeout} {
		b.source.answer = func(statement string) error {
			if strings.HasPrefix(statement, "WITH") {
				return failure
			}
			return nil
		}
		b.next(24 * time.Hour)
		require.Contains(t, b.told(), "customer_id", failure.Error())
		assert.True(t, first.Equal(b.told()["customer_id"].CheckedAt), "it is as old as the count")
	}
	b.source.answer = nil
	b.next(24 * time.Hour)
	assert.Zero(t, b.counts(), "one that was too slow is left alone")
	b.next(unusedAge)
	assert.Equal(t, 2, b.counts())
	assert.False(t, first.Equal(b.told()["customer_id"].CheckedAt))
}

func TestATableSomebodyChangesHoldsUpNoOtherJoin(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	for i := range 6 {
		b.joinTable(fmt.Sprintf("visits%d", i), "id integer!", "shop_id integer")
	}
	b.source.answer = func(s string) error {
		// Its own count goes well, so only those of two tables find it busy
		if strings.HasPrefix(s, "WITH") && strings.Contains(s, "shop.shops") {
			return dataquery.ErrCheckTableBusy
		}
		return nil
	}
	asked := func() (n int) {
		for _, s := range b.source.asked {
			if strings.HasPrefix(s, "WITH") && strings.Contains(s, "shop.shops") {
				n++
			}
		}
		return n
	}
	b.check()
	assert.Contains(t, b.told(), "customer_id")
	assert.Equal(t, maxFailures, asked(), "it isn't asked over and over")
	b.next(time.Minute)
	assert.Equal(t, maxFailures, asked(), "the next run tries again")
	assert.Equal(t, maxFailures, b.counts(), "and counts nothing else anew")
	b.source.answer = nil
	b.next(time.Minute)
	assert.Equal(t, 7, asked())
	b.next(time.Minute)
	assert.Zero(t, b.counts())
}

func TestASourceSwitchedOffKeepsNoJoin(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	require.NotEmpty(t, b.told())
	b.source.off = true
	b.check()
	var n int
	require.NoError(t, b.db.QueryRow(context.Background(), "SELECT count(*) FROM asset_facts").Scan(&n))
	assert.Zero(t, n)
}

func TestAJoinIsToldOnlyWhileTheSourceOfBothTablesIsChecked(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	off := `UPDATE ingestion_schedules SET check_tables = false WHERE name = `
	b.exec(off + `'staging'`)
	for name, table := range map[string]*asset.Asset{"the table": b.orders, "the other table": b.customers} {
		t.Run(name+" is in one that is switched off", func(t *testing.T) {
			b.T = t
			require.Contains(t, b.told(), "customer_id")
			move := `UPDATE asset_schedules SET schedule_id = (SELECT id FROM ingestion_schedules WHERE name = $2) WHERE asset_id = $1`
			b.exec(move, table.ID, "staging")
			assert.NotContains(t, b.told(), "customer_id")
			b.exec(move, table.ID, "shop")
		})
	}
	b.T = t
	for name, change := range map[string]string{"off": `check_tables = false`, "no queries": `queryable = false`} {
		t.Run(name, func(t *testing.T) {
			b.T = t
			require.Contains(t, b.told(), "customer_id")
			b.exec(`UPDATE ingestion_schedules SET ` + change + ` WHERE name = 'shop'`)
			assert.Empty(t, b.told())
			b.exec(`UPDATE ingestion_schedules SET queryable = true, check_tables = true WHERE name = 'shop'`)
		})
	}
	b.exec(`UPDATE ingestion_schedules SET check_tables = NULL`)
	assert.Contains(t, b.told(), "customer_id", "nobody chose, and it is on by default")
}

func TestTheColumnsOfASiblingKey(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	payments := b.joinTable("payments", "id integer!", "customer_id integer")
	b.exec(`UPDATE assets SET metadata = '{"schema": "shop", "foreign_keys": [{"columns": ["customer_id"], "referenced_table": "shop.customers", "referenced_columns": ["id"]}]}' WHERE id = $1`, payments.ID)
	b.seen = []joinfinder.Seen{{A: joinfinder.Side{Table: b.orders.ID, Columns: []string{"customer_id"}}, B: joinfinder.Side{Table: payments.ID, Columns: []string{"customer_id"}}, Where: "a view"}}
	b.check()
	assert.Contains(t, b.told(), "customer_id", "both refer to the customers, one by a declared key")
}

func TestMergedCounts(t *testing.T) {
	t.Parallel()
	row := func(at int, standings ...joinfinder.Standing) joinRow {
		r := joinRow{assetID: "orders", columns: []string{"customer_id"}, at: time.Unix(int64(at), 0)}
		for i, s := range standings {
			r.joins = append(r.joins, joinFact{To: string(rune('a' + i)), ToColumns: []string{"id"}, Counted: s})
		}
		return r
	}
	const fact, dropped, open = joinfinder.Fact, joinfinder.Dropped, joinfinder.NotChecked
	for name, c := range map[string]struct {
		kept, counted []joinRow
		stays         bool
		want          []joinRow
	}{
		"a new count":                 {[]joinRow{row(1, fact)}, []joinRow{row(2, fact)}, false, []joinRow{row(2, fact)}},
		"the values are gone":         {[]joinRow{row(1, fact)}, []joinRow{row(2, dropped)}, false, nil},
		"not counted":                 {[]joinRow{row(1, fact)}, []joinRow{row(2, open)}, false, []joinRow{row(1, fact)}},
		"a new table not counted":     {[]joinRow{row(1, fact)}, []joinRow{row(2, fact, open)}, false, []joinRow{row(2, fact, open)}},
		"nothing known, nothing said": {nil, []joinRow{row(2, open)}, false, nil},
		"never counted either":        {[]joinRow{row(1, joinfinder.Guess, open)}, []joinRow{row(2, joinfinder.Guess, open)}, false, []joinRow{row(2, joinfinder.Guess, open)}},
		"no longer proposed":          {[]joinRow{row(1, fact)}, nil, false, nil},
		"not reached":                 {[]joinRow{row(1, fact)}, nil, true, []joinRow{row(1, fact)}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, c.want, merged(c.kept, c.counted, func(joinRow) bool { return c.stays }))
		})
	}
}

// timesOut has the counts of joins from some tables take too long.
func (b *joinBench) timesOut(from ...string) {
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) && slices.ContainsFunc(from, func(t string) bool { return strings.Contains(statement, "shop."+t) }) {
			return dataquery.ErrCheckTimeout
		}
		return nil
	}
}

func TestOneSlowJoinHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) && strings.Contains(statement, "shop.shops") {
			return dataquery.ErrCheckTimeout
		}
		return nil
	}
	b.schema(b.orders, "id integer!", "shop_id integer", "customer_id integer")
	b.check()
	assert.Contains(t, b.told(), "customer_id", "it is of the same table")
	b.next(24 * time.Hour)
	assert.Equal(t, 1, b.counts(), "the slow one is left alone")
	b.next(unusedAge)
	assert.Equal(t, 2, b.counts())
}

func TestAJoinSoonTooOldIsCountedBeforeAnythingNew(t *testing.T) {
	t.Parallel()
	first := func(b *joinBench) string {
		i := slices.IndexFunc(b.source.asked, isJoinCount)
		require.GreaterOrEqual(b, i, 0)
		return b.source.asked[i]
	}
	for _, c := range []struct {
		after time.Duration
		old   bool
	}{{lapsingAge - time.Hour, false}, {lapsingAge, true}} {
		b := newJoinBench(t)
		b.check()
		require.Contains(t, b.told(), "customer_id")
		b.joinTable("log", "id integer!", "customer_id integer")
		b.exec(`INSERT INTO shop.log SELECT n, (n % 150 + 1) * (n % 150 + 1) + 7 FROM generate_series(1, 900) n`)
		b.next(c.after)
		assert.Equal(t, c.old, strings.Contains(first(b), "shop.orders"), "%s: %s", c.after, first(b))
	}
}

func TestACountThatKeepsFailingDoesNotGoFirstEveryDay(t *testing.T) {
	t.Parallel()
	now := time.Now()
	orders := &joinfinder.Table{ID: "orders"}
	key := keyOf(orders, []string{"customer_id"})
	turn := func(tried joinTry) joinfinder.Due {
		c := &joinCounter{before: map[string]joinTry{key: tried}, tried: map[string]joinTry{}, counted: map[string]time.Time{key: now.Add(-lapsingAge - 24*time.Hour)}, now: now, again: minAge}
		_, due := c.Turn(orders, []string{"customer_id"})
		return due
	}
	assert.Equal(t, joinfinder.IsDue, turn(joinTry{At: now.Add(-24 * time.Hour), Open: true}))
	assert.Equal(t, joinfinder.Lapses, turn(joinTry{At: now.Add(-triedAge), Open: true}))
	assert.Equal(t, joinfinder.NotDue, turn(joinTry{At: now.Add(-24 * time.Hour), Slow: true}))
}

func TestTheRunEndsAfterThreeSlowCountsInARow(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	var logs []string
	for i := range 5 {
		logs = append(logs, fmt.Sprintf("log_%c", 'a'+i))
		b.joinTable(logs[i], "id integer!", "customer_id integer")
	}
	// Those of orders are counted between the first two and the rest
	t0 := b.source.tables
	b.source.tables = slices.Concat(t0[:2], t0[3:5], t0[2:3], t0[5:])
	b.timesOut(logs...)
	b.check()
	assert.Equal(t, 7, b.counts(), "the two of orders were answered, so it starts again")
	b.source.tables = slices.Concat(t0[:2], t0[3:], t0[2:3])
	b.exec(`DELETE FROM asset_facts`)
	b.check()
	assert.Equal(t, 3, b.counts())
	b.next(time.Hour)
	assert.Zero(t, b.counts(), "a source with enough to do is left alone")
	b.next(24 * time.Hour)
	assert.Equal(t, 4, b.counts(), "two more slow ones and those of orders")
	assert.Contains(t, b.told(), "customer_id")
}

func TestARunThatBrokeOffGoesOnAtTheNext(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) {
			return dataquery.ErrCheckUnplanned
		}
		return nil
	}
	b.check()
	assert.Equal(t, 1, b.counts())
	b.source.answer = nil
	b.next(time.Minute)
	assert.Equal(t, 2, b.counts())
	b.next(time.Minute)
	assert.Zero(t, b.counts())
}

// look is what is kept of the last look for joins.
func (b *joinBench) look() joinLook {
	b.Helper()
	l, err := b.checker.store.joinLook(context.Background(), "shop")
	require.NoError(b, err)
	return l
}

// often is a shop with many tables that each refer to the customers.
func often(t *testing.T, tables int) *joinBench {
	t.Helper()
	b := newJoinBench(t)
	for i := range tables {
		b.joinTable(fmt.Sprintf("log_%c%c", 'a'+i/26, 'a'+i%26), "id integer!", "customer_id integer")
	}
	return b
}

// timeIsOver is a context whose deadline passes when end is called, however slow the machine is, and for those made from it before end returns.
type timeIsOver struct {
	context.Context
	mu    sync.Mutex
	over  chan struct{}
	after map[*func()]bool
}

func (c *timeIsOver) Done() <-chan struct{} { return c.over }

func (c *timeIsOver) Err() error {
	select {
	case <-c.over:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// AfterFunc is what the context package asks for before it waits in a goroutine.
func (c *timeIsOver) AfterFunc(f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.after[&f] = true
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		waited := c.after[&f]
		delete(c.after, &f)
		return waited
	}
}

func (c *timeIsOver) end() {
	c.mu.Lock()
	if c.Err() == nil {
		close(c.over)
	}
	all := c.after
	c.after = map[*func()]bool{}
	c.mu.Unlock()
	for f := range all {
		(*f)()
	}
}

func TestARunWhoseTimeIsOverIsNotMadeAgainAtOnce(t *testing.T) {
	b := newJoinBench(t)
	ctx := &timeIsOver{Context: context.Background(), over: make(chan struct{}), after: map[*func()]bool{}}
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) {
			ctx.end()
			return ctx.Err()
		}
		return nil
	}
	require.NoError(t, b.checker.Check(ctx, "shop"))
	assert.Equal(t, 1, b.counts())
	assert.False(t, b.look().Broken)
	b.source.answer = nil
	b.next(time.Hour)
	assert.Zero(t, b.counts(), "a slow source got a run each time")
	b.next(24 * time.Hour)
	assert.Contains(t, b.told(), "customer_id")
}

func TestAServerThatStopsGoesOnAtTheNextRun(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	ctx, stop := context.WithCancel(context.Background())
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) {
			stop()
			return ctx.Err()
		}
		return nil
	}
	_ = b.checker.Check(ctx, "shop")
	assert.True(t, b.look().Broken)
	b.source.answer = nil
	b.next(time.Minute)
	assert.Contains(t, b.told(), "customer_id")

	b = newJoinBench(t)
	ctx, stop = context.WithCancel(context.Background())
	b.unseen = context.Canceled
	see := b.checker.seen
	b.checker.seen = func(ctx context.Context, named []sqlwitness.Table) ([]joinfinder.Seen, error) {
		stop()
		return see(ctx, named)
	}
	_ = b.checker.Check(ctx, "shop")
	b.unseen, b.checker.seen = nil, see
	b.next(time.Minute)
	assert.Contains(t, b.told(), "customer_id", "nothing had been asked")
}

func TestASourceIsAskedSoMuchADayHoweverManyRunsItHas(t *testing.T) {
	t.Parallel()
	b := often(t, 1)
	broken := func(statement string) error {
		if isJoinCount(statement) {
			return dataquery.ErrCheckUnplanned
		}
		return nil
	}
	b.source.answer = broken
	b.check()
	l := b.look()
	require.True(t, l.Broken)
	require.Positive(t, l.Asked)
	require.Less(t, l.Asked, 5)
	l.Asked = maxAsked - 1
	require.NoError(t, b.checker.store.saveLook(context.Background(), "shop", b.orders.ID, l))
	b.next(time.Minute)
	assert.Equal(t, maxAsked, b.look().Asked)
	for range 3 {
		b.next(time.Minute)
		assert.Zero(t, b.counts(), "it goes on at once, but not past the total of a day")
	}
	b.source.answer = nil
	b.next(24 * time.Hour)
	assert.Contains(t, b.told(), "customer_id")
}

func TestCountsThatCannotBeKeptAreNotMadeAgainAtOnce(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.exec(`CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'the disk is full'; END $$`)
	b.exec(`CREATE TRIGGER no BEFORE INSERT ON asset_facts FOR EACH ROW WHEN (NEW.kind = 'join' AND NEW.field_path <> '') EXECUTE FUNCTION no()`)
	require.Error(t, b.checker.Check(context.Background(), "shop"))
	assert.Equal(t, 2, b.counts())
	b.exec(`DROP TRIGGER no ON asset_facts`)
	b.next(time.Hour)
	assert.Zero(t, b.counts())
	b.next(24 * time.Hour)
	assert.Contains(t, b.told(), "customer_id")
}

func TestTheTablesUsedMostAreLookedAtUntilThereAreTooManyColumns(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	ts := JoinReader{b.reader}.tables()
	for most, want := range map[int]int{1: 0, 2: 1, 3: 2, 5: 2, 6: 3} {
		got, err := ts.knowMost(context.Background(), "shop", b.source.tables, most)
		require.NoError(t, err)
		assert.Len(t, got, want, "%d columns", most)
	}
}

// newTreeBench is a shop whose categories are in one another.
func newTreeBench(t *testing.T) (*joinBench, func() (told, kept bool)) {
	t.Helper()
	b := &joinBench{bench: newBench(t)}
	b.orders = b.joinTable("categories", "id integer!", "parent_category_id integer")
	b.exec(`INSERT INTO shop.categories SELECT n * n + 7, (n % 150 + 1) * (n % 150 + 1) + 7 FROM generate_series(1, 900) n`)
	b.checker.seen = func(context.Context, []sqlwitness.Table) ([]joinfinder.Seen, error) { return nil, nil }
	return b, func() (told, kept bool) {
		// Kept is asked first, since telling deletes what no longer holds
		require.NoError(t, b.db.QueryRow(context.Background(), `SELECT EXISTS (SELECT FROM asset_facts WHERE kind = 'join' AND field_path <> '')`).Scan(&kept))
		_, told = b.told()["parent_category_id"]
		return told, kept
	}
}

// waysToMark are the ways to say that something of a table is sensitive, on the column that refers and on the one referred to.
func waysToMark() map[string]func(b *joinBench, a *asset.Asset, column string) {
	return map[string]func(b *joinBench, a *asset.Asset, column string){
		"a tag": func(b *joinBench, a *asset.Asset, _ string) {
			b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, a.ID)
		},
		"a marked column": func(b *joinBench, a *asset.Asset, column string) {
			b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, $2, true)`, a.ID, column)
		},
		"a described column": func(b *joinBench, a *asset.Asset, column string) {
			b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ($1, $2, 'Confidential.')`, a.ID, column)
		},
		"a table's description": func(b *joinBench, a *asset.Asset, _ string) {
			b.exec(`UPDATE assets SET user_description = 'One row for each address. Confidential.' WHERE id = $1`, a.ID)
		},
		"a glossary term": func(b *joinBench, a *asset.Asset, _ string) {
			b.exec(`INSERT INTO glossary_terms (name, definition) VALUES ('Personal data', 'x')`)
			b.exec(`INSERT INTO asset_terms (asset_id, glossary_term_id, source) SELECT $1, id, 'user' FROM glossary_terms`, a.ID)
		},
	}
}

// What a table is about closes its counts and values and not its joins, on either side. A mark closes both.
func TestWhatADescriptionClosesOfATable(t *testing.T) {
	t.Parallel()
	for description, told := range map[string]bool{"One row for each address.": true, "Their emails and phone numbers.": true, "Confidential.": false, "One row for each address. Please do not share.": false} {
		for _, column := range []string{"description", "user_description"} {
			for _, side := range []string{"orders", "customers"} {
				t.Run(description+" "+column+" "+side, func(t *testing.T) {
					b := newJoinBench(t)
					a := map[string]*asset.Asset{"orders": b.orders, "customers": b.customers}[side]
					b.exec(`UPDATE assets SET `+column+` = $2 WHERE id = $1`, a.ID, description)
					b.check()
					if told {
						assert.Contains(t, b.told(), "customer_id")
					} else {
						assert.NotContains(t, b.told(), "customer_id")
					}
					assert.Empty(t, b.facts(a), "its counts")
				})
			}
		}
	}
}

func TestAMarkOnEitherSideOfATableThatRefersToItself(t *testing.T) {
	t.Parallel()
	for name, mark := range waysToMark() {
		for _, column := range []string{"id", "parent_category_id"} {
			t.Run(name+" "+column, func(t *testing.T) {
				b, state := newTreeBench(t)
				b.check()
				told, kept := state()
				require.True(t, told && kept)
				mark(b, b.orders, column)
				told, _ = state()
				assert.False(t, told)
				_, kept = state()
				assert.False(t, kept)

				b.next(24 * time.Hour)
				assert.Zero(t, b.counts())

				b, state = newTreeBench(t)
				b.source.answer = func(statement string) error {
					if isJoinCount(statement) {
						mark(b, b.orders, column)
					}
					return nil
				}
				b.check()
				require.Equal(t, 1, b.counts())
				told, kept = state()
				assert.False(t, told || kept, "marked while it was counted")
			})
		}
	}
}

func TestAMarkIsHeededFromTheNextStatementOn(t *testing.T) {
	t.Parallel()
	for name, mark := range waysToMark() {
		t.Run(name, func(t *testing.T) {
			b := newJoinBench(t)
			b.source.answer = func(statement string) error {
				if isJoinCount(statement) && b.counts() == 1 {
					mark(b, b.orders, "shop_id")
				}
				return nil
			}
			b.check()
			assert.Equal(t, 1, b.counts(), "the shops are not asked for any more")
		})
	}
}

func TestASourceWithoutTablesOrWithAnotherPluginKeepsNoJoin(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(b *joinBench){
		"no tables": func(b *joinBench) { b.source.tables = nil },
		"another plugin": func(b *joinBench) {
			for i := range b.source.tables {
				b.source.tables[i].Plugin = "mysql"
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newJoinBench(t)
			b.check()
			require.NotEmpty(t, b.told())
			change(b)
			b.next(time.Hour)
			assert.Empty(t, b.told())
		})
	}
}

// failingMarks fails for one table.
type failingMarks struct {
	Marks
	of string
}

func (f failingMarks) ListFieldAnnotationsOf(ctx context.Context, ids []string) (map[string][]assetdetail.FieldAnnotation, error) {
	if slices.Contains(ids, f.of) {
		return nil, errors.New("no answer")
	}
	return f.Marks.ListFieldAnnotationsOf(ctx, ids)
}

func TestAnErrorAboutATableSomebodyMayNotViewIsNotTold(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.check()
	require.NotEmpty(t, b.told())
	b.reader.marks = failingMarks{b.marks, b.customers.ID}
	assert.Empty(t, b.told(*b.customers.MRN))
}

func TestAJoinWhoseCountPanicsLeavesTheMeasuringAndTheLock(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.source.answer = func(statement string) error {
		if strings.HasPrefix(statement, "WITH") {
			panic("the row of Ada")
		}
		return nil
	}
	require.ErrorIs(t, b.checker.Check(context.Background(), "shop"), fault.Err)
	assert.NotEmpty(t, b.facts(b.orders), "what was measured before is kept")
	assert.Zero(t, b.db.Stat().AcquiredConns())
	b.source.answer = nil
	b.next(24 * time.Hour)
	assert.Contains(t, b.told(), "customer_id")
}

func TestACountThatBrokeInMarmotHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.source.answer = func(statement string) error {
		if strings.HasPrefix(statement, "WITH") && strings.Contains(statement, "shop_id") {
			return fault.Err
		}
		return nil
	}
	b.check()
	assert.Contains(t, b.told(), "customer_id")
}

// A question about one table is no reason to count the joins of all others again every day.
func TestOnlyJoinsOfAQueriedTableAreCountedDaily(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.joinTable("parcels", "id integer!", "carrier_id integer")
	b.joinTable("carriers", "id integer!")
	b.exec(`INSERT INTO shop.carriers SELECT n * n + 11 FROM generate_series(1, 80) n`)
	b.exec(`INSERT INTO shop.parcels SELECT n, (n % 70 + 1) * (n % 70 + 1) + 11 FROM generate_series(1, 500) n`)
	for i := range b.source.tables {
		b.source.tables[i].Queries = 0
	}
	b.check()
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	require.Empty(t, b.source.asked)
	for _, asked := range []*asset.Asset{b.customers, b.orders} {
		for i := range b.source.tables {
			b.source.tables[i].Queries = 0
			if b.source.tables[i].AssetID == asked.ID {
				b.source.tables[i].Queries = 1
			}
		}
		b.now = b.now.Add(24 * time.Hour)
		b.check()
		assert.Positive(t, b.counts(), "its own and those that point to it")
		for _, other := range []string{"shop.parcels", "shop.carriers"} {
			assert.NotContains(t, strings.Join(b.source.asked, ";"), other)
		}
	}
}

// A name alone may tie tables of two databases, which no statement can read together.
func TestJoinsStayInOneDatabase(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	for i := range b.source.tables {
		b.source.tables[i].Database = "shop"
		if b.source.tables[i].AssetID == b.customers.ID {
			b.source.tables[i].Database = "crm"
		}
	}
	b.check()
	assert.Empty(t, b.told())
	for _, s := range b.source.asked {
		assert.False(t, strings.HasPrefix(s, "WITH") && strings.Contains(s, "customers"), s)
	}
}

// Two databases of a server often have a schema of one name, and a table in one says nothing of the tables in the other.
func TestAnotherDatabaseLeavesJoinsAlone(t *testing.T) {
	t.Parallel()
	b := &joinBench{bench: newBench(t)}
	b.checker.seen = func(context.Context, []sqlwitness.Table) ([]joinfinder.Seen, error) { return nil, nil }
	b.joinTable("users", "id uuid!")
	b.orders = b.joinTable("notes", "id uuid!", "written_by uuid")
	for _, name := range []string{"invoices", "payments"} {
		b.joinTable(name, "id uuid!")
	}
	for i, database := range []string{"app", "app", "billing", "billing"} {
		b.source.tables[i].Database = database
	}
	b.source.together = func(tables []dataquery.CheckTable) error {
		if len(tables) == 2 && tables[0].Database != tables[1].Database {
			return dataquery.ErrCheckRefused
		}
		return nil
	}
	b.exec(`INSERT INTO shop.users SELECT gen_random_uuid() FROM generate_series(1, 50)`)
	b.exec(`INSERT INTO shop.notes SELECT gen_random_uuid(), id FROM shop.users`)
	b.exec(`INSERT INTO shop.invoices SELECT gen_random_uuid() FROM generate_series(1, 50)`)
	b.exec(`INSERT INTO shop.payments SELECT gen_random_uuid() FROM generate_series(1, 50)`)
	b.check()
	assert.Contains(t, b.told(), "written_by")
	assert.Zero(t, b.source.refused, "no statement for two databases is made")
}

func TestATableIsNoCopyOfOneInAnotherDatabase(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.exec(`TRUNCATE shop.orders`)
	b.joinTable("staff", "id integer!", "town text")
	b.joinTable("staff_new", "id integer!", "town text")
	b.orders = b.joinTable("visits", "id integer!", "staff_new_id integer")
	b.exec(`INSERT INTO shop.staff_new SELECT n * n + 7, 'x' FROM generate_series(1, 200) n`)
	b.exec(`INSERT INTO shop.visits SELECT n, (n % 150 + 1) * (n % 150 + 1) + 7 FROM generate_series(1, 900) n`)
	for i := range b.source.tables {
		b.source.tables[i].Database = "app"
		if strings.HasSuffix(b.source.tables[i].From, ".staff") {
			b.source.tables[i].Database = "archive"
		}
	}
	b.check()
	assert.Contains(t, b.told(), "staff_new_id")
}
