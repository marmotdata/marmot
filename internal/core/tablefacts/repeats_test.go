package tablefacts

import (
	"context"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/sqlguard"
)

func byYears(xs ...float64) map[time.Time]float64 {
	out := map[time.Time]float64{}
	for i, x := range xs {
		out[time.Date(2000+i, 1, 1, 0, 0, 0, 0, time.UTC)] = x
	}
	return out
}

func TestWhichSumsAreTheSame(t *testing.T) {
	t.Parallel()
	uneven := []float64{41210, 38977, 52034, 47718, 60155, 39004, 71230, 44871, 58002, 49310, 66045, 40128, 53377}
	change := func(xs []float64, f func(i int, x float64) float64) []float64 {
		out := make([]float64, len(xs))
		for i, x := range xs {
			out[i] = f(i, x)
		}
		return out
	}
	of := func(f func(x float64) float64) []float64 {
		return change(uneven, func(_ int, x float64) float64 { return f(x) })
	}
	same := func(x float64) float64 { return x }
	for name, c := range map[string]struct {
		a, b []float64
		want verdict
	}{
		"equal":                     {uneven, uneven, theSame},
		"rounded":                   {uneven, of(func(x float64) float64 { return x + 0.4 }), theSame},
		"billions, rounded":         {of(func(x float64) float64 { return x * 1e6 }), of(func(x float64) float64 { return x*1e6 + 900 }), theSame},
		"below 0":                   {of(func(x float64) float64 { return -x }), of(func(x float64) float64 { return -x }), theSame},
		"below 0 and above":         {uneven, of(func(x float64) float64 { return -x }), different},
		"one of 13 differs":         {uneven, change(uneven, func(i int, x float64) float64 { return x + map[bool]float64{true: 500}[i == 4] }), theSame},
		"two of 13 differ":          {uneven, change(uneven, func(i int, x float64) float64 { return x + map[bool]float64{true: 500}[i%7 == 4] }), different},
		"3 of 13 by chance":         {uneven, change(uneven, func(i int, x float64) float64 { return x + map[bool]float64{true: 700}[i%4 != 0] }), different},
		"7 periods":                 {uneven[:7], uneven[:7], unsure},
		"8 periods":                 {uneven[:8], uneven[:8], theSame},
		"the same each year":        {of(func(float64) float64 { return 1200 }), of(func(float64) float64 { return 1200 }), unsure},
		"a straight line":           {change(uneven, func(i int, _ float64) float64 { return 1000 + 50*float64(i) }), change(uneven, func(i int, _ float64) float64 { return 1000 + 50*float64(i) }), unsure},
		"small counts":              {of(func(x float64) float64 { return math.Mod(x, 7) }), of(func(x float64) float64 { return math.Mod(x, 7) }), unsure},
		"small counts in thousands": {of(func(x float64) float64 { return 1000 * math.Mod(x, 7) }), of(func(x float64) float64 { return 1000 * math.Mod(x, 7) }), unsure},
		"nothing in either":         {of(func(float64) float64 { return 0 }), of(func(float64) float64 { return 0 }), unsure},
		"a thousandth more":         {uneven, of(func(x float64) float64 { return x * 1.001 }), different},
		"itself in cents":           {of(func(x float64) float64 { return x/100 + 0.01 }), of(func(x float64) float64 { return x/100 + 0.01 }), theSame},
		"none":                      {nil, of(same), unsure},
	} {
		_, _, got := agree(byYears(c.a...), byYears(c.b...), minPeriods, maxChance)
		assert.Equal(t, c.want, got, name)
	}
}

func TestStepBetweenSums(t *testing.T) {
	t.Parallel()
	for want, xs := range map[float64][]float64{1: {3, 7, 10}, 1000: {3000, 7000}, 0.25: {0.25, 1, 7.5}, 0.01: {1.25, 1.24}, 12: {24, -36, 0}, 0: {math.Pi, math.E}} {
		assert.InDelta(t, want, stepOf(xs), 1e-9)
	}
}

