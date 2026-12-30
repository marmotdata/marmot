package tablefacts

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestWhatSaysThatAFigureAddsUp(t *testing.T) {
	t.Parallel()
	about := &table{Asset: &sensitivity.Asset{Marked: []sensitivity.Column{{Name: "figure", Description: "Number of beds"}}}}
	for name, want := range map[string]bool{
		"qty": true, "births": true, "num_calls": true, "revenue_eur": true, "tonnes": true, "duration_ms": true, "energy_kwh": true, "corporate_units": true, "separate_items": true, "iterations": true, "population": true, "weight": true, "figure": true,
		"value": false, "values": false, "amount1": false, "obs": false, "obs_value": false, "measure2": false, "temperature": false, "temperatures": false, "ph": false, "level_m": false, "status": false, "radius": false, "num": false, "x1": false,
		"unit_cost_per_kg": false, "average_orders": false, "births_rate": false,
	} {
		assert.Equal(t, want, about.addsUp(asset.SchemaColumn{Name: name, Type: "numeric"}), name)
	}
	for said, want := range map[string]bool{
		"Number of homes that are let": true, "Revenue": true, "Paid out, in EUR": true, "Total of the year": true, "Output (MWh)": true, "Unit: tonnes": true, "Flights per month": true, "The total quantity of grain": true,
		"The value": false, "Homes that are let": false, "Water temperature in celsius": false, "Observed value": false, "Share of births": false, "Cost per unit": false, "Yield (t/ha)": false, "": false,
	} {
		assert.Equal(t, want, about.addsUp(asset.SchemaColumn{Name: "value", Type: "numeric", Comment: said}), said)
	}
}

// guesses are the repeats that a person sees and no model is told.
func (b *bench) guesses(a *asset.Asset, column string) []Repeat {
	b.Helper()
	a, err := b.assets.Get(context.Background(), a.ID)
	require.NoError(b, err)
	measured, err := b.reader.ForPerson().Of(context.Background(), a)
	require.NoError(b, err)
	var out []Repeat
	facts := 0
	for _, m := range measured {
		for _, r := range m.Repeats {
			if !r.Guess {
				facts++
			} else if m.Column == column {
				out = append(out, r)
			}
		}
	}
	assert.Len(b, Table{}.WithMeasured(measured).RepeatLines(), facts, "a model gets no guess, not even when a page's facts are handed on")
	return out
}

func TestARepeatOfFiguresNobodyKnowsIsAGuess(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	made := func(name string, columns ...string) *asset.Asset {
		return b.table(name, append([]string{"kind text", "report_year integer"}, columns...)...)
	}
	fill := func(name, extra string) {
		b.exec(`INSERT INTO shop.` + name + ` SELECT k, y, y * 7919 % 5003` + extra + ` FROM generate_series(2010, 2022) y, unnest(ARRAY['north', 'nord']) k, generate_series(1, 5)`)
	}
	guesses := map[string]*asset.Asset{
		"readings_a": made("readings_a", "value numeric"), "readings_b": made("readings_b", "obs numeric", "amount1 numeric"),
		"in_percent": made("in_percent", "value numeric", "unit text"), "mixed_units": made("mixed_units", "value numeric", "unit text"),
	}
	facts := map[string]*asset.Asset{
		"in_tonnes": made("in_tonnes", "value numeric", "unit text"), "with_arrivals": made("with_arrivals", "value numeric", "arrivals integer"),
	}
	fill("readings_a", "")
	fill("readings_b", ", y * 7919 % 5003 * 3 % 4001")
	fill("in_percent", ", '%'")
	fill("mixed_units", ", CASE WHEN y % 2 = 0 THEN 'tonnes' ELSE 'percent' END")
	fill("in_tonnes", ", 'tonnes'")
	fill("with_arrivals", ", y * 7919 % 5003 * 3 % 4001")
	b.check()
	for name, a := range guesses {
		assert.Empty(t, b.repeats(a, "kind"), name)
		assert.Len(t, b.guesses(a, "kind"), 1, name)
	}
	for name, a := range facts {
		assert.Len(t, b.repeats(a, "kind"), 1, name)
	}
}

func TestAPersonMakesAGuessAFact(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	ctx := context.Background()
	a := b.table("readings", "kind text", "report_year integer", "value numeric")
	b.exec(`INSERT INTO shop.readings SELECT k, y, y * 7919 % 5003 FROM generate_series(2010, 2022) y, unnest(ARRAY['north', 'nord']) k`)
	b.check()
	guess := b.guesses(a, "kind")
	require.Len(t, guess, 1)
	id := guess[0].ID
	assert.ErrorIs(t, b.reader.TurnOff(ctx, a, SeesAll(true), id, "a key"), ErrNoLine, "who isn't shown it can't refuse it")
	assert.ErrorIs(t, b.reader.Confirm(ctx, a, SeesAll(true), "another", "Ana"), ErrNoLine)

	require.NoError(t, b.reader.Confirm(ctx, a, SeesAll(true), id, "Ana"))
	require.NoError(t, b.reader.Confirm(ctx, a, SeesAll(true), id, "Bo"))
	found := b.repeats(a, "kind")
	require.Len(t, found, 1)
	assert.Equal(t, "Ana", found[0].Confirmed.By, "the first keeps the name")
	known, err := b.reader.Page(ctx, a, allBut(), true)
	require.NoError(t, err)
	assert.Nil(t, known, "nothing is turned off")
	b.now = b.now.AddDate(0, 0, 31)
	b.check()
	assert.Len(t, b.repeats(a, "kind"), 1, "also when it is counted again")

	person := b.reader.ForPerson()
	require.NoError(t, person.TurnOff(ctx, a, SeesAll(true), id, "Bo"))
	assert.Empty(t, b.repeats(a, "kind"))
	assert.Empty(t, b.guesses(a, "kind"))
	require.NoError(t, person.TurnOn(ctx, a, SeesAll(true), id))
	assert.Empty(t, b.repeats(a, "kind"), "a guess again")
	require.Len(t, b.guesses(a, "kind"), 1)

	for i, said := range []string{"Number of arrivals", "Share of arrivals"} {
		require.NoError(t, b.marks.SetFieldAnnotation(ctx, a.ID, assetdetail.FieldAnnotationInput{Schema: "columns", Path: "value", Description: &said}, "Ana"))
		assert.Len(t, b.repeats(a, "kind"), 1-i, said)
		assert.Empty(t, b.guesses(a, "kind"), said)
	}
}
