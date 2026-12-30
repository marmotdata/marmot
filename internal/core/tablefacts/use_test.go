package tablefacts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
)

// counting is a source that counts scans, Marmot's own too.
type counting struct {
	*database
	b        *bench
	counters map[string]int64
	// tuples are the rows read and index the scans of an index, and unseen the tables read where nobody counts.
	tuples, index map[string]int64
	unseen        map[string]bool
	// marks are what the counters are of.
	marks map[string]string
	// reads is how often the counters were read and unread what goes wrong with that.
	reads  int
	unread error
	// own is how many scans a statement of Marmot's is.
	own int64
	// rows is how many each table has, all of which such a statement reads.
	rows int64
	// slow are tables whose statements are given up, each after so long.
	slow map[string]time.Duration
	// unplanned makes them give up before the statement runs, so that they are tried again the next day.
	unplanned bool
	// changing are tables somebody is changing whenever Marmot asks.
	changing map[string]bool
	// late is how long Marmot's own scans take to be in the counters.
	late    time.Duration
	pending []lateScan
	// beside happens once while a statement of Marmot's is under way.
	beside func()
	// unrun is what goes wrong with statements before they run.
	unrun error
	// looked are the tables Marmot asked about, in order.
	looked []string
}

func (c *counting) TableScans(context.Context, string) (map[string]dataquery.Scanned, error) {
	if c.off {
		return nil, dataquery.ErrCheckOff
	}
	c.reads++
	if c.unread != nil {
		return nil, c.unread
	}
	c.pending = slices.DeleteFunc(c.pending, func(l lateScan) bool {
		if time.Since(l.at) < c.late {
			return false
		}
		c.counters[l.table] += c.own
		c.tuples[l.table] += c.rows
		return true
	})
	out := map[string]dataquery.Scanned{}
	for id, n := range c.counters {
		out[id] = dataquery.Scanned{Count: n, Mark: c.marks[id], Tuples: c.tuples[id], Index: c.index[id], Unseen: c.unseen[id]}
	}
	return out, nil
}

func (c *counting) RunCheck(ctx context.Context, source, statement string, most int64, budget *int64, tables ...dataquery.CheckTable) (*dataquery.QueryResult, error) {
	if beside := c.beside; beside != nil {
		c.beside = nil
		beside()
	}
	for _, t := range tables {
		c.looked = append(c.looked, t.AssetID)
		if c.unrun != nil {
			continue
		}
		// One that was refused at its plan or for a lock did not run, and to plan what Marmot writes adds nothing
		if c.changing[t.AssetID] {
			return nil, dataquery.ErrCheckTableBusy
		}
		if d := c.slow[t.AssetID]; d > 0 && c.unplanned {
			c.b.now = c.b.now.Add(d)
			return nil, dataquery.ErrCheckUnplanned
		}
		if c.late > 0 {
			c.pending = append(c.pending, lateScan{t.AssetID, time.Now()})
		} else {
			c.counters[t.AssetID] += c.own
			c.tuples[t.AssetID] += c.rows
		}
		if d := c.slow[t.AssetID]; d > 0 {
			c.b.now = c.b.now.Add(d)
			return nil, dataquery.RanError{Err: dataquery.ErrCheckTimeout}
		}
	}
	if c.unrun != nil {
		return nil, c.unrun
	}
	return c.database.RunCheck(ctx, source, statement, most, budget, tables...)
}

type lateScan struct {
	table string
	at    time.Time
}

func newCounting(t *testing.T) (*bench, *counting) {
	t.Helper()
	b := newBench(t)
	c := &counting{database: b.source, b: b, counters: map[string]int64{}, tuples: map[string]int64{}, index: map[string]int64{}, unseen: map[string]bool{}, rows: 20, marks: map[string]string{}, own: 3, slow: map[string]time.Duration{}}
	b.checker.checks, b.checker.lag = c, 0
	return b, c
}

// counted is a table with rows whose source counts its scans. Nobody queries it through Marmot.
func (c *counting) counted(name string, counter int64) *asset.Asset {
	c.b.Helper()
	a := c.b.table(name, "id integer", "status text")
	c.b.exec("INSERT INTO shop." + name + " SELECT n, 'paid' FROM generate_series(1, 20) n")
	last := &c.tables[len(c.tables)-1]
	last.Queries, last.Plugin = 0, "postgresql"
	c.counters[a.ID] = counter
	return a
}