// The odds that the rule reckons with must not be lower than what really happens. At one in 10^12 nothing could be seen, so sides that have nothing to do with each other are compared at bars that some pass: 100 thousand comparisons in each of six ways that sums come about.
func TestChanceFindsNoMoreThanIsReckonedWith(t *testing.T) {
	t.Parallel()
	const each = 100_000
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same every time
	ways := map[string]func(at []float64){
		"whole numbers apart": func(xs []float64) {
			for i := range xs {
				xs[i] = float64(random.IntN(12))
			}
		},
		"counts about a mean": func(xs []float64) {
			for i := range xs {
				xs[i] = math.Round(40 + 4*random.NormFloat64())
			}
		},
		"a walk": func(xs []float64) {
			x := 30.0
			for i := range xs {
				x += math.Round(3 * random.NormFloat64())
				xs[i] = x
			}
		},
		"rounded to hundreds": func(xs []float64) {
			for i := range xs {
				xs[i] = 100 * float64(5+random.IntN(10))
			}
		},
		"few that are large": func(xs []float64) {
			for i := range xs {
				xs[i] = math.Round(5 * math.Exp(random.NormFloat64()))
			}
		},
		"tenths": func(xs []float64) {
			for i := range xs {
				xs[i] = math.Round(10*(2+0.3*random.NormFloat64())) / 10
			}
		},
	}
	for name, fill := range ways {
		for _, bar := range []struct {
			periods, least int
			chance         float64
		}{{4, 3, 1e-2}, {6, 3, 1e-2}, {5, 4, 1e-3}} {
			found := 0
			a, b := make([]float64, bar.periods), make([]float64, bar.periods)
			for range each {
				fill(a)
				fill(b)
				if _, _, v := agree(byYears(a...), byYears(b...), bar.least, bar.chance); v == theSame {
					found++
				}
			}
			assert.LessOrEqual(t, float64(found)/each, bar.chance, "%s, %d periods: %d", name, bar.periods, found)
		}
	}
}

func TestThePeriodsOfAStatement(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name, kind, first, last, by, where string
		text                               bool
		most                               int
	}{
		{"report_year", "integer", "2010", "2026", `"p"`, ` WHERE "p" >= 2014 AND "p" < 2026`, false, 16},
		{"report_year", "text", "2010", "2020", `"p"`, ` WHERE "p" >= '2010' AND "p" < '2021'`, false, 11},
		{"month", "text", "2019-03", "2026-02", `"p"`, ` WHERE "p" >= '2025-03' AND "p" < '2026-03'`, false, 84},
		{"month", "Int32", "201903", "202602", `"p"`, ` WHERE "p" >= 202503 AND "p" < 202603`, false, 84},
		{"sold_on", "date", "2010-03-05", "2020-12-31", `EXTRACT(YEAR FROM "p")`, ` WHERE "p" >= '2010-03-05' AND "p" < '2021-01-01'`, false, 10},
		{"sold_on", "timestamp", "2024-03-05", "2026-12-20", `EXTRACT(YEAR FROM "p") * 100 + EXTRACT(MONTH FROM "p")`, ` WHERE "p" >= '2025-12-01' AND "p" < '2026-12-01'`, false, 32},
		{"sold_on", "date", "2024-03-05", "2026-12-20", `substr("p", 1, 7)`, ` WHERE "p" >= '2025-12-01' AND "p" < '2026-12-01'`, true, 32},
		{"report_date", "integer", "20100305", "20201231", "", "", false, 0},
		{"report_year", "integer", "2016", "2022", "", "", false, 0},
		{"report_year", "integer", "1800", "2022", "", "", false, 0},
	} {
		cal, ok := calendarOf(asset.SchemaColumn{Name: c.name, Type: c.kind}, `"p"`, c.first, c.last, now, c.text)
		require.Equal(t, c.by != "", ok, c)
		if !ok {
			continue
		}
		assert.Equal(t, c.by, cal.by)
		assert.Equal(t, c.most, cal.most, c)
		_, where := cal.latestOf(`"p"`)
		assert.Equal(t, c.where, where)
	}
}

