package modelusage

import (
	"context"
	"errors"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

const (
	agentA = "10000000-0000-0000-0000-00000000000a"
	agentB = "10000000-0000-0000-0000-00000000000b"
	alice  = "20000000-0000-0000-0000-000000000001"
)

func usd(f float64) *float64 { return &f }

// testLedger is a ledger whose clock stands at now, on few connections because the server is shared.
func testLedger(t *testing.T, now time.Time) *Ledger {
	t.Helper()
	cfg := pgtest.TempDB(t).Config()
	cfg.MaxConns = 12
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	l := New(pool)
	l.now = func() time.Time { return now }
	return l
}

var december = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func agentRun(l *Ledger, task string) *Session {
	return l.Open(Subject{Use: "agent", TaskID: task, UserID: alice})
}

// dollar is a connection where a million tokens of input cost $1 and of output $2.
func dollar() Answerer {
	return Answerer{Slot: "run", ConnectionID: "c1", Name: "Claude", Location: "external", Model: "asked", Prices: Prices{Input: usd(1), Output: usd(2)}}
}

func costText(t *testing.T, l *Ledger) string {
	t.Helper()
	var s string
	require.NoError(t, l.db.QueryRow(t.Context(), `SELECT COALESCE(trim_scale(SUM(cost_usd))::text, 'null') FROM model_usage`).Scan(&s))
	return s
}

func TestCost(t *testing.T) {
	const m = 1_000_000
	for name, c := range map[string]struct {
		prices Prices
		usage  llm.TokenUsage
		want   float64
		known  bool
	}{
		"input and output":                {Prices{Input: usd(3), Output: usd(15)}, llm.TokenUsage{Input: m, Output: 2 * m}, 33, true},
		"no price":                        {Prices{}, llm.TokenUsage{Input: m}, 0, false},
		"half a price":                    {Prices{Input: usd(3)}, llm.TokenUsage{Input: m}, 0, false},
		"only a cached price":             {Prices{CachedInput: usd(3)}, llm.TokenUsage{Input: m}, 0, false},
		"free on purpose":                 {Prices{Input: usd(0), Output: usd(0)}, llm.TokenUsage{Input: m, Output: m}, 0, true},
		"cached at the input price":       {Prices{Input: usd(4), Output: usd(0)}, llm.TokenUsage{Input: m, CacheRead: m / 2}, 4, true},
		"cached at its own price":         {Prices{Input: usd(4), Output: usd(0), CachedInput: usd(0.4)}, llm.TokenUsage{Input: m, CacheRead: m / 2}, 2.2, true},
		"cached for nothing":              {Prices{Input: usd(4), Output: usd(0), CachedInput: usd(0)}, llm.TokenUsage{Input: m, CacheRead: m}, 0, true},
		"written to the cache":            {Prices{Input: usd(4), Output: usd(0)}, llm.TokenUsage{Input: m, CacheWrite: m / 2}, 4.5, true},
		"more read from cache than input": {Prices{Input: usd(4), Output: usd(0), CachedInput: usd(1)}, llm.TokenUsage{Input: m, CacheRead: 3 * m}, 1, true},
		"a negative price":                {Prices{Input: usd(-1), Output: usd(1)}, llm.TokenUsage{Input: m}, 0, false},
		"not a number":                    {Prices{Input: usd(math.NaN()), Output: usd(1)}, llm.TokenUsage{Input: m}, 0, false},
		"a prompt at the limit":           {Prices{Input: usd(1), Output: usd(1), Long: &Long{Above: m, InputTimes: 5, OutputTimes: 2}}, llm.TokenUsage{Input: m, Output: m}, 2, true},
		"a prompt over the limit":         {Prices{Input: usd(1), Output: usd(1), Long: &Long{Above: m, InputTimes: 5, OutputTimes: 2}}, llm.TokenUsage{Input: 2 * m, CacheRead: m, Output: m}, 12, true},
		"one token":                       {Prices{Input: usd(0.05), Output: usd(0)}, llm.TokenUsage{Input: 1}, 0.00000005, true},
	} {
		got, known := c.prices.Cost(c.usage)
		assert.Equal(t, c.known, known, name)
		assert.Equal(t, c.want, got, name)
	}
}

func TestTheLedgerCountsEachModelApart(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	runID, turnID := "80000000-0000-0000-0000-000000000001", "60000000-0000-0000-0000-000000000001"
	run := l.Open(Subject{Use: "agent", TaskID: agentA, RunID: runID, UserID: alice})
	planning := Answerer{Slot: "planning", ConnectionID: "c2", Name: "NAS", Location: "local", Model: "qwen", Prices: Prices{Input: usd(0), Output: usd(0)}}
	require.NoError(t, run.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 100, Output: 10, CacheRead: 40, CacheWrite: 20}, Model: "answered"}))
	require.NoError(t, run.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 100, Output: 10}, Estimated: true}))
	require.NoError(t, run.Record(ctx, planning, Call{Usage: llm.TokenUsage{Input: 7, Output: 3}}))
	require.NoError(t, l.Open(Subject{Use: "chat", UserID: alice, TurnID: turnID}).Record(ctx, Answerer{Slot: "run", ConnectionID: "c3", Name: "None", Model: "m"}, Call{Usage: llm.TokenUsage{Input: 5, Output: 5}}))
	require.NoError(t, l.Open(Subject{Use: "test"}).Record(ctx, Answerer{Slot: "run", Name: "Not saved", Model: "m"}, Call{Usage: llm.TokenUsage{Input: 1}}))

	models, err := l.Models(ctx, Filter{RunID: runID})
	require.NoError(t, err)
	assert.Equal(t, []ModelTotal{
		{Slot: "run", ConnectionID: "c1", Name: "Claude", Location: "external", Model: "asked", Total: Total{Calls: 2, InputTokens: 200, OutputTokens: 20, CacheReadTokens: 40, CacheWriteTokens: 20, CostUSD: usd(0.000245), CostStatus: StatusEstimated}},
		{Slot: "planning", ConnectionID: "c2", Name: "NAS", Location: "local", Model: "qwen", Total: Total{Calls: 1, InputTokens: 7, OutputTokens: 3, CostUSD: usd(0), CostStatus: StatusActual}},
	}, models)

	month := Filter{Month: december}
	uses, err := l.TotalsBy(ctx, ByUse, month)
	require.NoError(t, err)
	assert.Equal(t, map[string]Total{
		"agent": {Calls: 3, InputTokens: 207, OutputTokens: 23, CacheReadTokens: 40, CacheWriteTokens: 20, CostUSD: usd(0.000245), CostStatus: StatusEstimated},
		"chat":  {Calls: 1, InputTokens: 5, OutputTokens: 5, UnpricedTokens: 10, CostStatus: StatusUnknown},
		"test":  {Calls: 1, InputTokens: 1, UnpricedTokens: 1, CostStatus: StatusUnknown},
	}, uses, "a cost nobody can know is nil and never 0")
	keys := func(k Key, f Filter) (out []string) {
		t.Helper()
		totals, err := l.TotalsBy(ctx, k, f)
		require.NoError(t, err)
		for id := range totals {
			out = append(out, id)
		}
		return out
	}
	assert.ElementsMatch(t, []string{"c1", "c2", "c3", ""}, keys(ByConnection, month))
	assert.Equal(t, []string{agentA}, keys(ByAgent, month))
	assert.Equal(t, []string{alice}, keys(ByPerson, month))
	assert.Equal(t, []string{turnID}, keys(ByTurn, Filter{TurnIDs: []string{turnID, runID}}))
	assert.Empty(t, keys(ByTurn, Filter{TurnIDs: []string{}}))

	all, err := l.Total(ctx, month)
	require.NoError(t, err)
	assert.Equal(t, Total{Calls: 5, InputTokens: 213, OutputTokens: 28, CacheReadTokens: 40, CacheWriteTokens: 20, CostUSD: usd(0.000245), UnpricedTokens: 11, CostStatus: StatusUnknown}, all, "the known part, and how much is not in it")
	none, err := l.Total(ctx, Filter{TaskID: agentB})
	require.NoError(t, err)
	assert.Equal(t, Total{}, none)

	_, err = l.Total(ctx, Filter{})
	assert.Error(t, err, "an id that got lost must not add up everything")
	_, err = l.TotalsBy(ctx, "model; DROP TABLE model_usage", month)
	assert.Error(t, err)
}