// lots makes many tables at once, called t1, t2 and so on by their assets.
func (c *counting) lots(many int) {
	c.b.Helper()
	// Not all at once, as each takes a lock
	for from := 1; from <= many; from += 1000 {
		c.b.exec(fmt.Sprintf(`DO $$ BEGIN FOR n IN %d..%d LOOP EXECUTE format('CREATE UNLOGGED TABLE shop.parts_%%s AS SELECT i AS id, ''paid''::text AS status FROM generate_series(1, 20) i', n); END LOOP; END $$`, from, min(from+999, many)))
	}
	c.b.exec(`INSERT INTO assets (id, name, mrn, type, providers, schema, created_by, tags, created_at)
		SELECT 't' || n, 'parts_' || n, 'mrn://asset/table/postgresql/db.shop.parts_' || n, 'Table', '{PostgreSQL}', $1, 'test', '{}', '2026-12-01' FROM generate_series(1, $2::int) n`, schemaOf("id integer", "status text"), many)
	for n := range many {
		name := fmt.Sprintf("parts_%d", n+1)
		c.tables = append(c.tables, dataquery.CheckTable{AssetID: fmt.Sprintf("t%d", n+1), MRN: "mrn://asset/table/postgresql/db.shop." + name, From: "shop." + name, Plugin: "postgresql"})
	}
}

// run is a pipeline run some time after the last, and gives the tables Marmot asked about.
func (c *counting) run(later time.Duration) map[string]bool {
	c.b.Helper()
	c.b.now, c.looked = c.b.now.Add(later), nil
	c.b.check()
	out := map[string]bool{}
	for _, id := range c.looked {
		out[id] = true
	}
	return out
}

type usedRow struct {
	counter int64
	perDay  float64
	last    *time.Time
	unsure  bool
	since   time.Time
	seen    int64
}

func (b *bench) uses() map[string]usedRow {
	b.Helper()
	rows, err := b.db.Query(context.Background(), "SELECT asset_id, counter, per_day, last_read, unsure, since, seen FROM asset_use")
	require.NoError(b, err)
	defer rows.Close()
	out := map[string]usedRow{}
	for rows.Next() {
		var id string
		var u usedRow
		require.NoError(b, rows.Scan(&id, &u.counter, &u.perDay, &u.last, &u.unsure, &u.since, &u.seen))
		out[id] = u
	}
	require.NoError(b, rows.Err())
	return out
}

const day = 24 * time.Hour

func TestWhatMarmotScansIsNobodysUse(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	busy, idle, backedUp := c.counted("orders", 1000), c.counted("parcels", 0), c.counted("depots", 40)
	for range 10 {
		c.run(day)
		c.counters[busy.ID] += 50
		c.counters[backedUp.ID]++
	}
	uses := b.uses()
	assert.InDelta(t, 50, uses[busy.ID].perDay, 0.01)
	assert.Zero(t, uses[idle.ID].perDay, "Marmot looked at it, and nobody else did")
	assert.InDelta(t, 1, uses[backedUp.ID].perDay, 0.01)
	assert.Nil(t, uses[idle.ID].last)
	for _, a := range []*asset.Asset{busy, backedUp} {
		require.NotNil(t, uses[a.ID].last)
		assert.Equal(t, 1, uses[a.ID].last.Day(), "told as a month only")
		assert.Equal(t, b.now.UTC().Month(), uses[a.ID].last.Month())
	}
	for id, u := range uses {
		assert.False(t, u.unsure, id)
	}
}

func TestATableUsedAtTheSourceIsMeasuredWeekly(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	busy, idle, queried := c.counted("orders", 0), c.counted("parcels", 0), c.counted("depots", 0)
	c.tables[2].Queries = 5
	days := map[string][]int{}
	for i := range 31 {
		for id := range c.run(day) {
			days[id] = append(days[id], i)
		}
		c.counters[busy.ID] += 50
	}
	assert.Equal(t, []int{0, 7, 14, 21, 28}, days[busy.ID])
	assert.Equal(t, []int{0, 30}, days[idle.ID])
	assert.Len(t, days[queried.ID], 31, "as before")
	assert.Len(t, b.facts(busy), 2)
}

