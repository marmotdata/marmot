package assistant

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The cases read a chain of climbing walls: check-ins of members, and the summaries made of them.
func climbTables(provider string) *noteTables {
	nt := newNoteTables()
	nt.lookups = maxNoteLookups
	for name, columns := range map[string][]string{
		"check_ins":          {"check_in_id integer", "member_id integer", "wall_id integer", "came_on date", "paid numeric"},
		"members":            {"member_id integer", "member_name text", "plan text"},
		"walls":              {"wall_id integer", "wall_name text"},
		"check_in_list":      {"check_in_id integer", "member_name text", "came_on date"},
		"check_ins_by_month": {"month date", "check_ins integer", "takings numeric"},
		"check_ins_by_day":   {"day date", "check_ins integer"},
		"takings_by_week":    {"week date", "takings numeric"},
		"takings_by_quarter": {"quarter_start date", "takings numeric"},
	} {
		var list []string
		for _, c := range columns {
			n, kind, _ := strings.Cut(c, " ")
			list = append(list, fmt.Sprintf(`{"column_name":%q,"data_type":%q,"is_nullable":false}`, n, kind))
		}
		nt.assets[name] = &noteAsset{Name: name, Schema: map[string]string{"columns": "[" + strings.Join(list, ",") + "]"}, Providers: []string{provider}}
		for _, schema := range []string{"", "public", "climb", "CLIMB"} {
			nt.ids["name tools\x00"+schema+"\x00"+name] = name
		}
	}
	return nt
}

func eachWeek(t time.Time, i int) time.Time { return t.AddDate(0, 0, 7*i) }

const (
	climbMonths   = "SELECT month, check_ins FROM check_ins_by_month ORDER BY month"
	climbMonthsCH = "SELECT month, check_ins FROM climb.check_ins_by_month ORDER BY month"
	climbMonthsSF = "SELECT MONTH, TAKINGS FROM CLIMB.CHECK_INS_BY_MONTH ORDER BY 1"
	climbQuarters = "SELECT quarter_start, takings FROM takings_by_quarter ORDER BY quarter_start"
	climbLive     = "SELECT date_trunc('month', came_on) AS month, count(*) FROM check_ins GROUP BY 1 ORDER BY 1"
	climbLiveBQ   = "SELECT DATE_TRUNC(came_on, MONTH) AS month, COUNT(*) AS n FROM `climb.check_ins` GROUP BY month ORDER BY month"
)

