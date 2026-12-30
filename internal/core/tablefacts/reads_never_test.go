package tablefacts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
)

// told is what is said of whether a table is read, or nothing.
func (b *bench) told(a *asset.Asset) string {
	b.Helper()
	fresh, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	line, err := b.reader.Reads(context.Background(), fresh)
	require.NoError(b, err)
	return line.Line()
}

const (
	noneInJanuary = "Its source counted no read of it in January 2027."
	someInJanuary = "Its source counted reads of it in January 2027, which may be by people, jobs or updates."
)

// watched is a source with a table nobody reads, watched from 20 December until just before February.
func watched(t *testing.T) (*bench, *counting, *asset.Asset) {
	t.Helper()
	return watchedWith(t, false)
}

// watchedWith is the same, with one read in the middle of January if so wanted.
func watchedWith(t *testing.T, read bool) (*bench, *counting, *asset.Asset) {
	t.Helper()
	b, c := newCounting(t)
	a := c.counted("orders", 40)
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
	c.run(0)
	if read {
		c.until(time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC))
		c.read(a)
	}
	c.until(time.Date(2027, 1, 31, 9, 0, 0, 0, time.UTC))
	return b, c, a
}

// watchedUntil is a source with a table nobody reads, watched from 20 December until a day.
func watchedUntil(t *testing.T, last time.Time) (*bench, *counting, *asset.Asset) {
	t.Helper()
	b, c := newCounting(t)
	a := c.counted("orders", 40)
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
	c.run(0)
	c.until(last)
	return b, c, a
}

// until runs the pipeline each day up to one.
func (c *counting) until(last time.Time) {
	c.b.Helper()
	for c.b.now.Before(last) {
		c.run(day)
	}
}

// read is one scan of somebody else.
func (c *counting) read(a *asset.Asset) {
	c.counters[a.ID]++
	c.tuples[a.ID] += 20
}

var february = time.Date(2027, 2, 3, 9, 0, 0, 0, time.UTC)

func TestATableNobodyReadIsToldOfByWholeMonths(t *testing.T) {
	t.Parallel()
	b, c, a := watched(t)
	assert.Empty(t, b.told(a), "no whole month was watched")
	c.until(february)
	assert.Equal(t, noneInJanuary, b.told(a))
	c.until(time.Date(2027, 3, 3, 9, 0, 0, 0, time.UTC))
	assert.Equal(t, "Its source counted no read of it from January to February 2027.", b.told(a))
}

