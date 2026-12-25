package tablefacts

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
)

func isJoinCount(statement string) bool { return strings.HasPrefix(statement, "WITH") }

// unused makes the source one nobody queries, whose joins are counted every 30 days.
func (b *joinBench) unused() {
	for i := range b.source.tables {
		b.source.tables[i].Queries = 0
	}
}

// daily runs the pipeline once a day and gives the first day on which orders.customer_id is told, or -1.
func (b *joinBench) daily(days int) int {
	b.Helper()
	for day := 1; day <= days; day++ {
		b.next(24 * time.Hour)
		if _, ok := b.told()["customer_id"]; ok {
			return day
		}
	}
	return -1
}

func TestAServerStoppedWhileCountingCountsTheRestSoon(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.unused()
	ctx, stop := context.WithCancel(context.Background())
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) {
			stop()
			return context.Canceled
		}
		return nil
	}
	_ = b.checker.Check(ctx, "shop")
	b.source.answer = nil
	day := b.daily(35)
	assert.Equal(t, 1, day, "nothing was counted, so the next run has to, and not the one 30 days later")
}

func TestASourceThatDidNotAnswerOnceIsCountedAtTheNextRun(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.unused()
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) {
			return dataquery.ErrCheckUnplanned
		}
		return nil
	}
	b.check()
	b.source.answer = nil
	assert.Equal(t, 1, b.daily(35), "one moment without an answer is no reason to wait 30 days")
}

func TestSlowCountsDoNotKeepTheRestFromBeingCounted(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	// Three tables listed before orders whose joins are too slow to count
	for i := range 3 {
		b.joinTable(fmt.Sprintf("log_%c", 'a'+i), "id integer!", "customer_id integer")
	}
	b.source.tables = append(b.source.tables[3:], b.source.tables[:3]...)
	b.unused()
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) && strings.Contains(statement, "shop.log_") {
			return dataquery.ErrCheckTimeout
		}
		return nil
	}
	b.check()
	assert.Positive(t, b.daily(200), "the three slow ones come first each time, and nothing behind them is ever counted")
}

func TestAMarkTakenBackBringsTheJoinBack(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.unused()
	b.check()
	require.Contains(t, b.told(), "customer_id")
	b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, b.customers.ID)
	b.next(24 * time.Hour)
	require.NotContains(t, b.told(), "customer_id")
	b.exec(`UPDATE assets SET tags = '{}' WHERE id = $1`, b.customers.ID)
	assert.Equal(t, 1, b.daily(35))
}

func TestADeclaredKeyThatIsDroppedLeavesTheJoinToBeFound(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.unused()
	b.check()
	b.exec(`UPDATE assets SET metadata = '{"schema": "shop", "foreign_keys": [{"columns": ["customer_id"], "referenced_table": "customers", "referenced_columns": ["id"]}]}' WHERE id = $1`, b.orders.ID)
	b.next(24 * time.Hour)
	require.NotContains(t, b.told(), "customer_id")
	b.exec(`UPDATE assets SET metadata = '{"schema": "shop"}' WHERE id = $1`, b.orders.ID)
	assert.Equal(t, 1, b.daily(35))
}

func TestEveryTableOfALargeSourceHasItsTurn(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	// 210 tables with two references each, listed before orders
	for i := range 210 {
		b.joinTable(fmt.Sprintf("part%dx", i), "id integer!", "customer_id integer", "shop_id integer")
	}
	b.exec(`DO $$ BEGIN FOR i IN 0..209 LOOP EXECUTE format('INSERT INTO shop.part%sx SELECT n, n * n + 7, n %% 9 + 1 FROM generate_series(1, 50) n', i); END LOOP; END $$`)
	b.source.tables = append(b.source.tables[3:], b.source.tables[:3]...)
	b.check()
	assert.Positive(t, b.daily(10), "orders comes after the first 400 statements, each day anew")
}

func TestAGuessOnFourValuesNeedsTwoAuthors(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.exec("DELETE FROM shop.shops WHERE id > 4")
	b.exec("UPDATE shop.orders SET shop_id = shop_id % 4 + 1")
	one := b.places("shop_id")
	b.seen = []joinfinder.Seen{one}
	b.check()
	assert.NotContains(t, b.told(), "shop_id", "one place")
	b.seen = []joinfinder.Seen{one, one}
	b.next(24 * time.Hour)
	assert.NotContains(t, b.told(), "shop_id", "one place twice")
	two := one
	two.Where, two.Asset = "the view shop.paid_orders", b.shops.ID
	b.seen = []joinfinder.Seen{one, two}
	b.next(24 * time.Hour)
	assert.Contains(t, b.told(), "shop_id", "two places")
	b.seen = []joinfinder.Seen{two}
	b.next(24 * time.Hour)
	assert.NotContains(t, b.told(), "shop_id", "one of them is gone")
}

func TestASourceThatLetsMarmotReadLaterIsCountedThen(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	b.unused()
	b.source.answer = func(string) error { return dataquery.ErrCheckFailed }
	b.check()
	b.source.answer = nil
	b.next(24 * time.Hour)
	require.NotEmpty(t, b.facts(b.orders), "its columns are counted the next day")
	assert.Contains(t, b.told(), "customer_id", "and so are its joins")
}

func TestWhatChangesDuringACountIsNotToldAsItWas(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(b *joinBench){
		"the other table is dropped":  func(b *joinBench) { b.exec("DELETE FROM assets WHERE id = $1", b.customers.ID) },
		"the table is dropped":        func(b *joinBench) { b.exec("DELETE FROM assets WHERE id = $1", b.shops.ID) },
		"the other column is retyped": func(b *joinBench) { b.schema(b.customers, "id text!") },
		"the other table is marked":   func(b *joinBench) { b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, b.customers.ID) },
		"the source is switched off":  func(b *joinBench) { b.source.off = true },
	} {
		t.Run(name, func(t *testing.T) {
			b := newJoinBench(t)
			once := false
			b.source.answer = func(statement string) error {
				if isJoinCount(statement) && !once {
					once = true
					change(b)
				}
				return nil
			}
			_ = b.checker.Check(context.Background(), "shop")
			told := b.told()
			if name == "the table is dropped" {
				assert.Contains(t, told, "customer_id")
				assert.NotContains(t, told, "shop_id")
			} else {
				assert.Empty(t, told)
			}
		})
	}
}

func TestTwoServersCountOnce(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	// A second server is another checker on the same database
	second := &database{db: b.db, tables: b.source.tables}
	other := NewChecker(b.db, second, b.assets, b.marks, b.checker.judge)
	other.now, other.seen = b.checker.now, b.checker.seen
	b.source.answer = func(statement string) error {
		if isJoinCount(statement) {
			require.NoError(t, other.Check(context.Background(), "shop"))
		}
		return nil
	}
	b.check()
	assert.Empty(t, second.asked)
	assert.Contains(t, b.told(), "customer_id")
}

func TestAnotherPlaceStandsInForOneThatIsGone(t *testing.T) {
	t.Parallel()
	b := newJoinBench(t)
	place := b.table("open_orders", "id integer")
	first, other := b.places("shop_id"), b.places("shop_id")
	first.Asset, other.Where = place.ID, "the view shop.paid_orders"
	b.seen = []joinfinder.Seen{first, other}
	b.check()
	require.Contains(t, b.told(), "shop_id")
	b.exec("DELETE FROM assets WHERE id = $1", place.ID)
	b.seen = []joinfinder.Seen{other}
	b.next(20 * time.Hour)
	assert.Contains(t, b.told(), "shop_id")
}