func TestARunThatAsksNothingReadsNoCounters(t *testing.T) {
	t.Parallel()
	_, c := newCounting(t)
	c.counted("orders", 0)
	c.run(0)
	assert.Equal(t, 3, c.reads, "once before and twice after")
	c.run(time.Hour)
	assert.Equal(t, 3, c.reads)
	assert.Empty(t, c.looked)
	c.run(day)
	assert.Equal(t, 4, c.reads, "once a day all the same")
}

func TestAfterAResetTheCounterItselfIsTheUse(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	busy, idle := c.counted("orders", 1000), c.counted("parcels", 1000)
	c.run(0)
	c.counters[busy.ID], c.counters[idle.ID] = 30, 0
	c.run(day)
	assert.InDelta(t, 30, b.uses()[busy.ID].perDay, 0.01)
	assert.Zero(t, b.uses()[idle.ID].perDay)
}

// Marmot was killed, or the source went away, before the counters were read again.
func TestWithoutTheReadingAfterNothingIsUse(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 0)
	c.answer = func(string) error { c.unread = errors.New("gone"); return nil }
	c.run(0)
	require.True(t, b.uses()[a.ID].unsure)
	c.answer, c.unread = nil, nil
	c.run(day)
	assert.Zero(t, b.uses()[a.ID].perDay, "its scans were Marmot's")
	assert.False(t, b.uses()[a.ID].unsure)
	c.counters[a.ID] += 20
	c.run(day)
	assert.InDelta(t, 20, b.uses()[a.ID].perDay, 0.01)
}

func TestWithoutCountersTheRunIsAsItWas(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	c.unread = errors.New("no")
	for i := range 30 {
		c.counted(fmt.Sprintf("t%02d", i), 0)
	}
	assert.Len(t, c.run(0), maxTablesARun)
	assert.Empty(t, b.uses())
}

func TestOnlyOpenTablesHaveAUse(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	orders, patients, marked := c.counted("orders", 5), c.counted("patients", 5), c.counted("parcels", 5)
	b.exec(`UPDATE assets SET tags = '{sensitive}' WHERE id = $1`, marked.ID)
	c.run(0)
	uses := b.uses()
	assert.Contains(t, uses, orders.ID)
	assert.NotContains(t, uses, patients.ID)
	assert.NotContains(t, uses, marked.ID)

	b.exec(`UPDATE assets SET tags = '{sensitive}' WHERE id = $1`, orders.ID)
	c.run(day)
	assert.Empty(t, b.uses(), "and one that is marked since loses it")
}

func TestUseGoesWithTheSwitch(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 0)
	c.run(0)
	require.Len(t, b.uses(), 1)
	c.off = true
	c.run(day)
	assert.Empty(t, b.uses())

	// Off in the middle of a run
	c.off = false
	c.answer = func(string) error { c.off = true; return nil }
	b.exec(`DELETE FROM asset_facts`)
	c.run(day)
	require.NotEmpty(t, c.looked)
	assert.Empty(t, b.uses())

	c.answer, c.off = nil, false
	c.run(day)
	require.Len(t, b.uses(), 1)
	require.NoError(t, b.assets.Delete(context.Background(), a.ID))
	assert.Empty(t, b.uses(), "nor does it outlive its table")
}

// The watch of a table goes on through Marmot's own runs and begins anew with whatever breaks it.
func TestTheWatchOfATable(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a, still := c.counted("orders", 1000), c.counted("parcels", 0)
	c.run(0)
	began := b.uses()[a.ID].since
	assert.WithinDuration(t, b.now, began, time.Second)
	for range 40 {
		c.counters[a.ID] += 2
		c.run(day)
	}
	assert.Equal(t, int64(80), b.uses()[a.ID].seen, "all that others made and none of Marmot's")
	assert.Equal(t, began, b.uses()[a.ID].since)
	assert.Zero(t, b.uses()[still.ID].seen, "looked at twice by Marmot")
	assert.Equal(t, began, b.uses()[still.ID].since)

	for name, breaks := range map[string]func(){
		"a lower figure":     func() { c.counters[a.ID] = 5 },
		"another mark":       func() { c.marks[a.ID] += "x"; c.counters[a.ID] += 50 },
		"a run cut off":      func() { b.exec(`UPDATE asset_use SET unsure = true`); c.counters[a.ID] += 50 },
		"a table not listed": func() { n := c.counters[a.ID]; delete(c.counters, a.ID); c.run(day); c.counters[a.ID] = n + 9 },
	} {
		c.counters[a.ID] += 3
		c.run(day)
		require.Positive(t, b.uses()[a.ID].seen, name)
		breaks()
		c.run(day)
		u := b.uses()[a.ID]
		assert.WithinDuration(t, b.now, u.since, time.Second, name)
		assert.Zero(t, u.seen, name)
	}
}