// Each of these is a way a table was read, or may have been, that "no read" must never be said after.
func TestNoReadIsNeverSaidOfATableThatMayHaveBeenRead(t *testing.T) {
	t.Parallel()
	for name, play := range map[string]func(b *bench, c *counting, a *asset.Asset){
		"read once": func(_ *bench, c *counting, a *asset.Asset) { c.read(a) },
		"read between the last run and the first of February": func(_ *bench, c *counting, a *asset.Asset) {
			c.run(day - time.Hour)
			c.read(a)
		},
		"counted a day late": func(_ *bench, c *counting, a *asset.Asset) {
			c.run(day)
			c.read(a)
		},
		"read as a sample, which no scan is counted for": func(_ *bench, c *counting, a *asset.Asset) { c.tuples[a.ID] += 3 },
		"read while Marmot measures it": func(b *bench, c *counting, a *asset.Asset) {
			b.exec(`DELETE FROM asset_facts WHERE asset_id = $1`, a.ID)
			c.beside = func() { c.read(a) }
		},
		"read by an index while Marmot measures it": func(b *bench, c *counting, a *asset.Asset) {
			b.exec(`DELETE FROM asset_facts WHERE asset_id = $1`, a.ID)
			c.beside = func() { c.counters[a.ID]++; c.index[a.ID]++ }
		},
		"a statement of Marmot's that failed on the way": func(b *bench, c *counting, a *asset.Asset) {
			b.exec(`DELETE FROM asset_facts WHERE asset_id = $1`, a.ID)
			c.slow[a.ID] = time.Second
		},
		"a reset": func(_ *bench, c *counting, a *asset.Asset) {
			c.counters[a.ID], c.tuples[a.ID], c.marks[a.ID] = 0, 0, "reset"
		},
		"a reset that rose again": func(_ *bench, c *counting, a *asset.Asset) { c.counters[a.ID] += 5; c.marks[a.ID] = "reset" },
		"a table made anew":       func(_ *bench, c *counting, a *asset.Asset) { c.marks[a.ID] = "another table" },
		"a table not listed for a day": func(_ *bench, c *counting, a *asset.Asset) {
			n := c.counters[a.ID]
			delete(c.counters, a.ID)
			c.run(day)
			c.counters[a.ID] = n
		},
		"counting was off for a day": func(_ *bench, c *counting, _ *asset.Asset) {
			c.unread = dataquery.ErrNotCounting
			c.run(day)
			c.unread = nil
		},
		"Marmot was killed on the way": func(b *bench, c *counting, a *asset.Asset) {
			b.exec(`DELETE FROM asset_facts WHERE asset_id = $1`, a.ID)
			c.answer = func(string) error { c.unread = errors.New("gone"); return nil }
			c.run(day)
			c.answer, c.unread = nil, nil
		},
		"no reading for two weeks": func(_ *bench, c *counting, _ *asset.Asset) { c.run(14 * day) },
		"a standby for a day": func(_ *bench, c *counting, a *asset.Asset) {
			c.unseen[a.ID] = true
			c.run(day)
			c.unseen[a.ID] = false
		},
		"another pipeline that holds the table is not watched": func(b *bench, _ *counting, a *asset.Asset) {
			b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'live'`, a.ID)
		},
		"a hypertable": func(b *bench, _ *counting, a *asset.Asset) {
			b.exec(`UPDATE assets SET metadata = '{"hypertable": true}' WHERE id = $1`, a.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, c, a := watched(t)
			play(b, c, a)
			c.until(february)
			assert.NotContains(t, b.told(a), "no read")
		})
	}
}

// A standby that left between two readings was there after the first of them, however quiet the second is.
func TestAStandbyIsADoubtUntilTheReadingAfterIt(t *testing.T) {
	t.Parallel()
	b, c, a := watchedUntil(t, time.Date(2027, 1, 30, 9, 0, 0, 0, time.UTC))
	c.unseen[a.ID] = true
	c.run(day)
	require.Equal(t, "2027-01-31", b.now.Format(time.DateOnly))
	c.unseen[a.ID] = false
	c.until(time.Date(2027, 3, 3, 9, 0, 0, 0, time.UTC))
	assert.Empty(t, b.told(a), "somebody may have read it there on the first of February")
	c.until(time.Date(2027, 4, 3, 9, 0, 0, 0, time.UTC))
	assert.Equal(t, "Its source counted no read of it in March 2027.", b.told(a))
}

// The first of February begins in Sydney at 13:00 of the day before, and somebody who read a table that morning read it in February.
func TestAMonthBeginsWhereverSomebodyReads(t *testing.T) {
	t.Parallel()
	b, c, a := watchedUntil(t, time.Date(2027, 1, 30, 9, 0, 0, 0, time.UTC))
	c.read(a)
	c.run(time.Date(2027, 1, 31, 23, 0, 0, 0, time.UTC).Sub(b.now))
	c.until(time.Date(2027, 3, 3, 9, 0, 0, 0, time.UTC))
	assert.NotContains(t, b.told(a), "no read")
}

// A line is judged when it is told and not at the next run.
func TestNothingIsSaidOfAClosedTableAtOnce(t *testing.T) {
	t.Parallel()
	for name, close := range map[string]func(b *bench, c *counting, a *asset.Asset){
		"marked": func(b *bench, _ *counting, a *asset.Asset) {
			b.exec(`UPDATE assets SET tags = '{sensitive}' WHERE id = $1`, a.ID)
		},
		"about health by its name": func(b *bench, _ *counting, a *asset.Asset) {
			b.exec(`UPDATE assets SET name = 'patients', mrn = 'mrn://asset/table/postgresql/db.shop.patients' WHERE id = $1`, a.ID)
		},
		"the switch is off": func(b *bench, _ *counting, _ *asset.Asset) {
			b.exec(`UPDATE ingestion_schedules SET check_tables = false WHERE name = 'shop'`)
		},
		"queries are off": func(b *bench, _ *counting, _ *asset.Asset) {
			b.exec(`UPDATE ingestion_schedules SET queryable = false WHERE name = 'shop'`)
		},
		"data queries are off here": func(b *bench, _ *counting, _ *asset.Asset) { b.reader.WithoutCounts() },
		"the pipeline no longer has it": func(b *bench, _ *counting, a *asset.Asset) {
			b.exec(`DELETE FROM asset_schedules WHERE asset_id = $1`, a.ID)
		},
		"somebody said it is not right": func(b *bench, _ *counting, a *asset.Asset) {
			fresh, err := b.assets.Get(context.Background(), a.ID)
			require.NoError(b, err)
			require.NoError(b, b.reader.TurnOff(context.Background(), fresh, SeesAll(true), readsID, "Ana"))
		},
		"two months old": func(b *bench, _ *counting, _ *asset.Asset) { b.now = b.now.Add(toldAge + day) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, read := range []bool{false, true} {
				b, c, a := watchedWith(t, read)
				c.until(february)
				require.NotEmpty(t, b.told(a))
				close(b, c, a)
				assert.Empty(t, b.told(a), "read: %t", read)
			}
		})
	}
}

// The day a line changes would tell when the one who reads the table works.
func TestALineChangesOnlyWithTheMonth(t *testing.T) {
	t.Parallel()
	b, c, a := watched(t)
	c.until(february)
	require.Equal(t, noneInJanuary, b.told(a))
	for b.now.Before(time.Date(2027, 2, 27, 0, 0, 0, 0, time.UTC)) {
		c.read(a)
		c.run(day)
		assert.Equal(t, noneInJanuary, b.told(a), b.now)
	}
	c.until(time.Date(2027, 3, 3, 9, 0, 0, 0, time.UTC))
	line := b.told(a)
	assert.Equal(t, strings.Replace(someInJanuary, "January", "February", 1), line)
	for _, detail := range []string{"25", "Ana", "marmot", " day"} {
		assert.NotContains(t, line, detail)
	}
}

func TestATableThatWasReadIsToldOf(t *testing.T) {
	t.Parallel()
	b, c := newCounting(t)
	a := c.counted("orders", 40)
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'shop'`, a.ID)
	c.run(0)
	c.until(time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC))
	c.read(a)
	c.run(day)
	assert.Empty(t, b.told(a), "January is not over")
	c.until(february)
	assert.Equal(t, someInJanuary, b.told(a))
	c.read(a)
	c.run(day)
	assert.Equal(t, someInJanuary, b.told(a), "February is not over")
	c.until(time.Date(2027, 4, 3, 9, 0, 0, 0, time.UTC))
	assert.Equal(t, "Its source counted no read of it in March 2027.", b.told(a))
}

