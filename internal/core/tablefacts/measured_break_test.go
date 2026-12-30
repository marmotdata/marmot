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

// nightly checks the source once a night for some nights.
func (b *bench) nightly(nights int) {
	b.Helper()
	for range nights {
		b.check()
		b.now = b.now.Add(minAge)
	}
}

func (b *bench) paid(names ...string) (out []*asset.Asset) {
	b.Helper()
	for _, n := range names {
		out = append(out, b.table(n, "status text"))
		b.exec(`INSERT INTO shop.` + n + ` SELECT 'paid' FROM generate_series(1, 20)`)
	}
	return out
}

func TestTablesThatCannotBeReadDoNotKeepOthersFromBeingRead(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		broken int
		err    error
	}{
		"three the source refuses":       {maxFailures, dataquery.ErrCheckFailed},
		"one whose plan never comes":     {1, dataquery.ErrCheckUnplanned},
		"one larger than a run may read": {1, dataquery.ErrCheckBudget},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			tables := b.paid("a", "b", "c", "d", "e")
			b.source.answer = func(s string) error {
				for _, n := range []string{"a", "b", "c"}[:c.broken] {
					if strings.Contains(s, "shop."+n) {
						return c.err
					}
				}
				return nil
			}
			if c.err == dataquery.ErrCheckBudget { //nolint:errorlint // the case's own
				b.checker.checks = &spending{b.source}
			}
			b.nightly(5)
			assert.NotEmpty(t, b.facts(tables[4]), "the last table was never measured in five nights")
		})
	}
}

// spending is a source that bills by use, whose second table alone is more than a run's budget.
type spending struct{ *database }

func (s *spending) TablesToCheck(ctx context.Context, source string) ([]dataquery.CheckTable, func(string) string, error) {
	tables, quote, err := s.database.TablesToCheck(ctx, source)
	return append([]dataquery.CheckTable{tables[1], tables[0]}, tables[2:]...), quote, err
}

func (s *spending) RunCheck(ctx context.Context, source, statement string, most int64, budget *int64, tables ...dataquery.CheckTable) (*dataquery.QueryResult, error) {
	cost := int64(10 << 20)
	if strings.Contains(statement, "shop.a") {
		cost = 2 * dataquery.CheckBudget
	}
	if cost > *budget {
		return nil, dataquery.ErrCheckBudget
	}
	*budget -= cost
	s.database.answer = nil
	return s.database.RunCheck(ctx, source, statement, most, budget, tables...)
}

func TestATableAboutPeopleIsNotCounted(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("patients", "care_plan text", "interpreter text")
	b.exec(`INSERT INTO shop.patients SELECT CASE WHEN n <= 12 THEN 'palliative' ELSE 'standard' END, CASE WHEN n = 1 THEN 'x' END FROM generate_series(1, 40) n`)
	read := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: "SELECT care_plan FROM shop.patients", Columns: []string{"care_plan"}, MRNs: []string{*a.MRN}}
	require.NotEqual(t, sensitivity.Clean, b.checker.judge.Classify(context.Background(), read).Class, "the check does not find its columns clean")
	b.check()
	assert.Empty(t, b.source.asked)
	assert.Empty(t, b.facts(a))
}

func TestColumnsThatSayWhoAreNotRead(t *testing.T) {
	t.Parallel()
	for _, column := range []string{
		"region_head", "region_director", "regional_unit_chief", "country_president", "unit_principal", "stage_presenter", "status_updater", "type_physician", "unit_surgeon", "unit_therapist",
		"region_leiter", "region_chef", "region_responsable", "region_jefe", "region_direktor", "unidad_estado_medico", "tipo_medico", "pays_directeur", "unit_arzt", "status_bearbeiter", "estado_responsable",
	} {
		_, read := categoryRank(asset.SchemaColumn{Name: column, Type: "text"})
		assert.False(t, read, column)
	}
}

func TestTheNameOfAHeadIsNotKept(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("stores", "region_head text", "note text")
	b.exec(`INSERT INTO shop.stores SELECT CASE WHEN n <= 15 THEN 'Ada Lovelace' ELSE 'Grace Hopper' END FROM generate_series(1, 40) n`)
	b.check()
	assert.Empty(t, b.facts(a)["region_head"].Values)
}

// No pattern tells every name from a label, so a column that may be called after people is not read at all.
func TestColumnsThatMayHoldNamesOfAnyShapeAreNotRead(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"referral_source", "channel", "group", "class", "origin", "segment", "reason", "result"} {
		_, read := categoryRank(asset.SchemaColumn{Name: column, Type: "text"})
		assert.False(t, read, column)
	}
}

func TestTheNewestMeasurementOfTwoSourcesStands(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "status text", "note text")
	b.exec(`INSERT INTO shop.orders SELECT 'draft' FROM generate_series(1, 100)`)
	require.NoError(t, b.checker.Check(context.Background(), "old name"))
	b.now = b.now.Add(20 * 24 * time.Hour)
	for name, change := range map[string]string{
		"it is empty now":       `DELETE FROM shop.orders`,
		"it is no category now": `UPDATE shop.orders SET status = 'a sentence that somebody wrote and that goes on for long'`,
	} {
		t.Run(name, func(t *testing.T) {
			b.T = t
			b.exec(change)
			b.now = b.now.Add(minAge)
			require.NoError(t, b.checker.Check(context.Background(), "new name"))
			assert.Empty(t, b.facts(a)["status"].Values, "three weeks old, and measured since")
		})
	}
}

