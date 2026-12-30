package tablefacts

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/fault"
)

func always(time.Duration) time.Duration { return 0 }

func never(time.Duration) time.Duration { return time.Hour }

// rows are the joins as they are stored, each whole and by what it is about, without the look.
func (b *joinBench) rows() map[string]string {
	b.Helper()
	rows, err := b.db.Query(context.Background(), `SELECT asset_id || ' ' || field_path || ' ' || source, f::text FROM asset_facts f WHERE kind = 'join' AND field_path <> ''`)
	require.NoError(b, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, row string
		require.NoError(b, rows.Scan(&key, &row))
		out[key] = row
	}
	require.NoError(b, rows.Err())
	return out
}

// lookAsStored is the look byte for byte.
func (b *joinBench) lookAsStored() (raw string) {
	b.Helper()
	require.NoError(b, b.db.QueryRow(context.Background(), `SELECT f::text FROM asset_facts f WHERE kind = 'join' AND field_path = '' AND source = 'shop'`).Scan(&raw))
	return raw
}

// before runs f ahead of each count of a join, with how many there were.
func (b *joinBench) before(f func(n int)) {
	answer := b.source.answer
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) {
			f(b.counts())
		}
		if answer != nil {
			return answer(statement)
		}
		return nil
	}
}

// siblings are orders and payments that both name their customers and are joined to each other in people's SQL, which speaks against the first one until the second was counted.
func siblings(t *testing.T) *joinBench {
	b := newJoinBench(t)
	payments := b.joinTable("payments", "id integer!", "customer_id integer")
	b.exec(`INSERT INTO shop.payments SELECT id, customer_id FROM shop.orders`)
	b.seen = []joinfinder.Seen{{A: joinfinder.Side{Table: b.orders.ID, Columns: []string{"customer_id"}}, B: joinfinder.Side{Table: payments.ID, Columns: []string{"customer_id"}}, Where: "a view"}}
	return b
}

// logged is often with rows, so that each table's join is proved.
func logged(t *testing.T, tables int) *joinBench {
	b := often(t, tables)
	for _, table := range b.source.tables {
		if strings.HasPrefix(table.From, "shop.log_") {
			b.exec(`INSERT INTO ` + table.From + ` SELECT id, customer_id FROM shop.orders`)
		}
	}
	return b
}