func TestAChangedPriceLeavesThePastAlone(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	s := agentRun(l, agentA)
	by := dollar()
	call := Call{Usage: llm.TokenUsage{Input: 1_000_000}}
	require.NoError(t, s.Record(ctx, by, call))

	by.Prices.Input = usd(3)
	total := func() Total {
		t.Helper()
		got, err := l.Total(ctx, Filter{TaskID: agentA})
		require.NoError(t, err)
		return got
	}
	assert.Equal(t, usd(1), total().CostUSD)
	require.NoError(t, s.Record(ctx, by, call))
	assert.Equal(t, usd(4), total().CostUSD, "each call by the price it was made at, in one session")

	by.Prices = Prices{}
	require.NoError(t, s.Record(ctx, by, call))
	got := total()
	assert.Equal(t, usd(4), got.CostUSD, "a price that is removed does not take what was spent with it")
	assert.Equal(t, int64(1_000_000), got.UnpricedTokens)
	assert.Equal(t, StatusUnknown, got.CostStatus)

	by.Prices = dollar().Prices
	require.NoError(t, s.Record(ctx, by, call))
	got = total()
	assert.Equal(t, usd(5), got.CostUSD)
	assert.Equal(t, StatusUnknown, got.CostStatus, "one unknown part stays unknown")

	other := agentRun(l, agentB)
	by.Prices = Prices{}
	require.NoError(t, other.Record(ctx, by, call))
	by.Prices = Prices{Input: usd(-1), Output: usd(1)}
	require.NoError(t, other.Record(ctx, by, call), "tokens are counted whatever the price is")
	got, err := l.Total(ctx, Filter{TaskID: agentB})
	require.NoError(t, err)
	assert.Nil(t, got.CostUSD)
	assert.Equal(t, int64(2_000_000), got.UnpricedTokens)
}