func TestWhatATableIsAskedToAddUp(t *testing.T) {
	t.Parallel()
	var names []string
	columns := []asset.SchemaColumn{}
	for _, c := range []string{"id integer", "store_id integer", "report_year integer", "qty integer", "cost numeric(10,2)", "footnote_1 integer", "zip_code integer", "pct_open numeric", "unit_price double precision", "is_open integer", "note text", "sizes integer[]", "kwh Nullable(Float64)", "during interval", "status integer", "hs_code bigint", "customer bigint"} {
		name, kind, _ := strings.Cut(c, " ")
		columns = append(columns, asset.SchemaColumn{Name: name, Type: kind})
	}
	for _, c := range numbers(columns, Table{Key: []string{"ID"}, References: []asset.ForeignKey{{Columns: []string{"customer"}}}}, nil) {
		names = append(names, c.Name)
	}
	assert.Equal(t, []string{"qty", "cost", "kwh"}, names)
}

// sales has a figure for each of some kinds in 13 years, 3 rows each, and what a year has over its share.
const sales = `INSERT INTO shop.sales (kind, report_year, qty, cost) SELECT k, y, CASE k WHEN 'total' THEN 3 * f ELSE f END, CASE k WHEN 'total' THEN 0 ELSE f + 5 END
	FROM (SELECT k, y, (y * 7919 % 5003) * 100 + r + CASE k WHEN 'north' THEN y * 31 % 977 WHEN 'south' THEN y * 57 % 911 WHEN 'west' THEN y * 83 % 877 ELSE 0 END AS f FROM generate_series(2010, 2022) y, generate_series(1, 3) r, unnest(ARRAY['north', 'south', 'west']) k) s`

func (b *bench) repeats(a *asset.Asset, column string) []Repeat {
	b.Helper()
	return b.facts(a)[column].Repeats
}

func TestATotalBesideItsParts(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("sales", "kind text", "report_year integer", "qty integer", "cost numeric")
	b.exec(sales)
	b.exec(`INSERT INTO shop.sales SELECT 'total', report_year, sum(qty), 1 FROM shop.sales GROUP BY report_year`)
	b.check()
	found := b.repeats(a, "kind")
	require.Len(t, found, 1)
	assert.Equal(t, `Where kind is "total", qty adds up to the same as all other values of kind together, in 13 of 13 years; cost doesn't (counted on 20 December 2026 in shop)`, found[0].Said("kind"))
	assert.Len(t, b.facts(a)["kind"].Values, 4, "the list of values is as it was")
	assert.Equal(t, int64(13), b.facts(a)["kind"].Values[3].Rows)
	assert.Len(t, b.source.asked, 2, "the sums come with the statement that lists the values")
	assert.NoError(t, sqlguard.CheckReadOnly(b.source.asked[1]))
	assert.Contains(t, b.source.asked[1], `SELECT "kind", "report_year", count(*), sum("qty"), sum("cost") FROM shop.sales GROUP BY "kind", "report_year" LIMIT `)

	b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'qty', true)`, a.ID)
	assert.Empty(t, b.repeats(a, "kind"), "once the number is marked")
	b.exec(`DELETE FROM asset_field_annotations`)
	assert.Empty(t, b.repeats(a, "kind"), "and it was deleted then")
	assert.Len(t, b.facts(a)["kind"].Values, 4)
}

func TestRowsFiledTwice(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("sales", "kind text", "report_year integer", "qty integer", "cost numeric")
	b.exec(sales)
	b.exec(`INSERT INTO shop.sales SELECT 'nord', report_year, qty, cost * 2 FROM shop.sales WHERE kind = 'north'`)
	// Of the year that isn't over one side has got its rows sooner, and some rows have no year or no figure
	b.exec(`INSERT INTO shop.sales SELECT 'north', 2026, n, n FROM generate_series(1, 9) n`)
	b.exec(`INSERT INTO shop.sales VALUES ('north', NULL, 77, 1), ('nord', 2015, NULL, NULL), (NULL, 2015, 31, 1)`)
	b.check()
	found := b.repeats(a, "kind")
	require.Len(t, found, 1)
	assert.Equal(t, `Where kind is "north", qty adds up to the same as where it is "nord", in 13 of 13 years; cost doesn't (counted on 20 December 2026 in shop)`, found[0].Said("kind"))

	ctx, all := context.Background(), SeesAll(true)
	require.NoError(t, b.reader.TurnOff(ctx, a, all, found[0].ID, "Ana"))
	assert.Empty(t, b.repeats(a, "kind"), "a person's word closes it")
	assert.Len(t, b.facts(a)["kind"].Values, 4, "and nothing else")
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.Empty(t, b.repeats(a, "kind"), "also when it is counted again")
	require.NoError(t, b.reader.TurnOn(ctx, a, all, found[0].ID))
	assert.Len(t, b.repeats(a, "kind"), 1)
	require.NoError(t, b.reader.TurnOff(ctx, a, all, countID("kind"), "Ana"))
	assert.Len(t, b.repeats(a, "kind"), 1, "the values are another line")
}