// Whatever is kept on the way is what the end keeps, nothing of an earlier run is touched before the end, and the end and what is asked are the same to the byte as with no steps at all.
func TestStepsKeepOnlyWhatTheEndKeeps(t *testing.T) {
	t.Parallel()
	worlds := map[string]func(t *testing.T) *joinBench{
		"a shop": newJoinBench,
		"people's SQL settles one": func(t *testing.T) *joinBench {
			b := newJoinBench(t)
			b.seen = []joinfinder.Seen{b.places("shop_id")}
			return b
		},
		"people's SQL speaks against one": func(t *testing.T) *joinBench {
			b := newJoinBench(t)
			b.seen = []joinfinder.Seen{b.places("customer_id")}
			return b
		},
		"siblings": siblings,
		"a declared sibling": func(t *testing.T) *joinBench {
			b := siblings(t)
			b.exec(`UPDATE assets SET metadata = '{"schema": "shop", "foreign_keys": [{"columns": ["customer_id"], "referenced_table": "shop.customers", "referenced_columns": ["id"]}]}' WHERE name = 'payments'`)
			return b
		},
		"several tables fit": func(t *testing.T) *joinBench {
			b := newJoinBench(t)
			b.joinTable("customer", "id integer!", "town text")
			b.exec(`INSERT INTO shop.customer SELECT * FROM shop.customers`)
			return b
		},
		"a table that may not be read": func(t *testing.T) *joinBench {
			b := newJoinBench(t)
			b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, b.joinTable("customer", "id integer!", "town text").ID)
			return b
		},
		"a tree": func(t *testing.T) *joinBench { b, _ := newTreeBench(t); return b },
		"a copy": func(t *testing.T) *joinBench {
			b := newJoinBench(t)
			b.joinTable("customers_old", "id integer!", "town text")
			b.exec(`INSERT INTO shop.customers_old SELECT * FROM shop.customers`)
			return b
		},
		"several databases with uuids": func(t *testing.T) *joinBench {
			b := logged(t, 4)
			b.joinTable("users", "id uuid!")
			b.joinTable("notes", "id uuid!", "written_by uuid")
			b.exec(`INSERT INTO shop.users SELECT gen_random_uuid() FROM generate_series(1, 50)`)
			b.exec(`INSERT INTO shop.notes SELECT gen_random_uuid(), id FROM shop.users`)
			for i := range b.source.tables {
				b.source.tables[i].Database = []string{"app", "app", "app", "app", "billing"}[i%5]
			}
			return b
		},
		"many": func(t *testing.T) *joinBench { return logged(t, 12) },
		"slow ones": func(t *testing.T) *joinBench {
			b := logged(t, 6)
			b.timesOut("log_ab", "log_ad")
			return b
		},
		"it stops answering": func(t *testing.T) *joinBench {
			b := logged(t, 6)
			b.source.answer = func(statement string) error {
				if isJoinCount(statement) && b.counts() == 5 {
					return dataquery.ErrCheckUnplanned
				}
				return nil
			}
			return b
		},
		"a person's word": func(t *testing.T) *joinBench {
			b := logged(t, 3)
			b.check()
			require.NoError(t, b.sayRight(b.seenBy("shop_id").ID, "Ana"))
			require.NoError(t, b.reader.TurnOff(t.Context(), b.orders, allBut(), b.told()["customer_id"].ID, "Ana"))
			b.exec(`DELETE FROM asset_facts WHERE kind = 'join'`)
			b.exec(`UPDATE shop.orders SET shop_id = shop_id + 100`)
			return b
		},
	}
	early := map[string]int{}
	for name, world := range worlds {
		b := world(t)
		for round, change := range []func(){
			func() {},
			func() { b.now = b.now.Add(time.Minute) },
			func() {
				b.now = b.now.Add(24 * time.Hour)
				if name != "a tree" {
					b.exec(`UPDATE shop.orders SET customer_id = customer_id + 1`)
					b.joinTable("late", "id integer!", "customer_id integer")
					b.exec(`INSERT INTO shop.late SELECT n, n * n + 7 FROM generate_series(1, 150) n`)
				}
			},
			func() { b.now = b.now.Add(31 * 24 * time.Hour); b.seen = nil },
		} {
			change()
			at := fmt.Sprintf("%s, run %d", name, round)
			b.exec(`CREATE TABLE before AS SELECT * FROM asset_facts`)
			b.checker.pause = never
			b.check()
			asked, end, look := b.source.asked, b.rows(), b.lookAsStored()
			b.exec(`DELETE FROM asset_facts`)
			b.exec(`INSERT INTO asset_facts SELECT * FROM before`)
			b.exec(`DROP TABLE before`)

			b.checker.pause = always
			var start map[string]string
			answer := b.source.answer
			b.before(func(int) {
				now := b.rows()
				if start == nil {
					start = now
				}
				for key, row := range start {
					require.Equal(t, row, now[key], "%s: what was known stays", at)
				}
				for key, row := range now {
					if _, was := start[key]; !was {
						early[name]++
						require.Equal(t, end[key], row, "%s: the end would take it back", at)
					}
				}
			})
			b.check()
			b.source.answer = answer
			require.Equal(t, asked, b.source.asked, at)
			require.Equal(t, end, b.rows(), at)
			require.Equal(t, look, b.lookAsStored(), at)
		}
	}
	for _, name := range []string{"a shop", "siblings", "many", "slow ones", "it stops answering", "several databases with uuids"} {
		assert.Positive(t, early[name], "%s: nothing was kept before the end", name)
	}
}

// What a step keeps rests on this: the more was counted the less speaks against a join, and nothing else about it changes.
func TestMoreCountsOnlyTakeAwayThatPeopleJoinElsewhere(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: which rows a test makes is no secret
	tables := make([]*joinfinder.Table, 5)
	for i := range tables {
		tables[i] = &joinfinder.Table{ID: fmt.Sprint(i), Schema: "shop", Name: fmt.Sprint("t", i)}
	}
	side := func() joinfinder.Side {
		return joinfinder.Side{Table: fmt.Sprint(r.IntN(5)), Columns: []string{[]string{"a", "b", "id"}[r.IntN(3)]}}
	}
	final, open := 0, 0
	for range 4000 {
		var rows []joinRow
		for _, table := range tables {
			for _, column := range []string{"a", "b"} {
				row := joinRow{assetID: table.ID, columns: []string{column}}
				for range r.IntN(3) {
					f := joinFact{To: fmt.Sprint(r.IntN(5)), ToColumns: []string{"id"}, Counted: joinfinder.Dropped, Match: joinfinder.Match{Values: 9, ValuesFound: 9}}
					if len(row.joins) == 0 {
						f.Counted = []joinfinder.Standing{joinfinder.Fact, joinfinder.Guess, joinfinder.Dropped}[r.IntN(3)]
					}
					if f.Counted != joinfinder.Fact {
						f.Doubts = []joinfinder.Doubt{joinfinder.ByChance}
					}
					row.joins = append(row.joins, f)
				}
				rows = append(rows, row)
			}
		}
		r.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
		var seen []joinfinder.Seen
		for range r.IntN(6) {
			seen = append(seen, joinfinder.Seen{A: side(), B: side(), Where: fmt.Sprint(r.IntN(3))})
		}
		some := slices.Clone(rows[:r.IntN(len(rows))])
		for i := range some {
			some[i].joins = slices.Clone(some[i].joins)
		}
		settle(rows, tables, nil, seen)
		settle(some, tables, nil, seen)
		for i, row := range some {
			if row.unsettled() {
				open++
				continue
			}
			final++
			require.Equal(t, rows[i], row)
		}
	}
	require.Greater(t, final, 1000)
	require.Greater(t, open, 1000)
}