func TestWhatNoLongerFitsATableIsNotTold(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "id integer!", "shipped_at timestamp")
	b.exec(`INSERT INTO shop.orders SELECT n, CASE WHEN n > 40 THEN now() END FROM generate_series(1, 100) n`)
	b.check()
	require.Equal(t, int64(40), b.facts(a)["shipped_at"].Empty)
	b.exec(`UPDATE shop.orders SET shipped_at = now()`)
	b.exec(`ALTER TABLE shop.orders ALTER shipped_at SET NOT NULL`)
	_, err := b.assets.Update(context.Background(), a.ID, asset.UpdateInput{Schema: schemaOf("id integer!", "shipped_at timestamp!")})
	require.NoError(t, err)
	b.now = b.now.Add(minAge)
	b.check()
	assert.Empty(t, b.facts(a)["shipped_at"].Said(maxMeasured), "its column cannot be empty any more")
}

func TestWhatPeopleWroteIsNotCrowdedOut(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "id integer!", "status text")
	b.exec(`INSERT INTO shop.orders SELECT n, (ARRAY['awaiting payment', 'awaiting shipment', 'partially shipped', 'returned to sender', 'cancelled by shop'])[1 + n % 5] FROM generate_series(1, 100) n`)
	b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ($1, 'status', $2)`, a.ID,
		`Only rows with "shipped" or "partially shipped" count as sales. A return stays in the table and is taken off revenue in the month it comes back, never in the month of the sale.`)
	marks, err := b.marks.ListFieldAnnotations(context.Background(), a.ID)
	require.NoError(t, err)
	statement := "SELECT status FROM orders"
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: statement, Columns: []string{"status"}, MRNs: []string{*a.MRN}}
	judge := func(o sensitivity.Origin) sensitivity.Held { return b.checker.judge.Classify(context.Background(), o) }
	said := func() string {
		measured, err := b.reader.Of(context.Background(), a)
		require.NoError(t, err)
		facts, _ := Of(a.Providers, a.Schema, a.Metadata).With(a.Schema, marks).WithMeasured(measured).Told(statement, *a.MRN, from, judge)
		return strings.Join(facts.Lines(statement, Room), "\n")
	}
	require.Contains(t, said(), "count as sales")
	b.check()
	assert.Contains(t, said(), "count as sales")
}

func TestALineSaysWhereItWasCounted(t *testing.T) {
	t.Parallel()
	m := Measured{Column: "status", Rows: 100, Values: []Value{{Value: "paid", Rows: 100}}, Source: "warehouse", CheckedAt: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}
	assert.Contains(t, m.line(), "20 December 2026")
	assert.Contains(t, m.line(), "warehouse")
}

func TestAServerThatStopsKeepsWhatItHad(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("orders")[0]
	b.check()
	require.NotEmpty(t, b.facts(a)["status"].Values)
	b.now = b.now.Add(minAge)
	ctx, stop := context.WithCancel(context.Background())
	b.source.answer = func(s string) error {
		if strings.Contains(s, "GROUP BY") {
			stop()
			return fmt.Errorf("%w: it was cancelled", dataquery.ErrCheckOff)
		}
		return nil
	}
	require.NoError(t, b.checker.Check(ctx, "shop"))
	b.source.answer = nil
	b.now = b.now.Add(time.Hour)
	b.check()
	assert.NotEmpty(t, b.facts(a)["status"].Values, "neither kept nor measured again when the server is back")
}

func TestHealthAndOriginAreNotListed(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	columns := []string{"hiv_status text", "pregnancy_status text", "immigration_status text", "ethnic_group text"}
	for i, c := range columns {
		a := b.table(fmt.Sprintf("visits%d", i), c)
		name, _, _ := strings.Cut(c, " ")
		b.exec(fmt.Sprintf(`INSERT INTO shop.visits%d SELECT CASE WHEN n < 15 THEN 'positive' ELSE 'negative' END FROM generate_series(1, 100) n`, i))
		b.check()
		assert.Empty(t, b.facts(a)[name].Values, name)
	}
}

func TestAMarkMadeDuringACheckHolds(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "status text", "region text")
	b.exec(`INSERT INTO shop.orders SELECT 'paid', 'north' FROM generate_series(1, 20)`)
	b.source.answer = func(s string) error {
		if strings.Contains(s, `GROUP BY "status"`) {
			b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'status', true), ($1, 'region', true)`, a.ID)
		}
		return nil
	}
	b.check()
	assert.NotContains(t, strings.Join(b.source.asked, "\n"), `GROUP BY "region"`)
	assert.Empty(t, b.facts(a))
	assert.Zero(t, b.stored(a))
}

func TestWhatIsMarkedLaterIsDeletedThoughNobodyOpensTheTable(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("orders", "status text")
	b.exec(`INSERT INTO shop.orders SELECT 'paid' FROM generate_series(1, 20)`)
	b.check()
	require.Equal(t, 2, b.stored(a))
	b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'status', true)`, a.ID)
	b.now = b.now.Add(maxAge + minAge)
	b.check()
	assert.Zero(t, b.stored(a), "marked, and past its 30 days")
}

func TestCategoriesAreListedWhereTheCountIsRefused(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.paid("orders")[0]
	// ClickHouse answers a count from a table's statistics, and its plan then names no table, while that of a list does
	b.source.answer = func(s string) error {
		if strings.HasPrefix(s, "SELECT count(*)") {
			return dataquery.ErrCheckRefused
		}
		return nil
	}
	b.check()
	assert.Len(t, b.facts(a)["status"].Values, 1)
}

func TestNegativeCodesAreTold(t *testing.T) {
	t.Parallel()
	kept, others, _ := keepable([]Value{{Value: "1", Number: true, Rows: 50}, {Value: "-1", Number: true, Rows: 50}}, minShared, maxKinds)
	assert.Len(t, kept, 2)
	assert.Zero(t, others)
}