func TestSmallAmountsAddUpExactly(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	by := dollar()
	by.Prices = Prices{Input: usd(0.0001), Output: usd(0)}
	s := agentRun(l, agentA)
	for range 100 {
		require.NoError(t, s.Record(ctx, by, Call{Usage: llm.TokenUsage{Input: 1, CacheWrite: 1}}))
	}
	assert.Equal(t, "0.0000000125", costText(t, l), "a hundred tokens at a hundredth of a cent per million, written to the cache")

	// Ten times 0.1 is 1 and a budget of 1 holds it, which binary fractions get wrong
	by.Prices = Prices{Input: usd(0.1), Output: usd(0)}
	for i := range 10 {
		s := agentRun(l, agentB)
		// 800,000 tokens at the cache-write rate are the $0.10 that a million plain ones cost
		require.NoError(t, s.Reserve(ctx, by, Reservation{BudgetUSD: 1, InputTokens: 800_000, For: time.Hour}), "call %d", i)
		require.NoError(t, s.Record(ctx, by, Call{Usage: llm.TokenUsage{Input: 1_000_000}}))
	}
	var budget *BudgetError
	require.ErrorAs(t, agentRun(l, agentB).Reserve(ctx, by, Reservation{BudgetUSD: 1, InputTokens: 1, For: time.Hour}), &budget)
	assert.Equal(t, 1.0, budget.SpentUSD)
	assert.InDelta(t, 0.000000125, budget.NeededUSD, 1e-15)
}