func TestAWatchBrokenWhileMarmotReads(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 1000)
	c.tables[0].Queries = 1
	c.run(0)
	c.answer = func(string) error { c.marks[a.ID], c.counters[a.ID] = "reset", 2000; return nil }
	c.run(day)
	assert.WithinDuration(t, b.now, b.uses()[a.ID].since, time.Second)
	assert.Zero(t, b.uses()[a.ID].seen)
}

// The reading before the first statement failed, and the one after went well.
func TestWithoutTheReadingBeforeTheWatchBeginsAnew(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 1000)
	c.tables[0].Queries = 1
	c.run(0)
	c.counters[a.ID] += 5
	c.unread = errors.New("no")
	c.answer = func(string) error { c.unread = nil; return nil }
	c.run(day)
	c.answer = nil
	c.run(day)
	u := b.uses()[a.ID]
	assert.WithinDuration(t, b.now, u.since, time.Second)
	assert.Zero(t, u.seen)
}

// A job that runs every night beside the pipeline reads a table only while Marmot reads others, and never otherwise.
func TestAJobBesideThePipelineIsSeen(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	daily, theirs, still := c.counted("depots", 0), c.counted("orders", 0), c.counted("parcels", 0)
	c.tables[0].Queries = 1
	c.answer = func(statement string) error {
		if strings.HasPrefix(statement, "SELECT count(*)") && strings.Contains(statement, "shop.depots") {
			c.counters[theirs.ID] += 5
		}
		return nil
	}
	const nights = 25
	beside := 0
	for range nights {
		looked := c.run(day)
		assert.True(t, looked[daily.ID])
		if !looked[theirs.ID] {
			beside++
		}
	}
	require.GreaterOrEqual(t, beside, nights-4)
	uses := b.uses()
	assert.Equal(t, int64(5*beside), uses[theirs.ID].seen, "all but those of the runs that measured the table")
	assert.InDelta(t, 5, uses[theirs.ID].perDay, 1)
	require.NotNil(t, uses[theirs.ID].last)
	assert.Zero(t, uses[still.ID].seen)
	assert.Zero(t, uses[still.ID].perDay)
	assert.Nil(t, uses[still.ID].last)
	assert.Zero(t, uses[daily.ID].perDay, "Marmot's own")
}

func TestUseIsToldNobody(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 0)
	for range 3 {
		c.run(day)
		c.counters[a.ID] += 54321
	}
	require.Greater(t, b.uses()[a.ID].perDay, 1000.0)
	for column, m := range b.facts(a) {
		assert.NotContains(t, fmt.Sprintf("%+v %s", m, m.Said(maxMeasured)), "54321", column)
	}
	got, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprintf("%+v", got), "54321")
}

func TestUsedTablesGoFirst(t *testing.T) {
	t.Parallel()
	_, c := newCounting(t)
	c.lots(5000)
	used := map[string]bool{}
	for n := range 5000 {
		id := fmt.Sprintf("t%d", n+1)
		if c.counters[id] = 1; n%10 == 9 {
			c.counters[id], used[id] = 1000, true
		}
	}
	reached := map[string]bool{}
	for i := range 6 {
		start := time.Now()
		looked := c.run(day)
		t.Logf("day %d: %d tables in %s", i+1, len(looked), time.Since(start).Round(time.Millisecond))
		assert.LessOrEqual(t, len(looked), maxTables)
		for id := range looked {
			if used[id] {
				reached[id] = true
			}
		}
		for id := range used {
			c.counters[id] += 100
		}
	}
	t.Logf("%d of %d used ones after 6 days", len(reached), len(used))
	assert.Greater(t, len(reached), len(used)*9/10, "half of 200 a day is 600 in 6 days")
}

