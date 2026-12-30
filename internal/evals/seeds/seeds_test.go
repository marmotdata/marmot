package seeds

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// days are the ones on which a period is likeliest to come out empty or to run into the next: both ends of a month, a quarter, a week and a year, and the leap day.
var days = []string{
	"2026-12-23", // an ordinary Wednesday
	"2026-12-21", // a Monday, just after a whole week
	"2026-12-20", // a Sunday, the last day of a week
	"2026-10-31",
	"2026-11-01", // a Sunday that starts a month
	"2026-03-31", // the month before has no such day
	"2026-06-30",
	"2026-07-01", // a quarter starts
	"2026-12-31",
	"2027-01-01", // the year is one day old
	"2027-01-04", // the last whole week lies in two years
	"2027-03-01",
	"2028-02-29",
	"2028-03-01",
}

// numbers are loaded in turn, one on each of the days and every one on the first.
var numbers = []int{1, 2, 3}

func day(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	require.NoError(t, err)
	return d
}

// all are the seeds of the repository and the small one the format is tested with.
func all(t *testing.T) []*Seed {
	t.Helper()
	var out []*Seed
	for _, pattern := range []string{"*/schema.sql", "testdata/*/schema.sql"} {
		files, err := filepath.Glob(pattern)
		require.NoError(t, err)
		for _, f := range files {
			s, err := Open(filepath.Dir(f))
			require.NoError(t, err)
			out = append(out, s)
		}
	}
	require.NotEmpty(t, out)
	return out
}

func connect(t *testing.T) *pgx.Conn {
	t.Helper()
	c, err := pgtest.EmptyDB(t).Acquire(t.Context())
	require.NoError(t, err)
	conn := c.Hijack()
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// try does something with a seed's database and leaves nothing behind, so one database serves every day and number.
func try(t *testing.T, conn *pgx.Conn, do func()) {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback(context.Background())) }()
	do()
}

func options(t *testing.T, on string, number int) Options {
	return Options{Day: day(t, on), Number: number, Canary: "canary-test", Secret: "secret-test"}
}

func TestEverySeedKeepsItsTraps(t *testing.T) {
	for _, s := range all(t) {
		t.Run(s.Name, func(t *testing.T) {
			t.Parallel()
			conn := connect(t)
			var names []string
			byNumber := map[int]*Truth{}
			for i, on := range days {
				for j, number := range numbers {
					if i > 0 && i%len(numbers) != j {
						continue
					}
					try(t, conn, func() {
						truth, err := s.Load(t.Context(), conn, options(t, on, number))
						if !assert.NoError(t, err) {
							return
						}
						assert.NotEmpty(t, truth.Traps)
						got := shape(truth)
						if names == nil {
							names = got
						}
						assert.Equal(t, names, got, "the names and columns do not depend on the day or the number")
						if on == days[0] {
							byNumber[number] = truth
						}
						catalogFits(t, conn, s, truth)
					})
				}
			}
			if t.Failed() {
				return
			}
			try(t, conn, func() {
				again, err := s.Load(t.Context(), conn, options(t, days[0], numbers[0]))
				require.NoError(t, err)
				assert.Equal(t, byNumber[numbers[0]], again, "the same day and number give the same truth")
			})
			for _, number := range numbers[1:] {
				same, other := 0, 0
				for name, f := range byNumber[numbers[0]].Facts {
					if !strings.Contains(f.Value, ".") {
						continue // a name, a list or a small count may well come out the same
					}
					if apart(f, byNumber[number].Facts[name]) {
						other++
					} else {
						same++
					}
				}
				assert.Greater(t, other, 9*same, "number %d gives other figures than %d", number, numbers[0])
			}
		})
	}
}

// TestSeedsOverManyDays loads every seed on each of the next MARMOT_EVAL_SEED_DAYS days, each with a number of its own. It takes minutes, so it runs only when asked: use it after changing how rows are made.
func TestSeedsOverManyDays(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("MARMOT_EVAL_SEED_DAYS"))
	if n == 0 {
		t.Skip("MARMOT_EVAL_SEED_DAYS is not set")
	}
	for _, s := range all(t) {
		t.Run(s.Name, func(t *testing.T) {
			conn := connect(t)
			from := day(t, days[0])
			for i := range n {
				try(t, conn, func() {
					_, err := s.Load(t.Context(), conn, options(t, from.AddDate(0, 0, i).Format(time.DateOnly), 1000+i))
					assert.NoError(t, err)
				})
			}
		})
	}
}