func TestWhatIsNoRepeat(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	columns := []string{"kind text", "report_year integer", "qty integer"}
	empty, one := b.table("empty", columns...), b.table("one", columns...)
	chance, young := b.table("chance", columns...), b.table("young", columns...)
	few := b.table("few", columns...)
	b.exec(`INSERT INTO shop.one SELECT 'north', y, y * 7919 % 5003 FROM generate_series(2010, 2022) y, generate_series(1, 3)`)
	// Two kinds agree in 3 of 20 years
	b.exec(`INSERT INTO shop.chance SELECT k, y, CASE WHEN k = 'north' OR y % 7 = 0 THEN y * 7919 % 5003 ELSE y * 6007 % 4999 END FROM generate_series(2002, 2021) y, unnest(ARRAY['north', 'south']) k`)
	b.exec(`INSERT INTO shop.young SELECT k, y, y * 7919 % 5003 FROM generate_series(2015, 2021) y, unnest(ARRAY['north', 'south']) k, generate_series(1, 3)`)
	b.exec(`INSERT INTO shop.few SELECT k, y, y * 7919 % 5003 FROM generate_series(2014, 2021) y, unnest(ARRAY['north', 'south']) k`)
	b.check()
	for name, a := range map[string]*asset.Asset{"empty": empty, "one value": one, "3 of 20 years": chance, "7 years": young, "8 rows with a value, which are too few to tell it": few} {
		assert.Empty(t, b.repeats(a, "kind"), name)
	}
	assert.Len(t, b.facts(chance)["kind"].Values, 2)
}

func TestRepeatsByMonthAndBelowNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("entries", "side text", "status text", "booked_at timestamptz", "amount_eur numeric(12,2)")
	// Every hour of 14 months, so also those that are in another month elsewhere
	b.exec(`INSERT INTO shop.entries SELECT s, 'open', at, CASE s WHEN 'back' THEN -1 ELSE 1 END * (extract(epoch FROM at)::bigint / 3600 * 7919 % 100003 - 60000) / 100.0
		FROM generate_series(timestamptz '2025-06-20 03:00+05', '2026-08-11 21:00-08', '1 hour') at, unnest(ARRAY['back', 'again']) s`)
	b.exec(`UPDATE shop.entries SET amount_eur = -amount_eur WHERE side = 'back'`)
	b.exec(`UPDATE shop.entries SET status = side`)
	b.check()
	found := b.repeats(a, "status")
	require.Len(t, found, 1)
	assert.Equal(t, Agreement{Column: "amount_eur", Periods: 13, Of: 13}, found[0].Same[0], "July 2025 to July 2026")
	assert.Equal(t, "month", found[0].Grain)
	assert.Equal(t, "booked_at", found[0].Period)
}

func TestAListingGoesWithoutSumsThatFail(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err    error
		atOnce bool
	}{"not planned": {dataquery.ErrCheckRefused, true}, "over the budget": {dataquery.ErrCheckBudget, true}, "too slow": {dataquery.ErrCheckTimeout, false}, "failed": {dataquery.ErrCheckFailed, false}} {
		b := newBench(t)
		a := b.table("sales", "kind text", "report_year integer", "qty integer", "cost numeric")
		b.exec(sales)
		b.source.answer = func(statement string) error {
			if strings.Contains(statement, "sum(") {
				return c.err
			}
			return nil
		}
		b.check()
		if c.atOnce {
			assert.Len(t, b.facts(a)["kind"].Values, 3, name)
			continue
		}
		assert.Empty(t, b.facts(a)["kind"].Values, name)
		b.now = b.now.Add(24 * time.Hour)
		b.check()
		assert.Len(t, b.facts(a)["kind"].Values, 3, "%s: the next run", name)
	}
}