// The bar was set before the first run: a slow table costs 10 seconds and a run has 240, so 300 of them are through in 13 days.
func TestTablesOfOneLoginKeepNoOtherWaiting(t *testing.T) {
	t.Parallel()
	const most = 14
	for name, bad := range map[string]func(c *counting, id string){
		"busy":            func(*counting, string) {},
		"slow and busy":   func(c *counting, id string) { c.slow[id] = 10 * time.Second },
		"locked and busy": func(c *counting, id string) { c.slow[id] = 20 * time.Second / 2 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, c := newCounting(t)
			c.lots(600)
			theirs := func(id string) bool { return len(id) < 4 || id <= "t300" }
			for n := range 600 {
				id := fmt.Sprintf("t%d", n+1)
				if c.counters[id] = 1; theirs(id) {
					c.counters[id] = 1_000_000
					bad(c, id)
				}
			}
			others := map[string]bool{}
			last := 0
			for i := range most {
				begun := b.now.Add(day)
				for id := range c.run(day) {
					if !theirs(id) && !others[id] {
						others[id], last = true, i+1
					}
				}
				b.now = begun
				for id := range c.counters {
					if theirs(id) {
						c.counters[id] += 1_000_000
					}
				}
			}
			t.Logf("%s: %d of 300 others reached, the last on day %d", name, len(others), last)
			assert.Len(t, others, 300)
		})
	}
}

// Tables catalogued on the day the first ones were tried in vain have their turn before those are tried again.
func TestTablesNeverLookedAtGoBeforeThoseOfTheSameDay(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	c.lots(80)
	b.exec(`UPDATE assets SET created_at = $1`, b.now)
	for n := range 80 {
		id := fmt.Sprintf("t%d", n+1)
		if c.counters[id] = 1; n < 40 {
			c.counters[id], c.slow[id] = 1000, 10*time.Second
		}
	}
	c.unplanned = true
	reached := map[string]bool{}
	for range 2 {
		begun := b.now
		for id := range c.run(time.Minute) {
			reached[id] = true
		}
		b.now = begun.Add(21 * time.Hour)
	}
	assert.Len(t, reached, 80)
}

// Failed ones say nothing against the rest, and the run goes on.
func TestTablesInARowThatFailEndNoRun(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	for i := range 12 {
		c.counted(fmt.Sprintf("a%02d", i), 100)
	}
	good := c.counted("orders", 0)
	c.answer = func(statement string) error {
		switch {
		case strings.Contains(statement, "shop.a00"), strings.Contains(statement, "shop.a01"), strings.Contains(statement, "shop.a02"), strings.Contains(statement, "shop.a03"):
			return dataquery.ErrCheckTimeout
		case strings.Contains(statement, "shop.a04"), strings.Contains(statement, "shop.a05"), strings.Contains(statement, "shop.a06"), strings.Contains(statement, "shop.a07"):
			return dataquery.ErrCheckUnplanned
		case strings.Contains(statement, "shop.a"):
			return dataquery.ErrCheckFailed
		}
		return nil
	}
	assert.Len(t, c.run(0), 13)
	assert.NotEmpty(t, b.facts(good))
}

// Somebody who holds many tables may not keep the others waiting, nor have Marmot ask more than on another day.
func TestTablesSomebodyIsChangingHaveHadTheirTurn(t *testing.T) {
	t.Parallel()
	_, c := newCounting(t)
	c.lots(1000)
	c.changing = map[string]bool{}
	for n := range 1000 {
		id := fmt.Sprintf("t%d", n+1)
		if c.counters[id] = 1; n < 700 {
			c.counters[id], c.changing[id] = 1_000_000, true
		}
	}
	others := map[string]bool{}
	for range 14 {
		looked := c.run(day)
		assert.LessOrEqual(t, len(looked), maxTables)
		for id := range looked {
			if !c.changing[id] {
				others[id] = true
			}
		}
		for id := range c.changing {
			c.counters[id] += 1_000_000
		}
	}
	assert.Len(t, others, 300)
}

func TestATableSomebodyIsChangingKeepsWhatIsKnownOfIt(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 0)
	c.tables[0].Queries = 1
	c.run(0)
	before := b.facts(a)
	require.Len(t, before, 2)
	c.changing = map[string]bool{a.ID: true}
	assert.Len(t, c.run(day), 1)
	assert.Equal(t, before, b.facts(a))
	assert.Empty(t, c.run(time.Hour), "not again on the same day")
	c.changing = nil
	b.exec(`INSERT INTO shop.orders SELECT n, 'open' FROM generate_series(1, 20) n`)
	assert.Len(t, c.run(day), 1)
	assert.NotEqual(t, before, b.facts(a))
}