// What Marmot reads itself to measure a table is known by the rows it takes, however many workers share it.
func TestMarmotsOwnReadsAreNoDoubt(t *testing.T) {
	t.Parallel()
	b, c, a := watched(t)
	b.exec(`DELETE FROM asset_facts WHERE asset_id = $1`, a.ID)
	require.True(t, c.run(day)[a.ID])
	c.until(february)
	assert.Equal(t, noneInJanuary, b.told(a))
}

func TestAReadBesideAnotherPipelineIsADoubtInBoth(t *testing.T) {
	t.Parallel()
	b, c, a := watched(t)
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'live'`, a.ID)
	both := func() {
		b.now = b.now.Add(day)
		for _, name := range []string{"shop", "live"} {
			require.NoError(t, b.checker.Check(context.Background(), name))
		}
	}
	for b.now.Before(time.Date(2027, 4, 3, 9, 0, 0, 0, time.UTC)) {
		both()
	}
	require.Equal(t, "Its source counted no read of it in March 2027.", b.told(a), "what one scanned is no read for the other")

	b.exec(`DELETE FROM asset_facts WHERE source = 'live'`)
	c.beside = func() { c.read(a) }
	b.now = b.now.Add(day)
	require.NoError(t, b.checker.Check(context.Background(), "live"))
	for b.now.Before(time.Date(2027, 5, 3, 9, 0, 0, 0, time.UTC)) {
		both()
	}
	assert.NotContains(t, b.told(a), "in April")
	assert.NotContains(t, b.told(a), "to April")
}
