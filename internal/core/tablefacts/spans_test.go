package tablefacts

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestTheSpanOfAPeriodComesWithTheCount(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("sales", "report_year integer!", "sold_on date", "loaded_at timestamptz", "cost_yr integer", "note text", "qty integer")
	b.exec(`INSERT INTO shop.sales SELECT 2010 + n % 11, date '2010-01-05' + n, now(), 1800 + n % 100, 'x', n FROM generate_series(0, 3999) n`)
	b.check()
	require.Len(t, b.source.asked, 1, "nothing is asked of its own")
	assert.NotContains(t, b.source.asked[0], `min("cost_yr")`)
	assert.NotContains(t, b.source.asked[0], `min("qty")`)

	got := b.facts(a)
	assert.Equal(t, "runs from 2010 to 2020 (counted on 20 December 2026 in shop)", got["report_year"].Said(maxMeasured))
	assert.Equal(t, "runs from 2010-01-05 to 2020-12-17 (counted on 20 December 2026 in shop)", got["sold_on"].Said(maxMeasured))
	assert.Empty(t, got["loaded_at"].Last, "rows of one day say when it was filled")
	assert.Empty(t, got["cost_yr"].Last)
}

func TestASpanIsOnlyOfAPeriodThatCanBe(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	for _, c := range []struct {
		low, high any
		want      string
	}{
		{int64(2010), int64(2020), "2010 2020"},
		{2020, 2020, "2020 2020"},
		{"2010", "2020", "2010 2020"},
		{2010.0, 2020.0, "2010 2020"},
		{"2010.0", "2020.0", "2010 2020"},
		{int64(201001), int64(202012), "201001 202012"},
		{"2010-01", "2020-12", "2010-01 2020-12"},
		{"2010-Q1", "2020-Q4", "2010-Q1 2020-Q4"},
		{"2010-01-31T00:00:00Z", "2020-12-31T10:00:00Z", "2010-01-31 2020-12-31"},
		{"2010-01-31 00:00:00 +0000 UTC", "2020-12-31 10:00:00", "2010-01-31 2020-12-31"},
		// A moment is told by its day in UTC wherever it was written
		{at("2010-01-01T01:00:00+02:00"), at("2020-12-31T23:30:00-05:00"), "2009-12-31 2021-01-01"},
		{"2010-01-01T01:00:00+02:00", "2020-12-31T23:30:00-05:00", "2009-12-31 2021-01-01"},
		{int64(2026), int64(2027), "2026 2027"},
		// No period, a stand-in for none, plans far ahead, amounts and codes
		{nil, nil, ""},
		{int64(0), int64(2020), ""},
		{int64(1), int64(12), ""},
		{int64(1200), int64(2020), ""},
		{int64(2010), int64(9999), ""},
		{int64(2010), int64(2050), ""},
		{"1900-01-01", "2020-12-31", ""},
		{"1970-01-01T00:00:00Z", "2020-12-31T00:00:00Z", ""},
		{"0001-01-01", "2020-12-31", ""},
		{"2010-01-01", "9999-12-31", ""},
		{"2010-01-01", "2028-01-01", ""},
		{"2010-01", "n/a", ""},
		{"1/1/2010", "2020-12-31", ""},
		{int64(2010), int64(202012), ""},
		{"2010-13", "2020-14", ""},
		{"2026-12-20", "2026-12-20", ""},
	} {
		first, last, ok := spanOf("report_year", c.low, c.high, now)
		assert.Equal(t, c.want, strings.TrimSpace(first+" "+last), "%v to %v", c.low, c.high)
		assert.Equal(t, c.want != "", ok)
	}
}

func TestWhichColumnsNameAPeriod(t *testing.T) {
	t.Parallel()
	for column, want := range map[string]bool{
		"year integer": true, "report_year integer": true, "ReportYear int": true, "fiscal_yr smallint": true, "year numeric(4,0)": true, "year_month text": true, "yyyymm integer": true,
		"order_date date": true, "seen timestamp with time zone": true, "at DateTime64(3)": true, "at Nullable(DateTime)": true, "day Date32": true, "period varchar(7)": true, "fiscal_quarter text": true, "report_year Int32": true, "report_year INT64": true,
		"kwh_yr integer": false, "savings_yr integer": false, "cost_per_year integer": false, "per_yr int": false, "total_year integer": false, "year double precision": false, "year numeric(10,2)": false,
		"years_open integer": false, "qty integer": false, "window daterange": false, "days date[]": false, "took interval": false, "opens time": false, "number_of_year integer": false,
	} {
		name, kind, _ := strings.Cut(column, " ")
		_, ok := periodRank(asset.SchemaColumn{Name: name, Type: kind})
		assert.Equal(t, want, ok, column)
	}
	var names []string
	for _, c := range periodColumns([]asset.SchemaColumn{{Name: "updated_at", Type: "timestamp"}, {Name: "sold_on", Type: "date"}, {Name: "year", Type: "int"}}) {
		names = append(names, c.Name)
	}
	assert.Equal(t, []string{"year", "sold_on", "updated_at"}, names)
}