func TestReserveAndSettle(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	// The most this call can cost is 400,000 x $1.25 + 50,000 x $2 = $0.60
	r := Reservation{BudgetUSD: 1, InputTokens: 400_000, OutputTokens: 50_000, For: time.Hour}
	first, second := agentRun(l, agentA), agentRun(l, agentA)
	require.NoError(t, first.Reserve(ctx, dollar(), r))

	err := second.Reserve(ctx, dollar(), r)
	require.ErrorIs(t, err, ErrBudgetReached)
	var budget *BudgetError
	require.ErrorAs(t, err, &budget)
	assert.Equal(t, BudgetError{BudgetUSD: 1, SpentUSD: 0, ReservedUSD: 0.6, NeededUSD: 0.6, Until: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}, *budget)
	require.NoError(t, agentRun(l, agentB).Reserve(ctx, dollar(), r), "another agent has a budget of its own")
	require.NoError(t, first.Reserve(ctx, dollar(), r), "a session's next reservation replaces its last")

	got, err := l.Total(ctx, Filter{TaskID: agentA})
	require.NoError(t, err)
	assert.Equal(t, Total{}, got, "a call that is not answered yet used nothing")

	require.NoError(t, first.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 100_000}}))
	require.NoError(t, second.Reserve(ctx, dollar(), r), "what the first did not use is free again: 0.1 and 0.6 fit")
	require.ErrorIs(t, first.Reserve(ctx, dollar(), r), ErrBudgetReached)
	raised := r
	raised.BudgetUSD = 1.3
	require.NoError(t, first.Reserve(ctx, dollar(), raised), "a raised budget counts at once, to the cent")

	// The run model failed and the fallback answers: the session still has one call at a time
	fallback := dollar()
	fallback.Slot, fallback.ConnectionID = "fallback", "c2"
	require.NoError(t, first.Reserve(ctx, fallback, raised))
	require.NoError(t, first.Close(ctx))
	require.NoError(t, first.Close(ctx))
	require.NoError(t, second.Close(ctx))
	var rows, reserved int
	require.NoError(t, l.db.QueryRow(ctx, `SELECT COUNT(*), COUNT(reserved_until) FROM model_usage WHERE task_id = $1`, agentA).Scan(&rows, &reserved))
	assert.Equal(t, []int{1, 0}, []int{rows, reserved}, "closing gives everything back and leaves only what was used")
}

func TestReserveRefusesWhatItCannotCount(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	r := Reservation{BudgetUSD: 1, InputTokens: 1, For: time.Hour}
	unpriced := dollar()
	unpriced.Prices.Output = nil
	assert.ErrorIs(t, agentRun(l, agentA).Reserve(ctx, unpriced, r), ErrNoPrice)
	assert.Error(t, l.Open(Subject{Use: "chat"}).Reserve(ctx, dollar(), r), "only agents have budgets")
	for name, bad := range map[string]Reservation{
		"no time":         {BudgetUSD: 1},
		"negative tokens": {BudgetUSD: 1, InputTokens: -1, For: time.Hour},
		"negative budget": {BudgetUSD: -1, For: time.Hour},
		"no number":       {BudgetUSD: math.NaN(), For: time.Hour},
	} {
		err := agentRun(l, agentA).Reserve(ctx, dollar(), bad)
		assert.Error(t, err, name)
		assert.NotErrorIs(t, err, ErrBudgetReached, name)
	}
	free := dollar()
	free.Prices = Prices{Input: usd(0), Output: usd(0)}
	assert.NoError(t, agentRun(l, agentA).Reserve(ctx, free, Reservation{BudgetUSD: 0.01, InputTokens: 1_000_000_000, For: time.Hour}), "a model that is free on purpose fits any budget")
	assert.Equal(t, "null", costText(t, l), "a reservation is no cost")
}