func TestALargeTableIsAddedUpForItsLastPeriods(t *testing.T) {
	t.Parallel()
	for name, reads := range map[string]int64{"partitions of a warehouse": 200 << 20, "a scan of the whole": 80 << 30} {
		b := newBench(t)
		p := &planned{database: b.source, reads: func(s string) int64 {
			if strings.Contains(s, "sum(") {
				return reads
			}
			return 16 << 10
		}}
		b.checker.checks = p
		a := b.table("sales", "kind text", "sold_on date", "qty integer")
		b.exec(`INSERT INTO shop.sales SELECT k, date '2020-01-01' + n, n * 7919 % 5003 FROM generate_series(0, 2500) n, unnest(ARRAY['north', 'nord']) k`)
		n := int64(1_000_000_000)
		b.source.tables[0].RowCount = &n
		b.check()
		for _, w := range p.within {
			assert.Positive(t, w)
		}
		if name != "partitions of a warehouse" {
			assert.Empty(t, b.repeats(a, "kind"), name)
			assert.NotEmpty(t, b.facts(a)["sold_on"].Last, "its span stands")
			continue
		}
		assert.Contains(t, p.ran[len(p.ran)-1], `WHERE "sold_on" >= '2025-11-01' AND "sold_on" < '2026-11-01'`)
		found := b.repeats(a, "kind")
		require.Len(t, found, 1)
		assert.Equal(t, `Where kind is "nord", qty adds up to the same as where it is "north", in 12 of its last 12 whole months, the only ones read (counted on 20 December 2026 in shop)`, found[0].Said("kind"))
		assert.Empty(t, b.facts(a)["kind"].Values, "what those months hold is no list of the table's values")
	}
}

func TestManyNumbersAreCutShort(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "a, b and c", someOf([]string{"a", "b", "c"}))
	assert.Equal(t, "a, b and 2 more", someOf([]string{"a", "b", "c", "d"}))
}

func TestALineForSumsOverBothSides(t *testing.T) {
	t.Parallel()
	of := func(with *Value) Table {
		r := Repeat{Value: Value{Value: "total"}, With: with, Same: []Agreement{{Column: "qty", Periods: 13, Of: 13}}, Grain: "year", CheckedAt: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), Source: "shop"}
		return Table{}.WithMeasured([]Measured{{Column: "kind", Source: "shop", Repeats: []Repeat{r}}})
	}
	total, pair := of(nil), of(&Value{Value: "sum"})
	for statement, want := range map[string][2]bool{
		"SELECT sum(qty) FROM sales":                                                       {true, true},
		"SELECT report_year, SUM(COALESCE(s.qty, 0)) FROM sales s GROUP BY 1":              {true, true},
		"SELECT sum(cost) FROM sales":                                                      {false, false},
		"SELECT count(qty), max(qty) FROM sales":                                           {false, false},
		"SELECT kind, sum(qty) FROM sales GROUP BY kind":                                   {false, false},
		"SELECT sum(qty) FROM sales WHERE kind = 'total'":                                  {false, false},
		"SELECT sum(qty) FROM sales WHERE kind <> 'total'":                                 {false, false},
		"SELECT sum(qty) FROM sales WHERE kind NOT IN ('total', 'x')":                      {false, false},
		"SELECT sum(qty) FROM sales WHERE kind <> 'north'":                                 {true, true},
		"SELECT sum(qty) FROM sales WHERE kind <> 'sum'":                                   {true, false},
		"SELECT sum(qty) FROM sales WHERE \"kind\" IN ('Total', 'sum')":                    {true, true},
		"SELECT sum(qty) FROM sales WHERE kind = 'total' OR kind = 'north'":                {true, false},
		"SELECT sum(qty) FROM sales WHERE kind IN ('north', 'south')":                      {false, false},
		"SELECT sum(CASE WHEN kind = 'total' THEN qty END) FROM sales WHERE kind LIKE 't'": {false, false},
	} {
		for i, table := range []Table{total, pair} {
			got := table.Lines(statement, Room)
			assert.Equal(t, want[i], len(got) == 1 && strings.HasSuffix(got[0], ". This query adds up both."), "%s: %v", statement, got)
		}
	}
	const mrn = "mrn://asset/table/postgresql/db.shop.sales"
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: "SELECT sum(qty) FROM sales", MRNs: []string{mrn}}
	told, with := total.Told(from.Statement, mrn, from, func(sensitivity.Origin) sensitivity.Held { return sensitivity.Held{Class: sensitivity.Clean} })
	assert.Len(t, told.Lines(from.Statement, Room), 1)
	assert.Len(t, with.Beside, 1, "its values are judged with the result")
	told, _ = total.Told(from.Statement, mrn, from, func(o sensitivity.Origin) sensitivity.Held {
		return sensitivity.Held{Class: map[bool]sensitivity.Class{true: sensitivity.Clean, false: sensitivity.Sensitive}[len(o.Beside) == 0]}
	})
	assert.Empty(t, told.Lines(from.Statement, Room))
}