func TestNoSpanOfAColumnNobodyMayRead(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("sales", "report_year integer")
	b.exec(`INSERT INTO shop.sales SELECT 2010 + n % 11 FROM generate_series(1, 400) n`)
	// A column of birthdays makes any table one about people
	born := b.table("visits", "report_year integer", "birth_date date", "date_of_birth date")
	b.exec(`INSERT INTO shop.visits SELECT 2010 + n % 11, date '1960-01-05' + n, date '1960-01-05' + n FROM generate_series(1, 400) n`)
	patients := b.table("patients", "report_year integer")
	b.exec(`INSERT INTO shop.patients SELECT 2010 + n % 11 FROM generate_series(1, 400) n`)
	members := b.table("members", "joined_on date", "status text")
	b.exec(`INSERT INTO shop.members SELECT date '2010-01-05' + n, 'open' FROM generate_series(1, 400) n`)
	b.check()
	assert.NotContains(t, strings.Join(b.source.asked, "\n"), "birth")
	assert.NotContains(t, strings.Join(b.source.asked, "\n"), "joined_on")
	assert.Empty(t, b.facts(patients))
	assert.Empty(t, b.facts(born))
	assert.Empty(t, b.facts(members)["joined_on"].Last)
	require.Equal(t, "2020", b.facts(a)["report_year"].Last)

	b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'report_year', true)`, a.ID)
	assert.NotContains(t, b.facts(a), "report_year")
}

func TestAnEmptyTableHasNoSpan(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a, none := b.table("sales", "report_year integer"), b.table("returns", "report_year integer", "qty integer")
	b.exec(`INSERT INTO shop.returns SELECT NULL, n FROM generate_series(1, 40) n`)
	b.check()
	assert.Empty(t, b.facts(a))
	assert.Equal(t, "had no value (NULL) in 100% of rows (counted on 20 December 2026 in shop)", b.facts(none)["report_year"].Said(maxMeasured))
}

func TestAPersonsWordClosesASpan(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("sales", "report_year integer")
	b.exec(`INSERT INTO shop.sales SELECT 2010 + n % 11 FROM generate_series(1, 400) n`)
	b.check()
	require.NoError(t, b.reader.TurnOff(context.Background(), a, SeesAll(true), b.facts(a)["report_year"].ID, "ada"))
	assert.Empty(t, b.facts(a))
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.Empty(t, b.facts(a), "nor after the next count")
}

var readOn = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

func ofSales(first, last string) Table {
	return Table{MRN: "mrn://asset/table/postgresql/db.shop.sales"}.WithMeasured([]Measured{{Column: "report_year", Rows: 100, First: first, Last: last, Source: "shop", CheckedAt: readOn}})
}

func TestAPeriodPastTheSpanIsSaidBesideTheResult(t *testing.T) {
	t.Parallel()
	const (
		after  = "No rows after 2020: report_year ran from 2010 to 2020 when Marmot read it on 3 December 2026. Offer to search for tables that reach %."
		before = "No rows before 2010: report_year ran from 2010 to 2020 when Marmot read it on 3 December 2026. Offer to search for tables that go back to %."
		plain  = "report_year ran from 2010 to 2020 when Marmot read it on 3 December 2026."
	)
	for statement, want := range map[string][2]string{
		// Only where nothing came back, since the table may have more rows by now
		"SELECT sum(qty) FROM shop.sales WHERE report_year = 2023":                                      {"", after + "2023"},
		"SELECT sum(qty) FROM shop.sales WHERE 2023 = report_year":                                      {"", after + "2023"},
		"SELECT sum(qty) FROM shop.sales s WHERE s.report_year >= 2022 AND region = 'x'":                {"", after + "2022"},
		"SELECT sum(qty) FROM shop.sales WHERE \"report_year\" IN (2021, 2022)":                         {"", after + "2021"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year < 2005":                                      {"", before + "2004"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year = '2023'":                                    {"", after + "2023"},
		"SELECT sum(qty) FROM shop.sales WHERE CAST(report_year AS int) = 2023":                         {"", after + "2023"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year::int = 2023":                                 {"", after + "2023"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year = extract(year from current_date)":           {"", plain},
		"SELECT sum(qty) FROM shop.sales WHERE report_year = 2020 + 3":                                  {"", plain},
		"SELECT sum(qty) FROM shop.sales WHERE report_year NOT IN (2023)":                               {"", plain},
		"SELECT sum(qty) FILTER (WHERE report_year = 2023) FROM shop.sales":                             {"", after + "2023"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year = 2015":                                      {"", ""},
		"SELECT sum(qty) FROM shop.sales WHERE region = 'x' /* report_year = 2023 */":                   {"", ""},
		"SELECT sum(qty) FROM shop.sales WHERE region = 'report_year = 2023'":                           {"", ""},
		"SELECT sum(qty) FROM shop.sales WHERE my_report_year = 2023":                                   {"", ""},
		"SELECT sum(qty) FROM shop.sales s JOIN shop.goals g ON g.id = s.id WHERE g.report_year = 2023": {"", ""},
		"SELECT report_year, sum(qty) FROM shop.sales GROUP BY 1":                                       {"", ""},
		"SELECT sum(qty) FROM shop.sales WHERE report_year >= 2018":                                     {"", ""},
		"SELECT sum(qty) FROM shop.sales WHERE report_year <> 2023":                                     {"", ""},
		// Part of what was asked for isn't there whatever came back
		"SELECT sum(qty) FROM shop.sales WHERE report_year BETWEEN 2018 AND 2023":          {after + "2023", after + "2023"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year >= 2018 AND report_year < 2024": {after + "2023", after + "2023"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year IN (2019, 2022)":                {after + "2022", after + "2022"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year = 2019 OR report_year = 2022":   {after + "2022", after + "2022"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year BETWEEN 2005 AND 2012":          {before + "2005", before + "2005"},
		// What was still to come isn't missing
		"SELECT sum(qty) FROM shop.sales WHERE report_year BETWEEN 2018 AND 2040": {after + "2026", after + "2026"},
		"SELECT sum(qty) FROM shop.sales WHERE report_year >= 1900":               {"", ""},
	} {
		for i, nothing := range []bool{false, true} {
			var lines []string
			if w := want[i]; w != "" {
				if template, year, ok := strings.Cut(w, "%."); ok {
					w = template + year + "."
				}
				lines = []string{w}
			}
			assert.Equal(t, lines, ofSales("2010", "2020").WithResult(nothing).Lines(statement, Room), "%s with nothing %v", statement, nothing)
		}
	}
}

func TestAPeriodOfDaysPastTheSpan(t *testing.T) {
	t.Parallel()
	const read = ": report_year ran from 2010-01-05 to 2020-12-30 when Marmot read it on 3 December 2026."
	for where, want := range map[string]string{
		"report_year >= DATE '2023-01-01' AND report_year < DATE '2024-01-01'":           "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2023-01-01.",
		"report_year BETWEEN '2023-01-01' AND '2023-12-31'":                              "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2023-01-01.",
		"EXTRACT(YEAR FROM report_year) = 2023":                                          "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2023-01-01.",
		"date_trunc('year', report_year) = '2023-01-01'":                                 "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2023-01-01.",
		"strftime('%Y', report_year) = '2023'":                                           "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2023-01-01.",
		"report_year LIKE '2023-%'":                                                      "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2023-01-01.",
		"report_year::date >= '2023-01-01'":                                              "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2023-01-01.",
		"report_year >= now() - interval '30 days'":                                      read[2:],
		"report_year >= '2023-01-01'::date - 30":                                         read[2:],
		"EXTRACT(MONTH FROM report_year) = 12 AND EXTRACT(YEAR FROM report_year) = 2019": "",
		// The zone of a moment may put it a day off
		"report_year >= '2020-12-31'": "",
		"report_year >= '2021-01-01'": "No rows after 2020-12-30" + read + " Offer to search for tables that reach 2021-01-01.",
	} {
		var lines []string
		if want != "" {
			lines = []string{want}
		}
		assert.Equal(t, lines, ofSales("2010-01-05", "2020-12-30").WithResult(true).Lines("SELECT count(*) FROM shop.sales WHERE "+where, Room), where)
	}
	// A table that is still filled isn't told short of its newest days
	fresh := ofSales("2020-01-01", "2026-12-02").WithResult(false)
	assert.Empty(t, fresh.Lines("SELECT count(*) FROM shop.sales WHERE report_year >= '2026-01-01' AND report_year < '2027-01-01'", Room))
	assert.Empty(t, fresh.Lines("SELECT count(*) FROM shop.sales WHERE report_year = '2026-12-04'", Room), "it has rows of that day by now")
}

func TestTheLineOfASpanIsJudgedWithTheResult(t *testing.T) {
	t.Parallel()
	const statement = "SELECT sum(qty) FROM shop.sales WHERE report_year = 2023"
	table := ofSales("2010", "2020").WithResult(true)
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: statement, MRNs: []string{table.MRN}}
	clean := func(sensitivity.Origin) sensitivity.Held { return sensitivity.Held{Class: sensitivity.Clean} }
	told, with := table.Told(statement, table.MRN, from, clean)
	assert.Len(t, told.Lines(statement, Room), 1)
	assert.Len(t, with.Beside, 1, "it is judged again with the result")

	held := func(o sensitivity.Origin) sensitivity.Held {
		if len(o.Beside) > 0 {
			return sensitivity.Held{Class: sensitivity.Sensitive}
		}
		return clean(o)
	}
	told, with = table.Told(statement, table.MRN, from, held)
	assert.Empty(t, told.Lines(statement, Room))
	assert.Empty(t, with.Beside)
	from.Source = "copy"
	told, _ = table.Told(statement, table.MRN, from, clean)
	assert.Empty(t, told.Lines(statement, Room), "another source may hold other rows")
}

func TestNothingInAResult(t *testing.T) {
	t.Parallel()
	for _, rows := range [][][]any{nil, {{nil}}, {{int64(0), nil}}, {{"0"}, {"0.00"}}, {{""}}} {
		assert.True(t, Nothing(rows), "%v", rows)
	}
	for _, rows := range [][][]any{{{int64(3)}}, {{"paid", nil}}, {{0.5}}, {{false}}} {
		assert.False(t, Nothing(rows), "%v", rows)
	}
}

// planned answers as a source would whose plan says how much a statement reads of a table with a billion rows.
type planned struct {
	*database
	reads  func(statement string) int64
	within []int64
	ran    []string
}

func (p *planned) RunCheck(ctx context.Context, source, statement string, most int64, budget *int64, tables ...dataquery.CheckTable) (*dataquery.QueryResult, error) {
	p.within = append(p.within, tables[0].Within)
	if n := p.reads(statement); tables[0].Within > 0 && (n <= 0 || n > tables[0].Within) {
		return nil, dataquery.ErrCheckTooLarge
	}
	p.ran = append(p.ran, statement)
	return p.database.RunCheck(ctx, source, statement, most, budget, tables...)
}

func TestALargeTableIsAskedForTheEndsOfAnIndexAlone(t *testing.T) {
	t.Parallel()
	const billion = 1_000_000_000
	for name, reads := range map[string]func(string) int64{
		"postgres": func(s string) int64 {
			if strings.Contains(s, `min("sold_on")`) {
				return 16 << 10
			}
			return 80 << 30
		},
		// A warehouse reads the whole column for its ends
		"bigquery":     func(string) int64 { return billion * 8 },
		"no plan says": func(string) int64 { return 0 },
	} {
		b := newBench(t)
		p := &planned{database: b.source, reads: reads}
		b.checker.checks = p
		a := b.table("sales", "report_year integer", "sold_on date", "status text", "qty integer")
		b.exec(`INSERT INTO shop.sales SELECT 2010, date '2010-01-05' + n, 'paid', n FROM generate_series(0, 99) n`)
		n := int64(billion)
		b.source.tables[0].RowCount = &n
		b.check()
		for _, w := range p.within {
			assert.Positive(t, w, name)
		}
		if name != "postgres" {
			assert.Empty(t, p.ran, name)
			assert.Empty(t, b.facts(a), name)
			asked := len(p.within)
			b.now = b.now.Add(24 * time.Hour)
			b.check()
			assert.Len(t, p.within, asked, "it isn't asked again every day")
			continue
		}
		assert.Equal(t, []string{`SELECT min("sold_on"), max("sold_on") FROM shop.sales`}, p.ran)
		assert.Equal(t, "runs from 2010-01-05 to 2010-04-14 (read on 20 December 2026 in shop)", b.facts(a)["sold_on"].Said(maxMeasured))
		assert.Len(t, b.facts(a), 1)
	}
}

func TestTheSpansOfAPageOfTables(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	sales := b.table("sales", "updated_at timestamp", "sold_on date", "report_year integer")
	b.exec(`INSERT INTO shop.sales SELECT date '2010-01-05' + n, date '2010-01-05' + n, 2010 + n % 11 FROM generate_series(1, 400) n`)
	written, none := b.table("goods", "updated_at timestamp"), b.table("depots", "status text")
	b.exec(`INSERT INTO shop.goods SELECT date '2010-01-05' + n FROM generate_series(1, 400) n`)
	b.check()
	ids := []string{sales.ID, written.ID, none.ID, "gone"}
	spans, err := b.reader.Spans(context.Background(), ids)
	require.NoError(t, err)
	assert.Len(t, spans, 1)
	assert.True(t, b.now.Equal(spans[sales.ID].CheckedAt))
	assert.Equal(t, "report_year runs from 2010 to 2020", spans[sales.ID].Said())

	b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'report_year', true)`, sales.ID)
	spans, err = b.reader.Spans(context.Background(), ids)
	require.NoError(t, err)
	assert.Empty(t, spans, "one statement read all of them, so none is told until the next leaves the marked one out")
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	spans, err = b.reader.Spans(context.Background(), ids)
	require.NoError(t, err)
	assert.Equal(t, "sold_on", spans[sales.ID].Column)
	b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, sales.ID)
	spans, err = b.reader.Spans(context.Background(), ids)
	require.NoError(t, err)
	assert.Empty(t, spans)
	spans, err = b.reader.WithoutCounts().Spans(context.Background(), ids)
	require.NoError(t, err)
	assert.Empty(t, spans)
}