func TestConcurrentCallsNeverPassTheBudget(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	// Each call reserves $0.07 and costs all of it, so 14 fit in $1 and a fifteenth does not
	r := Reservation{BudgetUSD: 1, InputTokens: 40_000, OutputTokens: 10_000, For: time.Hour}
	used := Call{Usage: llm.TokenUsage{Input: 40_000, CacheWrite: 40_000, Output: 10_000}}
	var passed, refused atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 60 {
		wg.Go(func() {
			<-start
			s := agentRun(l, agentA)
			switch err := s.Reserve(ctx, dollar(), r); {
			case errors.Is(err, ErrBudgetReached):
				refused.Add(1)
			case err != nil:
				t.Errorf("reserving: %v", err)
			default:
				passed.Add(1)
				if err := s.Record(ctx, dollar(), used); err != nil {
					t.Errorf("recording: %v", err)
				}
			}
		})
	}
	close(start)
	wg.Wait()
	assert.Equal(t, int64(14), passed.Load())
	assert.Equal(t, int64(46), refused.Load())
	assert.Equal(t, "0.98", costText(t, l))
}

func TestConcurrentRunsWithManyCallsNeverPassTheBudget(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	// Calls use half of what they reserve, some fail and some runs die, so reservations come and go all the while
	r := Reservation{BudgetUSD: 1, InputTokens: 40_000, OutputTokens: 10_000, For: time.Hour}
	done := make(chan struct{})
	var watch, runs sync.WaitGroup
	watch.Go(func() {
		for {
			var over bool
			if err := l.db.QueryRow(ctx, `SELECT COALESCE(SUM(COALESCE(cost_usd, 0) + reserved_usd), 0) > 1 FROM model_usage`).Scan(&over); err != nil || over {
				t.Errorf("spent and reserved passed the budget: %v, %v", over, err)
				return
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})
	for i := range 20 {
		runs.Go(func() {
			s := agentRun(l, agentA)
			for call := 0; ; call++ {
				err := s.Reserve(ctx, dollar(), r)
				if errors.Is(err, ErrBudgetReached) {
					break
				}
				if err != nil {
					t.Errorf("reserving: %v", err)
					break
				}
				if (i+call)%4 == 0 {
					continue
				}
				if err := s.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 15_000, Output: 10_000}}); err != nil {
					t.Errorf("recording: %v", err)
				}
			}
			if err := s.Close(ctx); err != nil {
				t.Errorf("closing: %v", err)
			}
		})
	}
	runs.Wait()
	close(done)
	watch.Wait()
	got, err := l.Total(ctx, Filter{TaskID: agentA})
	require.NoError(t, err)
	require.NotNil(t, got.CostUSD)
	assert.LessOrEqual(t, *got.CostUSD, 1.0)
	assert.Greater(t, *got.CostUSD, 0.0)
}

func TestACrashedRunDoesNotHoldTheBudgetDown(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	r := Reservation{BudgetUSD: 1, InputTokens: 800_000, For: time.Hour}
	crashed := agentRun(l, agentA)
	require.NoError(t, crashed.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 10}}))
	r.InputTokens = 790_000
	require.NoError(t, crashed.Reserve(ctx, dollar(), r))
	// Its server goes away here, so nothing settles or closes
	next := agentRun(l, agentA)
	require.ErrorIs(t, next.Reserve(ctx, dollar(), r), ErrBudgetReached)
	_, err := l.db.Exec(ctx, `UPDATE model_usage SET reserved_until = clock_timestamp() - interval '1 millisecond' WHERE reserved_until IS NOT NULL`)
	require.NoError(t, err)
	require.NoError(t, next.Reserve(ctx, dollar(), r), "the time of the reservation has passed")

	got, err := l.Total(ctx, Filter{TaskID: agentA})
	require.NoError(t, err)
	assert.Equal(t, usd(0.00001), got.CostUSD, "what it had spent still counts")

	// It was only slow: what it used counts all the same
	require.NoError(t, crashed.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 90}}))
	got, err = l.Total(ctx, Filter{TaskID: agentA})
	require.NoError(t, err)
	assert.Equal(t, usd(0.0001), got.CostUSD)
}