func TestTheNumberOfJoinsGrowsWhileASourceIsCompared(t *testing.T) {
	t.Parallel()
	b := logged(t, 5)
	b.checker.pause = always
	var proved []int
	b.before(func(int) {
		joins, err := b.reader.AllJoins(t.Context(), SeesAll(true))
		require.NoError(t, err)
		proved = append(proved, len(joins))
	})
	b.check()
	// orders has a guess beside its proved join
	assert.Equal(t, []int{0, 1, 1, 2, 3, 4, 5}, proved)
}

func TestAServerThatEndsLosesOneStepAtMost(t *testing.T) {
	t.Parallel()
	b := logged(t, 6)
	b.checker.pause = always
	b.before(func(n int) {
		if n == 5 {
			// Nothing after this is kept, as when the server is killed
			panic("the end")
		}
	})
	require.ErrorIs(t, b.checker.Check(t.Context(), "shop"), fault.Err)
	require.Len(t, b.rows(), 4)
	l := b.look()
	assert.True(t, l.Broken, "it is no whole run")
	assert.Equal(t, maxAsked, l.Asked, "how much was asked is not known, so it counts as all")

	// Another server
	other := NewChecker(b.db, b.source, b.assets, b.marks, b.checker.judge)
	other.seen, other.now, other.pause = b.checker.seen, b.checker.now, always
	b.checker, b.source.answer = other, nil
	b.next(time.Hour)
	assert.Zero(t, b.counts(), "no more is asked in a day than before")
	assert.Len(t, b.rows(), 4)
	for i := range b.source.tables {
		b.source.tables[i].Queries = 0
	}
	b.next(24 * time.Hour)
	assert.Equal(t, 4, b.counts(), "what was kept is not counted again")
	assert.Len(t, b.rows(), 8)
	assert.False(t, b.look().Broken)
}

// Columns whose count was lost with the server are not taken for tried, whether it was held back for the end or would have replaced what was known.
func TestWhatAServerThatEndsHadNotKeptIsCountedAgain(t *testing.T) {
	t.Parallel()
	killed := func(b *joinBench, at int) {
		b.checker.pause = always
		b.before(func(n int) {
			if n == at {
				panic("the end")
			}
		})
		require.ErrorIs(t, b.checker.Check(t.Context(), "shop"), fault.Err)
		b.source.answer = nil
	}
	b := siblings(t)
	b.source.asked = nil
	killed(b, 3)
	require.Len(t, b.rows(), 1, "the guess at the shops")
	for i := range b.source.tables {
		b.source.tables[i].Queries = 0
	}
	b.next(24 * time.Hour)
	assert.Equal(t, 2, b.counts(), "those of the customers, from both tables")
	assert.Contains(t, b.told(), "customer_id")

	b = newJoinBench(t)
	b.check()
	known := b.rows()
	b.now, b.source.asked = b.now.Add(24*time.Hour), nil
	// Another table is why they are counted again, and not that a day went by
	b.joinTable("couriers", "id integer!")
	for i := range b.source.tables {
		b.source.tables[i].Queries = 0
	}
	b.exec(`UPDATE shop.orders SET customer_id = customer_id + 1`)
	killed(b, 2)
	assert.Equal(t, known, b.rows(), "a part of a run replaces nothing")
	b.next(24 * time.Hour)
	assert.Equal(t, 2, b.counts())
	assert.NotContains(t, b.told(), "customer_id")
}

func TestASecondServerLeavesARunAlone(t *testing.T) {
	t.Parallel()
	b := logged(t, 4)
	b.checker.pause = always
	asks := &database{db: b.db, tables: b.source.tables}
	other := NewChecker(b.db, asks, b.assets, b.marks, b.checker.judge)
	other.seen, other.now, other.pause = b.checker.seen, b.checker.now, always
	most := 0
	b.before(func(int) {
		kept := b.rows()
		most = max(most, len(kept))
		require.NoError(t, other.Check(t.Context(), "shop"))
		require.Equal(t, kept, b.rows())
	})
	b.check()
	assert.Equal(t, 5, most)
	assert.Empty(t, asks.asked)
	assert.Len(t, b.rows(), 6)
	require.NoError(t, other.Check(t.Context(), "shop"))
	assert.Empty(t, asks.asked)
	assert.Len(t, b.rows(), 6)
}