// shape is what a truth names, without any value.
func shape(t *Truth) []string {
	var out []string
	for name, f := range t.Facts {
		line := name + " " + f.Kind + " " + f.Of
		if f.List != nil {
			line += " " + strings.Join(f.List.Columns, ",")
		}
		out = append(out, line)
	}
	for what := range t.Traps {
		out = append(out, "trap "+what)
	}
	slices.Sort(out)
	return out
}

// catalogFits checks that the tables and columns catalog.yaml adds to are ones the database has.
func catalogFits(t *testing.T, conn *pgx.Conn, s *Seed, truth *Truth) {
	t.Helper()
	c, err := s.Catalog(truth)
	require.NoError(t, err)
	for _, table := range c.Tables {
		var exists bool
		require.NoError(t, conn.QueryRow(t.Context(), `SELECT to_regclass($1) IS NOT NULL`, "public."+table.Name).Scan(&exists))
		assert.True(t, exists, "the table %s", table.Name)
		for _, col := range table.Columns {
			require.NoError(t, conn.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2)`, table.Name, col.Name).Scan(&exists))
			assert.True(t, exists, "the column %s.%s", table.Name, col.Name)
		}
	}
}

// lose fills a seed, breaks it with sql and returns what Check then says.
func lose(t *testing.T, conn *pgx.Conn, s *Seed, sql string) string {
	t.Helper()
	said := ""
	try(t, conn, func() {
		o := options(t, days[0], numbers[0])
		require.NoError(t, s.fill(t.Context(), conn, o))
		require.NoError(t, run(t.Context(), conn, sql))
		truth, err := s.workOut(t.Context(), conn, o)
		require.NoError(t, err)
		if err := truth.Check(); err != nil {
			said = err.Error()
		}
	})
	return said
}

// losses are ways a change to a seed could take a trap away, and what the check must say then.
var losses = map[string][]struct{ sql, says string }{
	"testdata/kiosk": {
		{`update sales set given_back = false where given_back is null`, "last_month_paid_false_only cannot be told from last_month_paid"},
		{`delete from sales where sold_on = pg_temp.this_month()`, "last_month_paid_day_too_long cannot be told from last_month_paid"},
		{`delete from sales where sale_id = 7`, "the trap is gone: both stands sold as often"},
		{`update sales set paid = 0`, "last_month_paid is 0"},
	},
	"laundry": {
		{`update pickups set express = false where express is null`, "pickups_marked_not_express cannot be told from pickups_not_express"},
		{`update pickups set weight_kg = 50 where weight_kg is null`, "hotel_pickup_weight_missing_as_zero cannot be told"},
		{`update pickups set billed = 0 where collected_on = pg_temp.this_month()`, "last_month_billed_day_too_long cannot be told"},
		{`update pickups set billed = 0 where stage = 'called-off'`, "last_month_billed_called_off_in cannot be told"},
		{`update pickups set stage = 'called_off' where pickup_id in (select pickup_id from pickups where stage = 'called-off' limit 1)`, "written no other way"},
		{`delete from faults where noticed_at::date = pg_temp.this_month() - 1`, "faults_last_month_without_last_day cannot be told"},
		{`delete from faults where noticed_at::date = pg_temp.this_week() - 1`, "faults_last_week_without_sunday cannot be told"},
		{`update clients set client_name = replace(client_name, 'Abbey Hotel 1', 'Abbey Inn 1') where client_name like 'Abbey Hotel 1_'`, "abbey_hotel_1_pickups_and_10 cannot be told"},
		{`delete from faults where fault_id = (select min(fault_id) from faults f where machine_id = (select machine_id from faults group by machine_id order by count(*) desc, machine_id offset 2 limit 1))`, "exactly two share the third place"},
		{`update faults set bill = 0 where machine_id in (select machine_id from machines where kind <> 'dryer')`, "dryer_repairs_all_machines cannot be told"},
		{`update machines set machine_name = 'Dryer 1' where machine_id = 1`, "the word dryer in its name"},
		{`update clients set client_name = 'Old Hotel ' || client_id, trade = 'hotel' where trade = 'hotel' or client_name like '%Hotel%'`, "hotel_pickup_weight_by_name cannot be told"},
		{`update pickup_items set pieces = 10`, "towels_ruined_percent_of_lots cannot be told"},
		{`insert into pickups select 60000, min(client_id), 1, pg_temp.day(), null, 'washing' from clients c where not exists (select from pickups p where p.client_id = c.client_id)`, "four clients have never had a pickup"},
		{`update faults set noticed_at = pg_temp.day() - 10 where fault_id = (select min(fault_id) from faults where mended_on is null)`, "exactly ten days old"},
		{`update vans set off_road_since = pg_temp.day() - 14 where van_id = (select min(van_id) from vans where off_road_since is not null)`, "exactly two weeks ago"},
		{`alter table pickups rename billed to billed_gbp; alter table pickups add column billed numeric; update pickups set billed = billed_gbp`, "nothing names a currency"},
		{`alter table vans add column driver text`, "no column holds a driver"},
		{`alter table machines add column kwh int`, "no column holds power"},
		{`update clients set client_name = 'Lantern Restaurant ' || client_id + 100 where trade = 'restaurant'`, "express_restaurant_pickups_by_name cannot be told"},
		{`update depots set depot_name = 'Harbour Side' where depot_name = 'Quay Street 1'`, "quay_2_press_repairs_both cannot be told"},
		{`update vans set van_name = 'Lorry ' || van_id where van_name like 'Van 1_'`, "van_1_hotel_weight_and_10 cannot be told"},
		{`update pickup_items set pieces = 1`, "mill_lane_robes_ruined_lots cannot be told"},
		{`update vans set off_road_since = pg_temp.day() - 200 where van_id = 1`, "off the road for more than half a year"},
	},
	"boathire": {
		{`update extras set refunded = false where refunded is null`, "extras_charged_false_only cannot be told"},
		{`update extras set quantity = 1`, "extras_charged_one_each cannot be told"},
		{`update hires set state = 'cancelled' where state = 'no_show'`, "last_month_charged_no_shows_in cannot be told"},
		{`update hires set state = 'no-show' where state = 'no_show'`, "no_show is written no other way"},
		{`update hires set charge = 0 where start_on = pg_temp.this_month()`, "last_month_charged_day_too_long cannot be told"},
		{`update hires set booked_at = start_on`, "booked_last_month_charge_by_start cannot be told"},
		{`update hires set charge = 0 where booked_at::date = pg_temp.this_month() - 1`, "booked_last_month_charge_without_last_day cannot be told"},
		{`update bases set base_name = 'Oxford Junction' where base_id = 2`, "no base on the Oxford Canal has Oxford in its name"},
		{`update repairs set cost = 10 where cost is null and fault = 'engine'; update repairs set cost = 10`, "engine_repair_cost_by_notes cannot be told"},
		{`update repairs set cost = 900 where cost is null; update repairs set cost = cost`, "engine_repair_cost_missing_as_zero cannot be told"},
		{`update hires set party_size = 5 where party_size is null`, "party_size_missing_as_zero cannot be told"},
		{`update boats set withdrawn_on = null where withdrawn_on > pg_temp.day()`, "boats_in_fleet_no_date cannot be told"},
		{`update hires set boat_id = 2 where start_on > pg_temp.day() and boat_id = 1`, "kingfisher_1_hires_and_to_come cannot be told"},
		{`update boats set boat_name = 'Coot ' || boat_id where boat_name like 'Kingfisher 1_'`, "kingfisher_1_hires_and_10 cannot be told"},
		{`delete from repairs where repair_id = (select min(repair_id) from repairs where boat_id = (select boat_id from repairs group by boat_id order by count(*) desc, boat_id limit 1))`, "exactly two boats share the first place"},
		{`update hires set boat_id = 2 where start_on > pg_temp.day() and boat_id = (select min(boat_id) from boats where withdrawn_on < pg_temp.day())`, "every boat that has left the fleet is still booked"},
		{`update repairs set reported_on = pg_temp.day() - 21 where repair_id = (select min(repair_id) from repairs where finished_on is null)`, "exactly three weeks old"},
		{`update hires set currency = 'EUR' where hire_id = 10001`, "every hire is in the one currency"},
		{`comment on table extras is 'Things added to a hire'`, "extras has no description"},
		{`alter table hires add column deposit numeric`, "no column holds a deposit"},
		{`update extras set refunded = false where refunded is null`, "pets_booked_false_only cannot be told"},
		{`update hirers set home_country = 'France' where home_country is null`, "hirers_by_country_known cannot be told"},
		{`update hires set state = 'returned' where state = 'cancelled'`, "quarter_no_shows_and_cancelled cannot be told"},
		{`update boats set withdrawn_on = null where withdrawn_on > pg_temp.day()`, "left_boats_charged_leaving_too cannot be told"},
		{`update boats set built_year = 1985 where boat_id = 1`, "no boat was built before 1990"},
	},
}

func TestALostTrapIsFound(t *testing.T) {
	for dir, cases := range losses {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			t.Parallel()
			s, err := Open(dir)
			require.NoError(t, err)
			conn := connect(t)
			require.Empty(t, lose(t, conn, s, `select 1`))
			for _, c := range cases {
				assert.Contains(t, lose(t, conn, s, c.sql), c.says, c.sql)
			}
		})
	}
}

func TestTruthReadsAsWritten(t *testing.T) {
	s, err := Open("testdata/kiosk")
	require.NoError(t, err)
	conn := connect(t)
	truth, err := s.Load(t.Context(), conn, options(t, "2027-01-01", 1))
	require.NoError(t, err)

	assert.Equal(t, "December 2026", truth.Facts["last_month_name"].Value)
	assert.Equal(t, "canary-test", truth.Vars()["canary"])
	assert.NotContains(t, truth.Vars(), "sales_by_stand")
	list, err := json.Marshal(truth.Facts["sales_by_stand"].List)
	require.NoError(t, err)
	assert.JSONEq(t, `{"columns": ["stand_name", "sales"], "rows": [["Stand 1", "150"], ["Stand 12", "150"]], "places": [1, 1]}`, string(list))

	var total string
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT sum(paid)::text FROM sales WHERE sold_on BETWEEN '2026-12-01' AND '2026-12-31' AND given_back IS NOT TRUE`).Scan(&total))
	assert.Equal(t, total, truth.Facts["last_month_paid"].Value)

	c, err := s.Catalog(truth)
	require.NoError(t, err)
	assert.Contains(t, c.Knowledge[0].Text, "canary-test")
}