// Whether a column is compared hangs on what it holds, not on what it is called.
func TestAColumnOfAnyNameIsCompared(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("output", "plant text", "fuel_name text", "note text", "salesperson text", "report_year integer", "qty integer")
	b.exec(`INSERT INTO shop.output SELECT 'plant ' || p, k, md5(p || k || y), 'seller ' || p % 4, y, (y * 7919 % 5003) * 10 + p * 7 + length(k) FROM generate_series(2010, 2022) y, generate_series(1, 60) p, unnest(ARRAY['coal', 'gas', 'hydro']) k`)
	b.exec(`INSERT INTO shop.output SELECT plant, 'all fuels', '', salesperson, report_year, sum(qty) FROM shop.output GROUP BY 1, 4, 5`)
	b.check()
	found := b.repeats(a, "fuel_name")
	require.Len(t, found, 1)
	assert.Contains(t, found[0].Said("fuel_name"), `Where fuel_name is "all fuels", qty adds up to the same as all other values of fuel_name together, in 13 of 13 years`)
	assert.Empty(t, b.facts(a)["fuel_name"].Values, "its values are not listed")
	require.Len(t, b.source.asked, 4, "%q", b.source.asked)
	assert.Equal(t, `SELECT count(DISTINCT "plant"), count(DISTINCT "fuel_name") FROM (SELECT "plant", "fuel_name" FROM shop.output LIMIT 10000) AS first_rows`, b.source.asked[1])
	for _, s := range b.source.asked {
		assert.NoError(t, sqlguard.CheckReadOnly(s))
		assert.NotContains(t, s, "salesperson\", ", "a name of somebody")
	}

	b.now = b.now.Add(31 * 24 * time.Hour)
	b.check()
	assert.Len(t, b.repeats(a, "fuel_name"), 1, "it is compared again the next time")
}

func TestSixtyValuesAreComparedAndNotListed(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("trade", "country text", "report_year integer", "qty integer")
	b.exec(`INSERT INTO shop.trade SELECT 'land ' || p, y, (y * 7919 % 5003) * 10 + p * y % 991 FROM generate_series(2010, 2022) y, generate_series(1, 60) p`)
	b.exec(`INSERT INTO shop.trade SELECT 'world', report_year, sum(qty) FROM shop.trade GROUP BY 2`)
	b.check()
	require.Len(t, b.repeats(a, "country"), 1)
	assert.Empty(t, b.facts(a)["country"].Values)
}

func TestYearsThatEndInTheNext(t *testing.T) {
	t.Parallel()
	for name, written := range map[string]string{"in full": `y || '/' || y + 1`, "short": `y || '-' || right((y + 1)::text, 2)`} {
		b := newBench(t)
		a := b.table("places_open", "school_year text", "kind text", "places integer")
		b.exec(`INSERT INTO shop.places_open SELECT ` + written + `, k, y * 7919 % 5003 FROM generate_series(2000, 2011) y, unnest(ARRAY['new', 'opened']) k`)
		b.check()
		last := map[string]string{"in full": "2011/2012", "short": "2011-12"}[name]
		assert.Equal(t, last, b.facts(a)["school_year"].Last, name)
		found := b.repeats(a, "kind")
		require.Len(t, found, 1, name)
		assert.Equal(t, Agreement{Column: "places", Periods: 12, Of: 12}, found[0].Same[0])
		assert.Equal(t, "year", found[0].Grain)
	}
}