func TestATableThatIsDroppedOnTheWay(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]string{"one that refers": "log_aa", "the one referred to": "shops", "the one the look is beside": "customers"} {
		t.Run(name, func(t *testing.T) {
			b := logged(t, 5)
			b.checker.pause = always
			kept := 0
			b.before(func(n int) {
				if n == 5 {
					kept = len(b.rows())
					b.exec(`DELETE FROM assets WHERE name = $1`, gone)
				}
			})
			b.check()
			assert.Equal(t, 4, kept)
			var left int
			require.NoError(t, b.db.QueryRow(t.Context(), `SELECT count(*) FROM asset_facts f, jsonb_array_elements(CASE WHEN f.field_path <> '' THEN f.fact ELSE '[]' END) j WHERE f.kind = 'join' AND NOT EXISTS (SELECT FROM assets a WHERE a.id = j->>'to')`).Scan(&left))
			assert.Zero(t, left)
			assert.Len(t, b.rows(), map[string]int{"log_aa": 6, "shops": 6, "customers": 1}[gone])
		})
	}
}

// Of two sources that have a table the one counted last is told, so the first join from one must not hide all that the other knows.
func TestAStepHidesNothingThatAnotherSourceKnows(t *testing.T) {
	t.Parallel()
	b := logged(t, 2)
	b.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT a.id, s.id FROM assets a, ingestion_schedules s WHERE s.name = 'live'`)
	b.seen = []joinfinder.Seen{b.places("shop_id")}
	b.checker.pause = never
	b.check()
	require.Len(t, b.told(), 2)
	b.exec(`UPDATE asset_facts SET source = 'live' WHERE kind = 'join' AND asset_id = $1 AND field_path <> ''`, b.orders.ID)
	b.exec(`DELETE FROM asset_facts WHERE kind = 'join' AND source = 'shop'`)
	b.now = b.now.Add(time.Hour)
	b.checker.pause = always
	others := 0
	b.before(func(int) {
		require.Len(t, b.told(), 2)
		others = len(b.rows()) - 2
	})
	b.check()
	assert.Equal(t, 1, others, "tables that only this source has are kept on the way")
	assert.Len(t, b.told(), 2)
}

// A mark or a word of a person counts from when it is there, also for what was kept on the way.
func TestWhatPeopleSayOnTheWayHolds(t *testing.T) {
	t.Parallel()
	b := logged(t, 4)
	b.checker.pause = always
	b.before(func(n int) {
		switch n {
		case 3:
			require.NoError(t, b.reader.TurnOff(t.Context(), b.orders, allBut(), b.told()["customer_id"].ID, "Ana"))
			require.NoError(t, b.sayRight(b.seenBy("shop_id").ID, "Ana"))
		case 4:
			b.exec(`UPDATE assets SET tags = '{pii}' WHERE name = 'log_aa'`)
		}
		if n >= 3 {
			require.NotContains(t, b.told(), "customer_id")
			require.Equal(t, "Ana", b.told()["shop_id"].Confirmed.By)
		}
	})
	b.check()
	assert.NotContains(t, b.told(), "customer_id")
	assert.Equal(t, "Ana", b.told()["shop_id"].Confirmed.By)
	assert.Len(t, b.rows(), 5, "all but the marked one")
}

func TestAStepThatCannotBeKeptLeavesTheRunAlone(t *testing.T) {
	t.Parallel()
	b := logged(t, 3)
	b.checker.pause = always
	b.exec(`CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'not now'; END $$`)
	b.exec(`CREATE TRIGGER no BEFORE INSERT ON asset_facts FOR EACH ROW WHEN (NEW.kind = 'join' AND NEW.field_path <> '') EXECUTE FUNCTION no()`)
	b.before(func(n int) {
		switch n {
		case 4:
			require.Empty(t, b.rows())
			b.exec(`DROP TRIGGER no ON asset_facts`)
		case 5:
			require.Len(t, b.rows(), 4, "the next step has all of it")
		}
	})
	b.check()
	assert.Len(t, b.rows(), 5)
}

func TestHowOftenAStepIsMade(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 3*time.Second, stepPause(10*time.Millisecond))
	assert.Equal(t, 20*time.Second, stepPause(2*time.Second))
}