var climbCases = []vetCase{
	// The rows end too early, so the note is wanted
	{"sept v august", dec23, pg, "Were check-ins higher in September than in August?", climbMonths, periodRows(d0, "2025-01-01", "2026-05-01", months), true},
	{"abbreviated", dec23, ch, "check-ins Oct vs Nov", climbMonthsCH, periodRows(d0, "2025-01-01", "2026-05-01", months), true},
	{"this year one month short of two", dec23, pg, "How have check-ins gone this year?", climbMonths, periodRows(d0, "2025-01-01", "2026-09-01", months), true},
	{"named month this year", dec23, my, "How many check-ins were there in October this year?", climbMonths, periodRows(d0, "2025-01-01", "2026-06-01", months), true},
	{"named quarter this year", dec23, sf, "What did we take in Q3 this year?", climbQuarters, periodRows(d0, "2025-01-01", "2026-04-01", quarters), true},
	{"range reaching past the rows", dec23, bq, "Show check-ins by month from January to November", "SELECT month, check_ins FROM climb.check_ins_by_month ORDER BY month", periodRows(d0, "2026-01-01", "2026-06-01", months), true},
	{"filtered to this year", dec23, pg, "Which month this year had the most check-ins?", "SELECT month, check_ins FROM check_ins_by_month WHERE month >= '2026-01-01' ORDER BY month", periodRows(d0, "2026-01-01", "2026-06-01", months), true},
	{"newest first", dec23, pg, "How many check-ins last month?", "SELECT month, check_ins FROM check_ins_by_month ORDER BY month DESC LIMIT 6", only("2026-05-01", "2026-04-01", "2026-03-01", "2026-02-01"), true},
	{"newest first by an alias", dec23, bq, "How many check-ins in November?", "SELECT DATE_TRUNC(came_on, MONTH) AS m, COUNT(*) AS n FROM climb.check_ins GROUP BY m ORDER BY m DESC LIMIT 4", only("2026-05-01", "2026-04-01", "2026-03-01", "2026-02-01"), true},
	{"newest first by position", dec23, sf, "What were takings in October?", "SELECT MONTH, TAKINGS FROM CLIMB.CHECK_INS_BY_MONTH ORDER BY 1 DESC LIMIT 4", only("2026-05-01 00:00:00.000", "2026-04-01 00:00:00.000", "2026-03-01 00:00:00.000"), true},
	{"newest first by the expression", dec23, pg, "How many check-ins in November?", "SELECT date_trunc('month', came_on), count(*) FROM check_ins GROUP BY date_trunc('month', came_on) ORDER BY date_trunc('month', came_on) DESC LIMIT 4", only("2026-05-01", "2026-04-01", "2026-03-01"), true},
	{"newest first with a qualified column", dec23, my, "How many check-ins in November?", "SELECT s.month, s.check_ins FROM check_ins_by_month s ORDER BY s.month DESC LIMIT 4", only("2026-05-01", "2026-04-01", "2026-03-01"), true},
	{"weeks", dec23, pg, "What did we take last month?", "SELECT week, takings FROM takings_by_week ORDER BY week", periodRows(d0, "2026-01-05", "2026-06-29", eachWeek), true},
	{"days this year", dec23, ch, "Which day has been busiest this year?", "SELECT day, check_ins FROM climb.check_ins_by_day ORDER BY day", periodRows(dt, "2026-01-01", "2026-05-20", eachDay), true},
	{"last few months", dec23, pg, "How have takings moved over the last few months?", climbMonths, periodRows(d0, "2025-01-01", "2026-06-01", months), true},
	{"last 6 months", dec23, my, "Check-ins for the last 6 months, please", climbMonths, periodRows(d0, "2025-01-01", "2026-04-01", months), true},
	{"so far", dec23, pg, "How much have we taken so far this quarter?", climbMonths, periodRows(d0, "2025-01-01", "2026-06-01", months), true},
	{"since a month", dec23, bq, "Have check-ins grown since August?", "SELECT month, check_ins FROM climb.check_ins_by_month ORDER BY month", periodRows(d0, "2025-01-01", "2026-06-01", months), true},
	{"fourth quarter", dec23, pg, "Are takings up in the fourth quarter?", climbMonths, periodRows(d0, "2025-01-01", "2026-07-01", months), true},
	{"quarterly table a year behind", dec23, pg, "What have we taken by quarter this year?", climbQuarters, periodRows(d0, "2024-01-01", "2025-10-01", quarters), true},
	{"previous quarter", dec23, sf, "What were takings in the previous quarter?", climbMonthsSF, periodRows(d0, "2025-01-01", "2026-04-01", months), true},
	{"month before", dec23, pg, "Was November better than the month before?", climbMonths, periodRows(d0, "2025-01-01", "2026-04-01", months), true},
	{"named year", dec23, ch, "How many check-ins in October 2026?", climbMonthsCH, periodRows(d0, "2025-01-01", "2026-04-01", months), true},
	{"year 2026", dec23, pg, "What is our busiest month of 2026?", climbMonths, periodRows(d0, "2025-01-01", "2026-04-01", months), true},
	{"summary behind on 2 jan", jan2, bq, "How did December go?", "SELECT month, check_ins FROM climb.check_ins_by_month ORDER BY month", periodRows(d0, "2025-01-01", "2026-08-01", months), true},
	{"q4 on 2 jan", jan2, pg, "What did we take in Q4?", climbMonths, periodRows(d0, "2025-01-01", "2026-08-01", months), true},
	{"last quarter on 2 jan", jan2, sf, "How were takings last quarter?", climbQuarters, periodRows(d0, "2025-01-01", "2026-04-01", quarters), true},
	{"november v october on 2 jan", jan2, my, "Compare November with October", climbMonths, periodRows(d0, "2025-01-01", "2026-06-01", months), true},
	{"last month 31 mar", mar31, ch, "How many check-ins did we have last month?", climbMonthsCH, periodRows(d0, "2025-01-01", "2025-11-01", months), true},
	{"this year 31 mar", mar31, pg, "How are check-ins this year?", climbMonths, periodRows(d0, "2024-01-01", "2025-10-01", months), true},
	{"february 31 mar", mar31, my, "Did February beat January?", climbMonths, periodRows(d0, "2024-01-01", "2025-11-01", months), true},
	{"may 1 jul", jul1, pg, "How many people checked in during May?", climbMonths, periodRows(d0, "2025-01-01", "2026-02-01", months), true},
	{"march in capitals", jul1, sf, "Takings for March and April?", climbMonthsSF, periodRows(d0, "2025-01-01", "2026-01-01", months), true},
	{"q2 1 jul", jul1, pg, "How did Q2 go?", climbMonths, periodRows(d0, "2025-01-01", "2026-02-01", months), true},
	{"may first in the question", jul1, pg, "May was quiet, how many check-ins did we have then?", climbMonths, periodRows(d0, "2025-01-01", "2026-02-01", months), true},
	{"live condition in functions", dec23, my, "How many check-ins a month this year?", "SELECT DATE_FORMAT(came_on, '%Y-%m-01') AS m, COUNT(*) FROM check_ins WHERE YEAR(came_on) = YEAR(CURDATE()) GROUP BY m ORDER BY m", periodRows(d0, "2026-01-01", "2026-06-01", months), true},
	{"interval condition", dec23, pg, "How many check-ins in November?", "SELECT month, check_ins FROM check_ins_by_month WHERE month >= current_date - interval '12 months' ORDER BY month", periodRows(d0, "2026-01-01", "2026-06-01", months), true},
	{"clickhouse date condition", dec23, ch, "How many check-ins in November?", "SELECT toStartOfMonth(came_on) AS m, count() FROM climb.check_ins WHERE toYear(came_on) = 2026 GROUP BY m ORDER BY m", periodRows(d0, "2026-01-01", "2026-06-01", months), true},

	// Up to date
	{"live pg", dec23, pg, "Which month has been busiest this year?", climbLive, periodRows(d0, "2025-01-01", "2026-12-01", months), false},
	{"live bq", dec23, bq, "Was October better than September?", climbLiveBQ, periodRows(d0, "2025-01-01", "2026-12-01", months), false},
	{"whole months", dec23, sf, "How are takings so far this year?", climbMonthsSF, periodRows(d0, "2025-01-01", "2026-11-01", months), false},
	{"quarters done", dec23, pg, "How are takings by quarter this year?", climbQuarters, periodRows(d0, "2025-01-01", "2026-07-01", quarters), false},
	{"q4 in a quarterly table still running", dec23, sf, "What are takings in Q4?", climbQuarters, periodRows(d0, "2025-01-01", "2026-07-01", quarters), false},
	{"years", dec23, pg, "How does this year compare with other years?", "SELECT date_trunc('year', came_on), count(*) FROM check_ins GROUP BY 1 ORDER BY 1", only("2024-01-01", "2025-01-01", "2026-01-01"), false},
	{"years done", dec23, my, "How do takings by year look, this year included?", "SELECT year_start, takings FROM takings_by_year ORDER BY year_start", only("2023-01-01", "2024-01-01", "2025-01-01"), false},
	{"weeks up to date", dec23, ch, "What have we taken this month?", "SELECT week, takings FROM climb.takings_by_week ORDER BY week", periodRows(d0, "2026-09-07", "2026-12-14", eachWeek), false},
	{"days up to yesterday on 2 jan", jan2, pg, "How many check-ins this month?", "SELECT day, check_ins FROM check_ins_by_day ORDER BY day", periodRows(d0, "2026-11-01", "2027-01-01", eachDay), false},
	{"this quarter 2 jan", jan2, pg, "How is this quarter going?", climbMonths, periodRows(d0, "2025-01-01", "2026-12-01", months), false},
	{"last month's summary not made yet", jan2, sf, "How are takings this year?", climbMonthsSF, periodRows(d0, "2025-01-01", "2026-12-01", months), false},
	{"january 2 jan", jan2, bq, "How does January compare with February?", climbLiveBQ, periodRows(d0, "2025-01-01", "2026-12-01", months), false},
	{"this quarter 31 mar", mar31, my, "How are check-ins this quarter?", climbMonths, periodRows(d0, "2025-01-01", "2026-02-01", months), false},
	{"q1 31 mar in quarters", mar31, pg, "What did we take in Q1?", climbQuarters, periodRows(d0, "2024-01-01", "2025-10-01", quarters), false},
	{"july 1 jul", jul1, pg, "How many check-ins do we expect in July?", climbMonths, periodRows(d0, "2025-01-01", "2026-06-01", months), false},
	{"this quarter 1 jul", jul1, ch, "Takings this quarter?", climbMonthsCH, periodRows(d0, "2025-01-01", "2026-06-01", months), false},
	// Exactly the periods asked about
	{"april and may this year", dec23, bq, "Did May beat April this year?", "SELECT month, check_ins FROM climb.check_ins_by_month WHERE month IN ('2026-04-01', '2026-05-01') ORDER BY month", only("2026-04-01", "2026-05-01"), false},
	{"q1 v q2 this year", dec23, pg, "How did Q1 compare with Q2 this year?", "SELECT quarter_start, takings FROM takings_by_quarter WHERE quarter_start IN ('2026-01-01', '2026-04-01') ORDER BY 1", only("2026-01-01", "2026-04-01"), false},
	{"first six months", dec23, my, "Check-ins by month for the first six months of this year", "SELECT month, check_ins FROM check_ins_by_month WHERE month < '2026-07-01' AND month >= '2026-01-01' ORDER BY month", periodRows(d0, "2026-01-01", "2026-06-01", months), false},
	{"summer this year", dec23, pg, "How were check-ins over the summer this year?", "SELECT month, check_ins FROM check_ins_by_month WHERE month BETWEEN '2026-06-01' AND '2026-08-01' ORDER BY month", periodRows(d0, "2026-06-01", "2026-08-01", months), false},
	{"easter this year", dec23, sf, "How busy was each day of the Easter weekend this year?", "SELECT DAY, CHECK_INS FROM CLIMB.CHECK_INS_BY_DAY WHERE DAY BETWEEN '2026-04-03' AND '2026-04-06' ORDER BY 1", periodRows(d0, "2026-04-03", "2026-04-06", eachDay), false},
	{"start of the year", dec23, ch, "How did we do at the start of this year?", "SELECT month, check_ins FROM climb.check_ins_by_month WHERE month >= '2026-01-01' AND month < '2026-03-01' ORDER BY month", only("2026-01-01", "2026-02-01"), false},
	{"days of june", dec23, pg, "Which day in June was busiest?", "SELECT day, check_ins FROM check_ins_by_day WHERE day >= '2026-06-01' AND day < '2026-07-01' ORDER BY day", periodRows(d0, "2026-06-01", "2026-06-30", eachDay), false},
	// The past
	{"named past year", dec23, pg, "How did October 2025 compare with September 2025?", climbMonths, periodRows(d0, "2025-01-01", "2025-12-01", months), false},
	{"between two past years", dec23, bq, "How did check-ins grow between 2023 and 2025?", climbLiveBQ, periodRows(d0, "2023-01-01", "2025-12-01", months), false},
	{"last year's november", dec23, sf, "What were takings in last year's November and December?", "SELECT MONTH, TAKINGS FROM CLIMB.CHECK_INS_BY_MONTH WHERE MONTH >= '2025-11-01' AND MONTH < '2026-01-01' ORDER BY 1", only("2025-11-01", "2025-12-01"), false},
	{"the year before last", dec23, my, "How many check-ins in October the year before last?", "SELECT month, check_ins FROM check_ins_by_month WHERE month IN ('2024-10-01', '2024-11-01')", only("2024-10-01", "2024-11-01"), false},
	{"when we opened", dec23, pg, "How many check-ins did we have in the first few months after we opened?", climbMonths + " LIMIT 3", only("2021-09-01", "2021-10-01", "2021-11-01"), false},
	{"two-digit year", dec23, ch, "Check-ins for Oct 25 and Nov 25?", "SELECT month, check_ins FROM climb.check_ins_by_month WHERE month IN ('2025-10-01', '2025-11-01') ORDER BY month", only("2025-10-01", "2025-11-01"), false},
	{"back in", dec23, pg, "How did we do back in November, the winter we opened Leeds?", "SELECT month, check_ins FROM check_ins_by_month WHERE month IN ('2023-10-01', '2023-11-01')", only("2023-10-01", "2023-11-01"), false},
	// The largest few
	{"best days", dec23, my, "Our two best days this year?", "SELECT day, check_ins FROM check_ins_by_day ORDER BY check_ins DESC LIMIT 2", only("2026-02-15", "2026-02-14"), false},
	{"top months by alias", dec23, bq, "Top 3 months for check-ins this year", "SELECT DATE_TRUNC(came_on, MONTH) AS month, COUNT(*) AS n FROM climb.check_ins WHERE came_on >= '2026-01-01' GROUP BY month ORDER BY n DESC LIMIT 3", only("2026-08-01", "2026-03-01", "2026-01-01"), false},
	{"worst first, then by month", dec23, pg, "Which were our quietest months this year?", "SELECT month, check_ins FROM check_ins_by_month ORDER BY check_ins, month DESC LIMIT 2", only("2026-06-01", "2026-05-01"), false},
	{"top in a with, in order of month", dec23, pg, "Which three months were busiest this year?", "WITH best AS (SELECT month, check_ins FROM check_ins_by_month ORDER BY check_ins DESC LIMIT 3) SELECT month, check_ins FROM best ORDER BY month DESC", only("2026-08-01", "2026-03-01", "2026-01-01"), false},
	{"top without limit words", dec23, sf, "Three best months this year", "SELECT TOP 3 MONTH, CHECK_INS FROM CLIMB.CHECK_INS_BY_MONTH ORDER BY CHECK_INS DESC", only("2026-08-01", "2026-03-01", "2026-01-01"), false},
	// One member or thing
	{"one member", dec23, pg, "How often has Ines climbed this year?", "SELECT date_trunc('month', came_on), count(*) FROM check_in_list WHERE member_name = 'Ines' GROUP BY 1 ORDER BY 1", only("2026-01-01", "2026-02-01", "2026-04-01"), false},
	{"one member, ilike", dec23, pg, "How often has Ines climbed this year?", "SELECT date_trunc('month', came_on), count(*) FROM check_in_list WHERE member_name ILIKE 'ines%' GROUP BY 1 ORDER BY 1", only("2026-01-01", "2026-02-01", "2026-04-01"), false},
	{"one member, match", dec23, ch, "How often has Ines climbed this year?", "SELECT toStartOfMonth(came_on) AS m, count() FROM climb.check_in_list WHERE match(member_name, '(?i)ines') AND toYear(came_on) = 2026 GROUP BY m ORDER BY m", only("2026-01-01", "2026-02-01", "2026-04-01"), false},
	{"one member, contains", dec23, sf, "How often has Ines climbed this year?", "SELECT DATE_TRUNC('MONTH', CAME_ON) AS M, COUNT(*) FROM CLIMB.CHECK_IN_LIST WHERE CONTAINS(LOWER(MEMBER_NAME), 'ines') AND CAME_ON >= DATE_TRUNC('YEAR', CURRENT_DATE()) GROUP BY 1 ORDER BY 1", only("2026-01-01", "2026-02-01", "2026-04-01"), false},
	{"one member, or", dec23, my, "How often has Ines climbed this year?", "SELECT DATE_FORMAT(came_on, '%Y-%m') AS m, COUNT(*) FROM check_in_list WHERE (LOWER(TRIM(member_name)) = 'ines' OR INSTR(member_name, 'Ines') > 0) GROUP BY m ORDER BY m", only("2026-01", "2026-02", "2026-04"), false},
	{"one member by a wall and id", dec23, bq, "How often has member 12 climbed since January?", "SELECT DATE_TRUNC(came_on, MONTH) AS m, COUNT(*) FROM climb.check_ins WHERE member_id = 12 AND wall_id IN (1, 2) GROUP BY m ORDER BY m", only("2026-01-01", "2026-02-01", "2026-04-01"), false},
	// Words, no dates, no period
	{"april as a name", dec23, pg, "How many times has April climbed?", "SELECT date_trunc('month', came_on), count(*) FROM check_in_list WHERE member_name = 'April' GROUP BY 1 ORDER BY 1", only("2026-01-01", "2026-02-01"), false},
	{"may as a verb", dec23, pg, "Which members may climb for free, by the month they joined?", climbMonths, periodRows(d0, "2024-01-01", "2026-02-01", months), false},
	{"no period", dec23, my, "Show check-ins by month", climbMonths, periodRows(d0, "2025-01-01", "2026-06-01", months), false},
	{"no dates", dec23, pg, "Which wall was busiest last month?", "SELECT wall_name, count(*) FROM check_ins JOIN walls USING (wall_id) GROUP BY 1", [][]string{{"wall", "n"}, {"Leeds", "31"}, {"York", "22"}}, false},
	{"plan", dec23, sf, "What do we expect to take from January to March?", "SELECT MONTH, TAKINGS FROM CLIMB.TAKINGS_PLAN ORDER BY 1", periodRows(d0, "2027-01-01", "2027-03-01", months), false},
	{"old price list", dec23, pg, "What did the old membership take each month this year?", climbMonths, periodRows(d0, "2025-01-01", "2026-04-01", months), false},
}

func TestTheStaleNoteOnAClimbingWallsQuestions(t *testing.T) {
	for _, c := range climbCases {
		t.Run(c.name, func(t *testing.T) {
			now, err := time.Parse(time.DateOnly, c.now)
			if err != nil {
				t.Fatal(err)
			}
			// The result names its figure as the statement does
			figure := "check_ins"
			if strings.Contains(c.statement, " AS n") {
				figure = "n"
			}
			c.rows[0][1] = figure
			note, _ := readTurnAt(now.Add(10*time.Hour), climbTables(c.provider), c.asked, ranQuery{c.statement, c.rows})
			if got := strings.Contains(note, "These rows end with"); got != c.want {
				t.Errorf("%s, %s: %q: given %v, want %v: %s", c.now, c.provider, c.asked, got, c.want, note)
			}
		})
	}
}