func TestAReservationEndsWhenItsTimeIsUp(t *testing.T) {
	ctx := t.Context()
	l := testLedger(t, december)
	require.NoError(t, agentRun(l, agentA).Reserve(ctx, dollar(), Reservation{BudgetUSD: 1, InputTokens: 800_000, For: 90 * time.Minute}))
	var left time.Duration
	require.NoError(t, l.db.QueryRow(ctx, `SELECT reserved_until - clock_timestamp() FROM model_usage`).Scan(&left))
	assert.InDelta(t, 90*time.Minute, left, float64(time.Minute), "by the database's clock, which every replica shares")
}

func TestASessionCountsTowardsTheMonthItStartedIn(t *testing.T) {
	ctx := t.Context()
	// One second before January in UTC, seen by a server whose own clock already shows January
	auckland := time.FixedZone("NZDT", 13*3600)
	now := time.Date(2027, 1, 1, 12, 59, 59, 0, auckland)
	l := testLedger(t, now)
	l.now = func() time.Time { return now }
	r := Reservation{BudgetUSD: 1, InputTokens: 800_000, For: time.Hour}
	old := agentRun(l, agentA)
	require.NoError(t, old.Reserve(ctx, dollar(), r))

	now = now.Add(time.Second)
	require.NoError(t, old.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 900_000}}))
	err := old.Reserve(ctx, dollar(), r)
	var budget *BudgetError
	require.ErrorAs(t, err, &budget, "a run goes on under the budget of the month it started in")
	assert.Equal(t, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), budget.Until)

	fresh := agentRun(l, agentA)
	require.NoError(t, fresh.Reserve(ctx, dollar(), r), "a new month starts with the whole budget")
	require.NoError(t, fresh.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 100_000}}))
	for month, want := range map[time.Time]float64{december: 0.9, now: 0.1, time.Date(2027, 1, 31, 23, 59, 59, 0, time.UTC): 0.1} {
		got, err := l.Total(ctx, Filter{Month: month, TaskID: agentA})
		require.NoError(t, err)
		assert.Equal(t, usd(want), got.CostUSD, month.String())
	}
}

func TestWhatWasSpentIsRecordedAfterACancel(t *testing.T) {
	l := testLedger(t, december)
	s := agentRun(l, agentA)
	require.NoError(t, s.Reserve(t.Context(), dollar(), Reservation{BudgetUSD: 1, InputTokens: 800_000, For: time.Hour}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, s.Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 500_000}}))
	require.NoError(t, s.Close(ctx))
	assert.Equal(t, "0.5", costText(t, l))
}

func TestPruneKeepsTwoYears(t *testing.T) {
	ctx := t.Context()
	now := december
	l := testLedger(t, now)
	l.now = func() time.Time { return now }
	for _, m := range []time.Time{time.Date(2024, 11, 30, 23, 59, 59, 0, time.UTC), time.Date(2024, 12, 1, 0, 0, 0, 0, time.UTC), december} {
		now = m
		require.NoError(t, agentRun(l, agentA).Record(ctx, dollar(), Call{Usage: llm.TokenUsage{Input: 1}}))
	}
	n, err := l.Prune(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	got, err := l.Total(ctx, Filter{Month: time.Date(2024, 12, 5, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	assert.Equal(t, int64(1), got.Calls)
}

func TestALongPromptIsReservedAtItsOwnPrice(t *testing.T) {
	p := Prices{Input: usd(1), Output: usd(1), Long: &Long{Above: 100, InputTimes: 5, OutputTimes: 2}}
	short, err := p.most(100, 100)
	require.NoError(t, err)
	long, err := p.most(101, 100)
	require.NoError(t, err)
	assert.Equal(t, "0.000225", numeric(short))
	assert.Equal(t, "0.00083125", numeric(long), "101 at 5 and a quarter more for the cache, 100 at 2")
}
