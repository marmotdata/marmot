package tablefacts

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// billed is a source that bills by what is read: counting a table takes all but a little of a run's budget, and listing one column a tenth of it.
type billed struct{ *database }

func (s *billed) RunCheck(ctx context.Context, source, statement string, most int64, budget *int64, tables ...dataquery.CheckTable) (*dataquery.QueryResult, error) {
	cost := int64(dataquery.CheckBudget / 10)
	if strings.HasPrefix(statement, "SELECT count(*)") {
		cost = dataquery.CheckBudget/10*9 + 100
	}
	if cost > *budget {
		return nil, dataquery.ErrCheckBudget
	}
	*budget -= cost
	return s.database.RunCheck(ctx, source, statement, most, budget, tables...)
}

func TestACountDoesNotTakeWhatTheListsNeedEveryNight(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("orders")[0]
	b.checker.checks = &billed{b.source}
	b.nightly(5)
	assert.NotEmpty(t, b.facts(a)["status"].Values, "a count of the whole table was paid for each night, and never the list a tenth of it buys")
}

func TestVersionsOfOneRowAreNotCountedAsRows(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "id integer", "status text")
	// ClickHouse keeps the row an update replaced until it merges, so all of these are closed to a query with FINAL
	b.exec(`INSERT INTO shop.orders SELECT n, s FROM generate_series(1, 100) n, unnest(ARRAY['open', 'closed']) s`)
	for _, engine := range []string{"ReplacingMergeTree", "CollapsingMergeTree", "VersionedCollapsingMergeTree", "ReplicatedReplacingMergeTree", "SharedReplacingMergeTree"} {
		b.exec(`UPDATE assets SET providers = '{ClickHouse}', metadata = jsonb_build_object('engine', $2::text) WHERE id = $1`, a.ID, engine)
		b.check()
		assert.Empty(t, b.facts(a)["status"].Said(maxMeasured), engine)
		b.now = b.now.Add(minAge)
	}
}

func TestAResultIsToldWhatItsOwnSourceHeld(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "status text")
	// Two databases of one name, such as a live one and a copy to test on, share an asset
	b.exec(`INSERT INTO shop.orders SELECT 'paid' FROM generate_series(1, 100)`)
	require.NoError(t, b.checker.Check(context.Background(), "live"))
	b.now = b.now.Add(time.Hour)
	b.exec(`UPDATE shop.orders SET status = 'dummy'`)
	require.NoError(t, b.checker.Check(context.Background(), "staging"))
	measured, err := b.reader.Of(context.Background(), a)
	require.NoError(t, err)
	statement := "SELECT status FROM orders"
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "live", Statement: statement, Columns: []string{"status"}, MRNs: []string{*a.MRN}}
	told, _ := Of(a.Providers, a.Schema, a.Metadata).WithMeasured(measured).Told(statement, *a.MRN, from, func(o sensitivity.Origin) sensitivity.Held { return b.checker.judge.Classify(context.Background(), o) })
	assert.NotContains(t, strings.Join(told.Lines(statement, Room), "\n"), "dummy")
}

func TestWhatADeletedPipelineLeftIsDeleted(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("orders")[0]
	b.check()
	require.NotZero(t, b.stored(a))
	b.source.off = true
	b.now = b.now.Add(toldAge + minAge)
	require.NoError(t, b.checker.Check(context.Background(), "another pipeline, not switched on"))
	assert.Zero(t, b.stored(a), "past its 60 days, and its own pipeline never runs again")
}

func TestPersonalCircumstancesAreNotListed(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"covid_status", "cancer_stage", "tumour_grade", "diabetes_type", "parole_status", "deportation_status", "suicide_risk_level"} {
		_, read := categoryRank(asset.SchemaColumn{Name: column, Type: "text"})
		assert.False(t, read, column)
	}
}

// The words for a person's circumstances stand here for something else.
func TestOrdinaryKindsAreListed(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"membership_tier", "third_party_type", "body_type"} {
		_, read := categoryRank(asset.SchemaColumn{Name: column, Type: "text"})
		assert.True(t, read, column)
	}
}

func TestAFileSomebodyWritesToIsCountedAfterTheNextRun(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("orders")[0]
	b.source.answer = func(string) error { return dataquery.ErrCheckBusy }
	b.check()
	assert.Zero(t, b.stored(a))
	assert.Len(t, b.source.asked, 1, "the rest waits as well")
	b.source.answer = nil
	b.now = b.now.Add(time.Minute)
	b.check()
	assert.NotEmpty(t, b.facts(a)["status"].Values)
}

func TestATableSomebodyChangesIsInNobodysWay(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	var tables []*asset.Asset
	// More than a run measures, so that busy ones must not take the places of others
	for i := range maxTablesARun + 1 {
		tables = append(tables, b.paid(fmt.Sprintf("t%d", i))...)
	}
	last := tables[maxTablesARun]
	busy := func(s string) bool { return strings.Contains(s, "shop.t0") && strings.Contains(s, "GROUP BY") }
	b.source.answer = func(s string) error {
		if busy(s) {
			return dataquery.ErrCheckTableBusy
		}
		return nil
	}
	asked := func() (n int) {
		for _, s := range b.source.asked {
			if busy(s) {
				n++
			}
		}
		return n
	}
	for range 3 {
		b.check()
		assert.Equal(t, 1, asked(), "once in each run")
		assert.Zero(t, b.stored(tables[0]))
		assert.NotEmpty(t, b.facts(last)["status"].Values)
		b.now = b.now.Add(time.Minute)
	}
	b.source.answer = nil
	b.check()
	assert.NotEmpty(t, b.facts(tables[0])["status"].Values)
}