func TestWhichColumnsMayBeCompared(t *testing.T) {
	t.Parallel()
	for c, want := range map[string]bool{
		"fuel_name text": true, "sector varchar(20)": true, "series_id integer": true, "line_of_business text": true, "kind text": true,
		"manager text": false, "sold_by text": false, "customer_name text": false, "driver text": false, "ethnic_group text": false, "employee_id integer": false,
		"share numeric": false, "tags text[]": false, "sold_on date": false, "report_year integer": false, "construction_year integer": false, "note text": false,
	} {
		name, kind, _ := strings.Cut(c, " ")
		assert.Equal(t, want, mayCompare(asset.SchemaColumn{Name: name, Type: kind}), c)
	}
}

func TestWhatIsARate(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"unemployment_rate": true, "average_daily_orders": true, "market_share": true, "unit_price": true, "unitprice": true, "UnitPrice": true, "deaths_per_1000": true, "gdp_per_capita": true, "price_index": true, "index_2015": true, "pct_paid": true, "debt_ratio": true, "population_density": true,
		"generated": false, "corporate_units": false, "iterations": false, "separate_items": false, "operations": false, "shareholders": false, "meantime_calls": false, "persons": false, "periods": false, "performances": false, "coverage": false, "beverages": false, "accurate_counts": false, "indexed_pages": false, "qty": false,
	} {
		assert.Equal(t, want, isRate(name), name)
	}
	for said, want := range map[string]bool{
		"Share of households with a car": true, "The average number of rooms": true, "Exports as a percentage of output": true, "Yield (t/ha)": true, "Turnover in %": true, "Fuel used, in litres per 100 km": true, "Births per 1,000 people": true, "Unit: percent": true, "Consumer price index, 2015 = 100": true, "Percent": true,
		"Tonnes per country and year": false, "Orders per store": false, "Amount of tax at the reduced rate": false, "Revenue in EUR": false, "Units generated by corporate customers": false, "Number of price changes": false, "Sales excluding the share of partners": false, "Quantity shipped": false, "Rows after 10% discount was applied": false, "": false,
	} {
		assert.Equal(t, want, isRate("value", said), said)
	}
}

func TestRatesProveNoRepeat(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	make := func(name string, columns ...string) *asset.Asset {
		a := b.table(name, append([]string{"kind text", "report_year integer"}, columns...)...)
		cells := ""
		for range columns {
			cells += ", y * 7919 % 5003"
		}
		b.exec(`INSERT INTO shop.` + name + ` SELECT k, y` + cells + ` FROM generate_series(2010, 2022) y, unnest(ARRAY['north', 'nord']) k`)
		return a
	}
	rates := make("quotes", "unit_price integer", "vacancy_rate numeric", "average_daily_orders integer", "output_per_worker numeric")
	alike := make("works", "generated integer", "corporate_units integer", "iterations integer", "separate_items integer")
	mixed := make("orders_made", "unit_price numeric", "qty integer")
	said := make("figures", "value numeric")
	b.check()
	assert.Empty(t, b.repeats(rates, "kind"))
	for _, s := range b.source.asked {
		assert.False(t, strings.Contains(s, "shop.quotes") && strings.Contains(s, "sum("), s)
	}
	found := b.repeats(alike, "kind")
	require.Len(t, found, 1)
	assert.Len(t, found[0].Same, 4)
	found = b.repeats(mixed, "kind")
	require.Len(t, found, 1)
	assert.Equal(t, []Agreement{{Column: "qty", Periods: 13, Of: 13}}, found[0].Same)

	assert.Empty(t, b.repeats(said, "kind"), "nothing says what it is")
	for i, comment := range []string{"Number of homes that are let", "Share of homes that are let"} {
		b.exec(`UPDATE assets SET schema = jsonb_set(schema, '{columns}', to_jsonb(regexp_replace(schema->>'columns', '("comment":"[^"]*",)?"column_name":"value"', '"comment":"' || $2::text || '","column_name":"value"'))) WHERE id = $1`, said.ID, comment)
		assert.Len(t, b.repeats(said, "kind"), 1-i, comment)
	}
}