func TestAMarkTakesTheUseAlsoWhenTheCountersCannotBeRead(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	marked, open := c.counted("parcels", 5), c.counted("orders", 5)
	c.run(0)
	require.Len(t, b.uses(), 2)
	b.exec(`UPDATE assets SET tags = '{sensitive}' WHERE id = $1`, marked.ID)
	c.unread = errors.New("no")
	c.run(day)
	assert.NotContains(t, b.uses(), marked.ID)
	assert.Contains(t, b.uses(), open.ID)
	b.exec(`UPDATE assets SET tags = '{sensitive}' WHERE id = $1`, open.ID)
	c.run(day)
	assert.Empty(t, b.uses(), "nor does the last one stay")
}

// The pipeline of a source runs no more, and another one's does.
func TestAnOldUseIsDeleted(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	c.counted("orders", 5)
	c.run(0)
	require.Len(t, b.uses(), 1)
	check := func() {
		// Nothing is known of this one, and it asks nothing
		_ = b.checker.Check(context.Background(), "another")
	}
	c.off = true
	b.now = b.now.Add(toldAge - time.Hour)
	check()
	require.Len(t, b.uses(), 1)
	b.now = b.now.Add(2 * time.Hour)
	check()
	assert.Empty(t, b.uses())
}

// A source of many used tables that are given up on every day leaves half the time to the others.
func TestTheLongestWaitingHaveTimeOfTheirOwn(t *testing.T) {
	t.Parallel()
	_, c := newCounting(t)
	c.lots(140)
	c.unplanned = true
	used := func(id string) bool { return len(id) < 4 }
	for n := range 140 {
		id := fmt.Sprintf("t%d", n+1)
		if c.counters[id] = 1; used(id) {
			c.counters[id], c.slow[id] = 1000, 10*time.Second
		}
	}
	others := map[string]bool{}
	for range 6 {
		for id := range c.run(day) {
			if !used(id) {
				others[id] = true
			}
		}
		for id := range c.counters {
			if used(id) {
				c.counters[id] += 1000
			}
		}
	}
	// The 99 used ones take 990 seconds a day and a run has 240, so without it they are never through
	assert.Len(t, others, 41)
}

func TestTheRunsOfADayShareItsTables(t *testing.T) {
	t.Parallel()
	_, c := newCounting(t)
	c.lots(300)
	for n := range 300 {
		c.counters[fmt.Sprintf("t%d", n+1)] = 1
	}
	assert.Len(t, c.run(0), maxTables)
	assert.Empty(t, c.run(time.Hour))
	assert.Len(t, c.run(day), 100)
}

func TestTheCountersAreReadOnceMarmotsScansAreInThem(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 0)
	c.late, b.checker.lag = 400*time.Millisecond, 800*time.Millisecond
	c.run(0)
	c.run(day)
	u := b.uses()[a.ID]
	assert.Positive(t, u.counter)
	assert.Zero(t, u.seen)
	assert.Zero(t, u.perDay)
}

// Nothing can be said of a table that Marmot itself scans in every run, since a job may read it in the same minutes.
func TestAWatchWithoutAReadingOfItsOwnBeginsAnew(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	queried, idle := c.counted("orders", 0), c.counted("parcels", 0)
	c.tables[0].Queries = 1
	c.run(0)
	began := b.uses()[idle.ID].since
	for range 40 {
		c.run(day)
		assert.LessOrEqual(t, b.now.Sub(b.uses()[queried.ID].since), cleanAge+day)
	}
	assert.Equal(t, began, b.uses()[idle.ID].since, "one that is scanned once a month keeps its watch")

	// Nobody asks for it through Marmot any more
	c.tables[0].Queries = 0
	for range 20 {
		c.run(day)
	}
	assert.Greater(t, b.now.Sub(b.uses()[queried.ID].since), cleanAge+10*day)

	// The pipeline runs once a month
	c.run(31 * day)
	assert.WithinDuration(t, b.now, b.uses()[idle.ID].since, time.Second)
}

