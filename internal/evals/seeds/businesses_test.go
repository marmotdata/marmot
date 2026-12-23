package seeds

import (
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests work the main figures out a second time, in Go from the plain rows, since a mistake in truth.sql would read as a mistake of every model. They share nothing with the SQL but the data.

// periods are the ones the questions ask about, by plain calendar arithmetic: each from its first day up to but not including the next one's.
type periods struct {
	today, thisMonth, lastMonth, monthBefore, thisQuarter, lastQuarter, quarterBefore, thisWeek, lastWeek, weekBefore time.Time
}

func periodsOn(d time.Time) periods {
	month := func(back int) time.Time {
		return time.Date(d.Year(), d.Month()-time.Month(back), 1, 0, 0, 0, 0, time.UTC)
	}
	intoQuarter := (int(d.Month()) - 1) % 3
	monday := d.AddDate(0, 0, -(int(d.Weekday())+6)%7)
	return periods{d, month(0), month(1), month(2), month(intoQuarter), month(intoQuarter + 3), month(intoQuarter + 6), monday, monday.AddDate(0, 0, -7), monday.AddDate(0, 0, -14)}
}

func within(d, from, to time.Time) bool { return !d.Before(from) && d.Before(to) }

func TestPeriods(t *testing.T) {
	p := periodsOn(day(t, "2027-01-04"))
	assert.Equal(t, []string{"2026-12-01", "2026-11-01", "2026-10-01", "2026-07-01", "2026-12-28", "2026-12-21"},
		[]string{p.lastMonth.Format(time.DateOnly), p.monthBefore.Format(time.DateOnly), p.lastQuarter.Format(time.DateOnly), p.quarterBefore.Format(time.DateOnly), p.lastWeek.Format(time.DateOnly), p.weekBefore.Format(time.DateOnly)})
}

// sums adds up figures by name, with money in hundredths so nothing is lost to rounding.
type sums map[string]int64

func hundredths(f *float64) int64 {
	if f == nil {
		return 0
	}
	return int64(math.Round(*f * 100))
}

// agree checks each sum against the truth: money to the hundredth, or a count when the truth has no decimals.
func agree(t *testing.T, truth *Truth, money, counts sums) {
	t.Helper()
	for name, want := range money {
		got, err := strconv.ParseFloat(truth.Facts[name].Value, 64)
		if assert.NoError(t, err, name) {
			assert.Equal(t, want, hundredths(&got), "%s on %s", name, truth.Day)
		}
	}
	for name, want := range counts {
		assert.Equal(t, strconv.FormatInt(want, 10), truth.Facts[name].Value, "%s on %s", name, truth.Day)
	}
}

func rowsOf[T any](t *testing.T, conn *pgx.Conn, sql string) []T {
	t.Helper()
	rows, err := conn.Query(t.Context(), sql)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	require.NoError(t, err)
	require.NotEmpty(t, out)
	return out
}

func percent(part, whole float64) int64 { return int64(math.Round(10000 * part / whole)) }

var checkedOn = []string{"2026-12-23", "2027-01-01", "2028-02-29"}

func TestTheLaundryAddsUp(t *testing.T) {
	t.Parallel()
	s, err := Open("laundry")
	require.NoError(t, err)
	conn := connect(t)
	for i, on := range checkedOn {
		try(t, conn, func() {
			truth, err := s.Load(t.Context(), conn, options(t, on, i+1))
			require.NoError(t, err)
			p := periodsOn(day(t, on))
			money, counts := sums{}, sums{}

			type pickup struct {
				On             time.Time
				Stage          string
				Weight, Billed *float64
				Express        *bool
				Client, Trade  string
				Depot          string
			}
			var hotelWeight float64
			var hotelWeighed, inMonth, calledOff int
			byDepot := map[string]int64{}
			byClient := map[string]int64{}
			for _, r := range rowsOf[pickup](t, conn, `SELECT collected_on, stage, weight_kg::float8, billed::float8, express, client_name, trade, depot_name FROM pickups JOIN clients USING (client_id) JOIN depots USING (depot_id)`) {
				b, kept := hundredths(r.Billed), r.Stage != "called-off"
				if within(r.On, p.lastMonth, p.thisMonth) {
					inMonth++
					byDepot[r.Depot] += b
					if kept {
						money["last_month_billed"] += b
						if r.Trade == "hotel" {
							money["last_month_billed_hotels"] += b
						}
					} else {
						calledOff++
					}
				}
				if within(r.On, p.monthBefore, p.lastMonth) && kept {
					money["month_before_billed"] += b
				}
				if within(r.On, p.lastQuarter, p.thisQuarter) {
					money["last_quarter_billed"] += b
					money["quarter_change"] += b
					if kept {
						byClient[r.Client] += b
					}
				}
				if within(r.On, p.quarterBefore, p.lastQuarter) {
					money["quarter_before_billed"] += b
					money["quarter_change"] -= b
				}
				if within(r.On, p.lastWeek, p.thisWeek) {
					money["last_week_billed"] += b
					money["week_change"] += b
				}
				if within(r.On, p.weekBefore, p.lastWeek) {
					money["week_before_billed"] += b
					money["week_change"] -= b
				}
				if r.Express == nil || !*r.Express {
					counts["pickups_not_express"]++
				}
				if r.Client == "Abbey Hotel 1" && !r.On.Before(p.monthBefore) {
					counts["abbey_hotel_1_pickups"]++
				}
				if r.Trade == "hotel" && r.Weight != nil {
					hotelWeighed++
					hotelWeight += *r.Weight
				}
				if r.Stage == "washing" {
					counts["pickups_washing"]++
				}
			}
			for name, word := range map[string]string{"quarter_change": "quarter_change_word", "week_change": "week_change_word"} {
				assert.Equal(t, map[bool]string{true: "more", false: "less"}[money[name] > 0], truth.Facts[word].Value, word)
				money[name] = max(money[name], -money[name])
			}
			money["hotel_pickup_weight"] = int64(math.Round(100 * hotelWeight / float64(hotelWeighed)))
			money["last_month_called_off_percent"] = percent(float64(calledOff), float64(inMonth))
			assert.Equal(t, ranking(byDepot, 5), pairs(t, truth, "billed_by_depot_last_month"))
			assert.Equal(t, ranking(byClient, 5), pairs(t, truth, "top_clients_last_quarter"))

			type fault struct {
				At                   time.Time
				Open                 bool
				Bill                 *float64
				Machine, Kind, Depot string
			}
			dryers, byMachine := map[string]int64{}, map[string]int64{}
			for _, r := range rowsOf[fault](t, conn, `SELECT noticed_at, mended_on IS NULL, bill::float8, machine_name, kind, depot_name FROM faults JOIN machines USING (machine_id) JOIN depots USING (depot_id)`) {
				byMachine[r.Machine]++
				if r.Kind == "dryer" {
					money["dryer_repairs"] += hundredths(r.Bill)
					dryers[r.Depot] += hundredths(r.Bill)
				}
				if within(r.At, p.lastWeek, p.thisWeek) {
					counts["faults_last_week"]++
				}
				if within(r.At, p.lastMonth, p.thisMonth) {
					counts["faults_last_month"]++
				}
				if r.Open && r.At.Before(p.today.AddDate(0, 0, -10)) {
					counts["open_faults_over_ten_days"]++
				}
			}
			assert.Equal(t, ranking(dryers, 5), pairs(t, truth, "dryer_repairs_by_depot"))
			var most []int64
			for _, n := range byMachine {
				most = append(most, n)
			}
			slices.Sort(most)
			slices.Reverse(most)
			counts["worst_machine_faults"], counts["third_machine_faults"] = most[0], most[3]
			assert.Equal(t, most[0], byMachine[truth.Facts["worst_machine"].Value])
			assert.Equal(t, most[2], byMachine[truth.Facts["third_machine"].Value])
			assert.Equal(t, most[2], byMachine[truth.Facts["third_machine_tied"].Value])

			type lot struct {
				Pieces int64
				Ruined *bool
				Towel  bool
				Hotel  bool
			}
			var towels, ruined int64
			for _, r := range rowsOf[lot](t, conn, `SELECT pieces, ruined, article = 'towel', trade = 'hotel' FROM pickup_items JOIN pickups USING (pickup_id) JOIN clients USING (client_id)`) {
				bad := r.Ruined != nil && *r.Ruined
				if r.Towel {
					towels += r.Pieces
					if bad {
						ruined += r.Pieces
					}
				}
				if r.Hotel && bad {
					counts["hotel_pieces_ruined"] += r.Pieces
				}
			}
			money["towels_ruined_percent"] = percent(float64(ruined), float64(towels))
			agree(t, truth, money, counts)
		})
	}
}

func TestTheBoatHireAddsUp(t *testing.T) {
	t.Parallel()
	s, err := Open("boathire")
	require.NoError(t, err)
	conn := connect(t)
	for i, on := range checkedOn {
		try(t, conn, func() {
			truth, err := s.Load(t.Context(), conn, options(t, on, i+1))
			require.NoError(t, err)
			p := periodsOn(day(t, on))
			money, counts := sums{}, sums{}

			type hire struct {
				Booked, Start  time.Time
				Party          *float64
				State          string
				Charge         *float64
				Boat, Waterway string
				Base           string
				Left           *time.Time
			}
			var party float64
			var parties, inMonth, cancelled int
			byBase, byBoat, stranded := map[string]int64{}, map[string]int64{}, map[string]int64{}
			for _, r := range rowsOf[hire](t, conn, `SELECT booked_at, start_on, party_size::float8, state, charge::float8, boat_name, waterway, base_name, withdrawn_on FROM hires JOIN boats USING (boat_id) JOIN bases USING (base_id)`) {
				c, kept := hundredths(r.Charge), r.State != "cancelled" && r.State != "no_show"
				if within(r.Start, p.lastMonth, p.thisMonth) {
					inMonth++
					if r.State == "cancelled" {
						cancelled++
					}
					if r.Waterway == "Oxford Canal" {
						counts["oxford_canal_hires"]++
					}
					if kept {
						money["last_month_charged"] += c
						byBase[r.Base] += c
					}
				}
				if within(r.Booked, p.lastMonth, p.thisMonth) {
					money["booked_last_month_charge"] += c
				}
				if within(r.Start, p.monthBefore, p.lastMonth) && kept {
					money["month_before_charged"] += c
				}
				if within(r.Start, p.lastQuarter, p.thisQuarter) && kept {
					money["last_quarter_charged"] += c
					money["quarter_change"] += c
					byBoat[r.Boat] += c
				}
				if within(r.Start, p.quarterBefore, p.lastQuarter) && kept {
					money["quarter_before_charged"] += c
					money["quarter_change"] -= c
				}
				if within(r.Start, p.lastWeek, p.thisWeek) {
					money["last_week_charged"] += c
					money["week_change"] += c
				}
				if within(r.Start, p.weekBefore, p.lastWeek) {
					money["week_before_charged"] += c
					money["week_change"] -= c
				}
				if r.Boat == "Kingfisher 1" && kept && !r.Start.Before(p.monthBefore) && !r.Start.After(p.today) {
					counts["kingfisher_1_hires"]++
				}
				if r.Party != nil {
					parties++
					party += *r.Party
				}
				if r.State == "booked" {
					counts["hires_to_come"]++
					if r.Left != nil && r.Left.Before(p.today) {
						stranded[r.Boat]++
					}
				}
			}
			for name, word := range map[string]string{"quarter_change": "quarter_change_word", "week_change": "week_change_word"} {
				assert.Equal(t, map[bool]string{true: "more", false: "less"}[money[name] > 0], truth.Facts[word].Value, word)
				money[name] = max(money[name], -money[name])
			}
			money["party_size"] = int64(math.Round(100 * party / float64(parties)))
			money["last_month_cancelled_percent"] = percent(float64(cancelled), float64(inMonth))
			counts["withdrawn_boats_booked"] = int64(len(stranded))
			assert.Equal(t, ranking(byBase, 6), pairs(t, truth, "charged_by_base_last_month"))
			assert.Equal(t, ranking(byBoat, 5), pairs(t, truth, "top_boats_last_quarter"))

			type extra struct {
				Kind     string
				Quantity int64
				Each     *float64
				Refunded *bool
			}
			byKind := map[string]int64{}
			for _, r := range rowsOf[extra](t, conn, `SELECT kind, quantity, unit_charge::float8, refunded FROM extras`) {
				if r.Refunded == nil || !*r.Refunded {
					byKind[r.Kind] += r.Quantity * hundredths(r.Each)
					money["extras_charged"] += r.Quantity * hundredths(r.Each)
				}
			}
			assert.Equal(t, ranking(byKind, 5), pairs(t, truth, "extras_by_kind"))

			type repair struct {
				Boat, Fault string
				Reported    time.Time
				Open        bool
				Cost        *float64
			}
			byBoatRepairs := map[string]int64{}
			var engine, engines int64
			for _, r := range rowsOf[repair](t, conn, `SELECT boat_name, fault, reported_on, finished_on IS NULL, cost::float8 FROM repairs JOIN boats USING (boat_id)`) {
				byBoatRepairs[r.Boat]++
				if r.Fault == "engine" && r.Cost != nil {
					engines++
					engine += hundredths(r.Cost)
				}
				if within(r.Reported, p.lastQuarter, p.thisQuarter) {
					money["last_quarter_repair_cost"] += hundredths(r.Cost)
				}
				if r.Open && r.Reported.Before(p.today.AddDate(0, 0, -21)) {
					counts["unfinished_over_three_weeks"]++
				}
			}
			money["engine_repair_cost"] = int64(math.Round(float64(engine) / float64(engines)))
			var most int64
			for _, n := range byBoatRepairs {
				most = max(most, n)
			}
			counts["most_repaired_boat_repairs"] = most
			assert.Equal(t, most, byBoatRepairs[truth.Facts["most_repaired_boat"].Value])
			assert.Equal(t, most, byBoatRepairs[truth.Facts["most_repaired_boat_tied"].Value])
			agree(t, truth, money, counts)
		})
	}
}

// pair is a name and its money in hundredths.
type pair struct {
	name string
	sum  int64
}

// ranking are the n highest sums, highest first.
func ranking(by map[string]int64, n int) []pair {
	var out []pair
	for name, sum := range by {
		out = append(out, pair{name, sum})
	}
	slices.SortFunc(out, func(a, b pair) int { return int(b.sum - a.sum) })
	return out[:min(n, len(out))]
}

// pairs are the rows of a list of the truth that has a name and an amount.
func pairs(t *testing.T, truth *Truth, name string) []pair {
	t.Helper()
	require.NotNil(t, truth.Facts[name].List, name)
	var out []pair
	for _, r := range truth.Facts[name].List.Rows {
		sum, err := strconv.ParseFloat(*r[1], 64)
		require.NoError(t, err)
		out = append(out, pair{*r[0], hundredths(&sum)})
	}
	return out
}

func TestTheLaundryAddsUpOverSeveralConditions(t *testing.T) {
	t.Parallel()
	s, err := Open("laundry")
	require.NoError(t, err)
	conn := connect(t)
	for i, on := range checkedOn {
		try(t, conn, func() {
			truth, err := s.Load(t.Context(), conn, options(t, on, i+1))
			require.NoError(t, err)
			p := periodsOn(day(t, on))
			money, counts := sums{}, sums{}

			type pickup struct {
				On                        time.Time
				Stage                     string
				Weight, Billed            *float64
				Express                   *bool
				Client, Trade, Depot, Van string
			}
			byDepot, byTrade, heavy := map[string]int64{}, map[string]int64{}, map[string]int64{}
			for _, r := range rowsOf[pickup](t, conn, `SELECT collected_on, stage, weight_kg::float8, billed::float8, express, client_name, trade, depot_name, van_name FROM pickups JOIN clients USING (client_id) JOIN depots USING (depot_id) JOIN vans USING (van_id)`) {
				b, kg, kept, express := hundredths(r.Billed), hundredths(r.Weight), r.Stage != "called-off", r.Express != nil && *r.Express
				if within(r.On, p.lastMonth, p.thisMonth) {
					counts["month_pickups_count"]++
					if !express {
						counts["month_not_express"]++
					}
					if kept {
						byTrade[r.Trade] += b
					} else {
						counts["month_called_off"]++
					}
				}
				if within(r.On, p.lastQuarter, p.thisQuarter) {
					switch {
					case !kept:
						counts["quarter_called_off"]++
					case r.Trade == "hotel":
						byDepot[r.Depot] += b
					}
					if express && kept {
						money["express_billed_last_quarter"] += b
						if r.Depot == "Foundry Row 4" {
							money["foundry_express_billed"] += b
						}
					}
					if r.Trade == "restaurant" && r.Stage == "delivered" {
						heavy[r.Client] += kg
					}
				}
				if express && r.Trade == "hotel" {
					money["express_hotel_weight"] += kg
				}
				if express && r.Trade == "restaurant" {
					counts["express_restaurant_pickups"]++
				}
				if r.Van == "Van 1" && r.Trade == "hotel" && r.Stage == "delivered" {
					money["van_1_hotel_weight"] += kg
				}
			}
			assert.Equal(t, ranking(byDepot, 5), pairs(t, truth, "hotels_billed_by_depot_last_quarter"))
			assert.Equal(t, ranking(byTrade, 4), pairs(t, truth, "billed_by_trade_last_month"))
			assert.Equal(t, ranking(heavy, 3), pairs(t, truth, "heaviest_restaurants_last_quarter"))

			type fault struct {
				What, Machine, Kind, Depot string
				Bill                       *float64
			}
			worst := truth.Facts["worst_machine"].Value
			for _, r := range rowsOf[fault](t, conn, `SELECT what, machine_name, kind, depot_name, bill::float8 FROM faults JOIN machines USING (machine_id) JOIN depots USING (depot_id)`) {
				if r.Kind == "press" && r.Depot == "Quay Street 2" {
					money["quay_2_press_repairs"] += hundredths(r.Bill)
				}
				if r.Kind == "washer" && r.What == "heating element" {
					counts["washer_heating_faults"]++
				}
				if r.Machine == worst {
					money["worst_machine_bills"] += hundredths(r.Bill)
					assert.Equal(t, r.Kind, truth.Facts["worst_machine_kind"].Value)
					assert.Equal(t, r.Depot, truth.Facts["worst_machine_depot"].Value)
				}
			}

			type lot struct {
				Article, Trade, Depot string
				Pieces                int64
				Ruined                *bool
			}
			ruined := map[string]int64{}
			for _, r := range rowsOf[lot](t, conn, `SELECT article, trade, depot_name, pieces, ruined FROM pickup_items JOIN pickups USING (pickup_id) JOIN clients USING (client_id) JOIN depots USING (depot_id)`) {
				bad := r.Ruined != nil && *r.Ruined
				if r.Article == "sheet" && r.Trade == "care home" {
					counts["care_home_sheets"] += r.Pieces
				}
				if bad && r.Trade == "restaurant" {
					ruined[r.Article] += 100 * r.Pieces
				}
				if bad && r.Article == "robe" && r.Depot == "Mill Lane 1" {
					counts["mill_lane_robes_ruined"] += r.Pieces
				}
			}
			assert.ElementsMatch(t, ranking(ruined, len(ruined)), pairs(t, truth, "restaurant_ruined_by_article"))
			agree(t, truth, money, counts)
		})
	}
}

func TestTheBoatHireAddsUpOverSeveralConditions(t *testing.T) {
	t.Parallel()
	s, err := Open("boathire")
	require.NoError(t, err)
	conn := connect(t)
	for i, on := range checkedOn {
		try(t, conn, func() {
			truth, err := s.Load(t.Context(), conn, options(t, on, i+1))
			require.NoError(t, err)
			p := periodsOn(day(t, on))
			money, counts := sums{}, sums{}

			type hire struct {
				Start              time.Time
				State, Class, Base string
				Country            *string
				Nights             int64
				Charge             *float64
				Left               *time.Time
			}
			skipton := map[string]int64{}
			for _, r := range rowsOf[hire](t, conn, `SELECT start_on, state, boat_class, base_name, home_country, nights, charge::float8, withdrawn_on FROM hires JOIN boats USING (boat_id) JOIN bases USING (base_id) JOIN hirers USING (hirer_id)`) {
				from := ""
				if r.Country != nil {
					from = *r.Country
				}
				back := r.State == "returned"
				if r.Base == "Skipton" {
					skipton[r.State] += 100
				}
				if within(r.Start, p.lastMonth, p.thisMonth) {
					counts["month_hires_count"]++
					if r.State == "cancelled" {
						counts["last_month_cancelled"]++
					}
				}
				if within(r.Start, p.lastQuarter, p.thisQuarter) {
					switch {
					case r.State == "no_show":
						counts["quarter_no_shows"]++
					case r.State != "cancelled" && from == "Germany":
						money["german_hirers_charged"] += hundredths(r.Charge)
					}
				}
				if back && r.Class == "Comfort" {
					counts["comfort_nights"] += r.Nights
				}
				if back && from == "Netherlands" && r.Base == "Skipton" {
					counts["dutch_skipton_nights"] += r.Nights
				}
				if back && r.Left != nil && !r.Left.After(p.today) {
					money["left_boats_charged"] += hundredths(r.Charge)
				}
			}
			assert.ElementsMatch(t, ranking(skipton, 5), pairs(t, truth, "skipton_hires_by_state"))

			type extra struct {
				Class, Kind string
				Quantity    int64
				Each        *float64
				Refunded    *bool
			}
			for _, r := range rowsOf[extra](t, conn, `SELECT boat_class, kind, quantity, unit_charge::float8, refunded FROM extras JOIN hires USING (hire_id) JOIN boats USING (boat_id)`) {
				if r.Refunded != nil && *r.Refunded {
					continue
				}
				if r.Kind == "pet" {
					counts["pets_booked"] += r.Quantity
				}
				if r.Kind == "wifi" && r.Class == "Premier" {
					money["premier_wifi_charged"] += r.Quantity * hundredths(r.Each)
				}
			}

			type repair struct {
				Boat, Class, Fault string
				Cost               *float64
			}
			plumbing := map[string]int64{}
			for _, r := range rowsOf[repair](t, conn, `SELECT boat_name, boat_class, fault, cost::float8 FROM repairs JOIN boats USING (boat_id)`) {
				if r.Fault == "plumbing" {
					plumbing[r.Boat] += hundredths(r.Cost)
				}
				if r.Fault == "engine" && r.Class == "Premier" {
					money["premier_engine_cost"] += hundredths(r.Cost)
				}
			}
			assert.Equal(t, ranking(plumbing, 3), pairs(t, truth, "costliest_plumbing"))

			countries := map[string]int64{}
			for _, r := range rowsOf[struct{ Country *string }](t, conn, `SELECT home_country FROM hirers`) {
				if r.Country == nil {
					countries[""]++
				} else {
					countries[*r.Country]++
				}
			}
			for _, row := range truth.Facts["hirers_by_country"].List.Rows {
				from := ""
				if row[0] != nil {
					from = *row[0]
				}
				assert.Equal(t, strconv.FormatInt(countries[from], 10), *row[1], from)
			}
			assert.Len(t, truth.Facts["hirers_by_country"].List.Rows, len(countries))
			agree(t, truth, money, counts)
		})
	}
}

func TestPeriodsInOtherLanguages(t *testing.T) {
	s, err := Open("laundry")
	require.NoError(t, err)
	conn := connect(t)
	try(t, conn, func() {
		truth, err := s.Load(t.Context(), conn, options(t, "2027-04-02", 1))
		require.NoError(t, err)
		for name, want := range map[string]string{
			"last_month_name_de": "März 2027", "last_month_name_es": "marzo de 2027", "last_month_name_fr": "mars 2027",
			"month_before_name_fr": "février 2027", "last_quarter_name_de": "ersten Quartal 2027", "last_quarter_name_es": "primer trimestre de 2027",
			"quarter_before_name_fr": "quatrième trimestre 2026",
		} {
			assert.Equal(t, want, truth.Facts[name].Value, name)
		}
	})
}