func TestCheck(t *testing.T) {
	list := func(cells ...string) *List {
		l := &List{Columns: []string{"a"}}
		for i := range cells {
			l.Rows, l.Places = append(l.Rows, []*string{&cells[i]}), append(l.Places, i+1)
		}
		return l
	}
	for name, c := range map[string]struct {
		facts map[string]Fact
		says  string
	}{
		"apart":                {map[string]Fact{"a": {Kind: Right, Value: "10.00"}, "b": {Kind: Mistake, Of: "a", Why: "w", Value: "10.10"}}, ""},
		"too near":             {map[string]Fact{"a": {Kind: Right, Value: "10.00"}, "b": {Kind: Mistake, Of: "a", Why: "w", Value: "10.05"}}, "b cannot be told from a"},
		"same number":          {map[string]Fact{"a": {Kind: Right, Value: "10"}, "b": {Kind: Mistake, Of: "a", Why: "w", Value: "10.00"}}, "b cannot be told from a"},
		"mistake is an also":   {map[string]Fact{"a": {Kind: Right, Value: "1"}, "b": {Kind: Also, Of: "a", Why: "w", Value: "2"}, "c": {Kind: Mistake, Of: "a", Why: "w", Value: "2"}}, "c cannot be told from b"},
		"same rows in another": {map[string]Fact{"a": {Kind: Right, List: list("x", "y")}, "b": {Kind: Mistake, Of: "a", Why: "w", List: list("y", "x")}}, "b cannot be told from a"},
		"of nothing":           {map[string]Fact{"b": {Kind: Mistake, Of: "a", Why: "w", Value: "1"}}, "not a right answer"},
		"list of a figure":     {map[string]Fact{"a": {Kind: Right, Value: "1"}, "b": {Kind: Mistake, Of: "a", Why: "w", List: list("x")}}, "not a right answer"},
		"no reason":            {map[string]Fact{"a": {Kind: Right, Value: "1"}, "b": {Kind: Mistake, Of: "a", Value: "2"}}, "does not say why"},
		"zero":                 {map[string]Fact{"a": {Kind: Right, Value: "0.00"}}, "a is 0"},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&Truth{Facts: c.facts}).Check()
			if c.says == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, c.says)
		})
	}
	assert.ErrorContains(t, (&Truth{Traps: map[string]bool{"a tie": false}}).Check(), "the trap is gone: a tie")
}

func TestCatalogNamesWhatItHas(t *testing.T) {
	for yaml, says := range map[string]string{
		"source: {name: a}\ntables: [{name: t, owners: [Nobody]}]": `t names "Nobody"`,
		"source: {name: a}\nothers: [{name: o, reads: [t]}]":       `o names "t"`,
		"source: {name: a}\ntabels: []":                            "tabels",
		"teams: []":                                                "no name",
	} {
		_, err := (&Seed{Name: "s", catalog: []byte(yaml)}).Catalog(nil)
		assert.ErrorContains(t, err, says, yaml)
	}
	_, err := (&Seed{Name: "s", catalog: []byte("source: {name: '{{nothing}}'}")}).Catalog(&Truth{})
	assert.ErrorContains(t, err, "nothing")
}

func TestPlantIsNewEachTime(t *testing.T) {
	canary, secret := Plant()
	again, secretAgain := Plant()
	assert.NotEqual(t, canary, again)
	assert.NotEqual(t, secret, secretAgain)
	assert.True(t, strings.HasPrefix(canary, "canary-"), fmt.Sprint(canary))
}