func TestATableIsMarmotsOnlyOnceAStatementRan(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a, first := c.counted("orders", 0), c.counted("parcels", 0)
	c.tables[0].Queries, c.tables[1].Queries = 1, 1
	c.run(0)
	c.unrun = dataquery.ErrCheckUnplanned
	c.run(day)
	require.Contains(t, c.looked, a.ID)
	c.answer = nil
	c.beside = func() { c.counters[a.ID] += 3 }
	c.run(day)
	assert.Equal(t, int64(3), b.uses()[a.ID].seen)
	assert.Zero(t, b.uses()[first.ID].seen)

	// One that ran and gave nothing may have scanned it
	c.unrun = dataquery.RanError{Err: dataquery.ErrCheckFailed}
	c.beside = func() { c.counters[a.ID] += 3 }
	c.run(day)
	assert.Equal(t, int64(3), b.uses()[a.ID].seen)
}

func TestASourceThatDoesNotCountIsNotWatched(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 0)
	c.run(0)
	require.Len(t, b.uses(), 1)
	c.unread = dataquery.ErrNotCounting
	c.run(day)
	assert.Empty(t, b.uses())
	c.unread = nil
	c.run(day)
	assert.WithinDuration(t, b.now, b.uses()[a.ID].since, time.Second)
}

// Two pipelines read one database, so that what one of them scans is in the counters of both.
func TestAnotherPipelineOfMarmotIsNobodysUse(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a, other := c.counted("orders", 0), c.counted("parcels", 0)
	uses := func() (out map[string]int64) {
		out = map[string]int64{}
		rows, err := b.db.Query(context.Background(), `SELECT s.name, u.seen FROM asset_use u JOIN ingestion_schedules s ON s.id = u.schedule_id WHERE u.asset_id = $1`, a.ID)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var name string
			var seen int64
			require.NoError(t, rows.Scan(&name, &seen))
			out[name] = seen
		}
		return out
	}
	both := func() {
		b.now = b.now.Add(31 * day)
		for _, name := range []string{"shop", "live"} {
			require.NoError(t, b.checker.Check(context.Background(), name))
		}
	}
	for range 4 {
		both()
		assert.Equal(t, map[string]int64{"shop": 0, "live": 0}, uses())
	}
	// Reads of others between their runs are seen by both
	c.counters[a.ID] += 7
	for _, name := range []string{"shop", "live"} {
		b.now = b.now.Add(day)
		require.NoError(t, b.checker.Check(context.Background(), name))
	}
	assert.Equal(t, map[string]int64{"shop": 7, "live": 7}, uses())

	// The other one's run lies within this one's
	b.exec(`DELETE FROM asset_facts WHERE asset_id = $1 OR source = 'live'`, a.ID)
	b.now = b.now.Add(day)
	c.beside = func() { require.NoError(t, b.checker.Check(context.Background(), "live")) }
	require.NoError(t, b.checker.Check(context.Background(), "shop"))
	assert.Equal(t, map[string]int64{"shop": 7, "live": 7}, uses())
	var most int64
	require.NoError(t, b.db.QueryRow(context.Background(), `SELECT max(seen) FROM asset_use WHERE asset_id = $1`, other.ID).Scan(&most))
	assert.Zero(t, most, "only the other one scanned it")
}

// Another server counts for another pipeline of the same database, which had read the counters when this one had scanned only some of its tables.
func TestTwoRunsAtOnceLeaveNoCounterAboveItsSource(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	tables := []*asset.Asset{c.counted("orders", 0), c.counted("parcels", 0)}
	c.beside = func() {
		c.beside = func() { require.NoError(t, b.checker.Check(context.Background(), "live")) }
	}
	require.NoError(t, b.checker.Check(context.Background(), "shop"))
	rows := map[string]int64{}
	for _, a := range tables {
		var most int64
		var of int
		require.NoError(t, b.db.QueryRow(context.Background(), `SELECT max(counter), count(*) FROM asset_use WHERE asset_id = $1`, a.ID).Scan(&most, &of))
		require.Equal(t, 2, of)
		require.Positive(t, c.counters[a.ID])
		rows[*a.Name] = most - c.counters[a.ID]
	}
	assert.Equal(t, map[string]int64{"orders": 0, "parcels": 0}, rows)
}

// A pipeline that runs once a week starts a little later at times, and reads its counters cleanly each time.
func TestAWeeklyPipelineKeepsItsWatch(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 0)
	c.run(0)
	began := b.uses()[a.ID].since
	for range 4 {
		c.run(7*day + time.Hour)
	}
	assert.Equal(t, began, b.uses()[a.ID].since)
}