func TestDaysInTheLifeOfAThingAreNoPeriod(t *testing.T) {
	t.Parallel()
	for c, want := range map[string]bool{
		"due_date date": false, "valid_from date": false, "effective_date date": false, "applies_from date": false, "applicable_since date": false, "from_date date": false, "period_from date": true, "valid_year integer": false, "planned_on date": false, "start_date date": false, "end_date date": false, "start_year integer": false, "construction_year integer": false, "model_year integer": false, "scheduled_at timestamp": false,
		"started_at timestamp": true, "start_time timestamp": true, "week_start date": true, "period_end date": true, "reporting_period_start date": true, "sold_on date": true, "report_year integer": true,
	} {
		name, kind, _ := strings.Cut(c, " ")
		_, ok := periodRank(asset.SchemaColumn{Name: name, Type: kind})
		assert.Equal(t, want, ok, c)
	}
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for last, want := range map[string]bool{"2026-12-19": true, "2026-12-21": true, "2027-01-20": false} {
		_, _, ok := spanOf("visited_on", "2020-01-01", last, now)
		assert.Equal(t, want, ok, last)
	}
}

func TestEndsOfAColumn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		column, first, last string
		want                grain
		ok                  bool
	}{
		{"school_year", "2019/2020", "2022/2023", bySplit, true},
		{"season", "2009-10", "2019-20", bySplit, true},
		{"fiscal_year", "2009-10", "2011-12", bySplit, true},
		{"month", "2009-10", "2011-12", byMonth, true},
		{"month", "2009-10", "2015-04", byMonth, true},
		{"season", "1999/00", "2010/11", bySplit, true},
		{"range", "2010-2020", "2012-2030", 0, false},
	} {
		from, to, ok := endsOf(c.column, c.first, c.last)
		assert.Equal(t, c.ok, ok, c)
		if ok {
			assert.Equal(t, c.want, from.grain, c)
			assert.Equal(t, c.want, to.grain, c)
		}
	}
	assert.Equal(t, "2022-23", bySplit.writtenAs(time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), "2019-20"))
	assert.Equal(t, "2022/2023", bySplit.writtenAs(time.Date(2022, 7, 1, 0, 0, 0, 0, time.UTC), "2019/2020"))
}
