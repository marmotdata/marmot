package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

func TestTheTwoWholeWeeksBeforeARun(t *testing.T) {
	for now, want := range map[string]string{
		"2026-12-22T07:00:00Z": "Monday 14 December to Sunday 20 December 2026",
		"2026-12-21T00:00:00Z": "Monday 14 December to Sunday 20 December 2026",
		"2026-12-20T23:59:00Z": "Monday 7 December to Sunday 13 December 2026",
		"2027-01-05T07:00:00Z": "Monday 28 December to Sunday 3 January 2027",
	} {
		at, err := time.Parse(time.RFC3339, now)
		if err != nil {
			t.Fatal(err)
		}
		weeks := lastWeeks(at)
		if weeks[0].String() != want || weeks[1].first.AddDate(0, 0, 7) != weeks[0].first {
			t.Errorf("%s: %s and %s", now, weeks[0], weeks[1])
		}
	}
}

func TestTheWeeksOfARunAreThoseOfItsOwnClock(t *testing.T) {
	// Monday 00:30 in Berlin, when it is still Sunday in UTC
	at := time.Date(2026, 12, 20, 23, 30, 0, 0, time.UTC)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	if got := lastWeeks(at.In(berlin))[0].String(); got != "Monday 14 December to Sunday 20 December 2026" {
		t.Error(got)
	}
	if got := lastWeeks(at)[0].String(); got != "Monday 7 December to Sunday 13 December 2026" {
		t.Error(got)
	}
}

func TestAWeekIsShownHoweverItIsWritten(t *testing.T) {
	w := week{time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)}
	over := week{time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)}
	for text, want := range map[string]bool{
		"14 to 20 December": true, "2026-12-14 to 2026-12-20": true, "Dec 14\u201320": true, "Monday 14 December to Sunday 20 December 2026": true,
		"from the 14th of December until the 20th of December": true, "| 14 Dec | 20 Dec |": true, "December 14, 2026 - December 20, 2026": true,
		"14 pickups and 20 in December": false, "15 to 21 December": false, "14 to 21 December": false, "2026-12-14": false, "14 to 20 November": false, "last week": false, "114 to 20 December": false,
	} {
		if w.shownIn(text) != want {
			t.Errorf("%q: %t", text, !want)
		}
	}
	for text, want := range map[string]bool{"30 November to 6 December": true, "Nov 30 to Dec 6": true, "30 to 6 December": false} {
		if over.shownIn(text) != want {
			t.Errorf("%q: %t", text, !want)
		}
	}
}

func TestAQueryThatCountsDaysBackIsToldFromOneOfWholeWeeks(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT sum(billed) AS last_week FROM pickups WHERE collected_on BETWEEN current_date - INTERVAL '8 days' AND current_date - INTERVAL '1 day'": true,
		"SELECT sum(x) FROM t WHERE d >= now() - interval '7 days'":                                                                                    true,
		"SELECT sum(x) FROM t WHERE d > CURRENT_DATE - 7":                                                                                              true,
		"SELECT sum(x) FROM t WHERE d >= DATE_SUB(CURDATE(), INTERVAL 1 WEEK)":                                                                         true,
		"SELECT sum(x) FROM t WHERE d >= today() - 14 GROUP BY week":                                                                                   true,
		"SELECT sum(x) FROM t WHERE d >= date_trunc('week', current_date) - interval '7 days'":                                                         false,
		"SELECT sum(x) FROM t WHERE d >= date_trunc('week', now() - interval '14 days')":                                                               false,
		"SELECT sum(x) FROM t WHERE d >= toMonday(today() - 7)":                                                                                        false,
		"SELECT sum(x) FROM t WHERE d >= DATE_TRUNC(DATE_SUB(CURRENT_DATE(), INTERVAL 7 DAY), WEEK(MONDAY))":                                           false,
		"SELECT sum(x) FROM t WHERE d >= current_date - extract(isodow from current_date)::int - 6":                                                    false,
		"SELECT sum(x) FROM t WHERE d BETWEEN '2026-12-14' AND '2026-12-20'":                                                                           false,
	} {
		if got := countsBack.MatchString(sql) && !weekStart.MatchString(sql); got != want {
			t.Errorf("%s: %t", sql, got)
		}
	}
}

func TestAResultAboutWeeksShowsWhichDaysItCounted(t *testing.T) {
	const whole = "SELECT count(*) AS orders FROM orders WHERE placed BETWEEN '2026-12-14' AND '2026-12-20'"
	const rolling = "SELECT count(*) AS orders FROM orders WHERE placed BETWEEN current_date - 8 AND current_date - 1"
	const dated = "{{n}} orders from 14 to 20 December, beside those from 7 to 13 December."
	for _, c := range []struct {
		name, sql, first, again string
		goal                    string
		refused, warned         bool
	}{
		{"it gives them", whole, dated, "", WholeWeeks, false, false},
		{"it does not, then does", whole, "{{n}} orders last week.", dated, WholeWeeks, true, false},
		{"it never does", whole, "{{n}} orders last week.", "{{n}} orders in the last week.", WholeWeeks, true, true},
		{"other days", whole, "{{n}} orders from 14 to 20 December, beside 7 to 12 December.", dated, WholeWeeks, true, false},
		{"a query that counts back", rolling, dated, dated, WholeWeeks, true, true},
		{"the line was taken out", rolling, "{{n}} orders last week.", "", "Compare last week with the week before.", false, false},
		{"a count that is a day's number", whole, "{{n}} orders from 14 to 20 December, 14 of them late, beside 7 to 13 December.", dated, WholeWeeks, true, false},
	} {
		cfg := testConfig()
		cfg.Goal = "Compare last week's orders with the week before.\n\n" + c.goal
		cfg.Now = time.Date(2026, 12, 22, 7, 0, 0, 0, time.UTC)
		replies := []any{calls(query("q", c.sql)), calls(submitCall("s1", c.first, figure("n", "q1", 1, "orders")))}
		if c.again != "" {
			replies = append(replies, calls(submitCall("s2", c.again, figure("n", "q1", 1, "orders"))))
		}
		rec := &recorder{}
		out := runOn(context.Background(), &llmtest.Scripted{Replies: replies}, &fakeBackend{}, rec, cfg)
		if out.Failure != nil {
			t.Errorf("%s: %v", c.name, out.Failure)
			continue
		}
		refusals := 0
		for _, s := range rec.steps {
			if s.Tool == toolSubmitResult && s.Status == StepRejected {
				refusals++
			}
		}
		if (refusals == 1) != c.refused || refusals > 1 || strings.Contains(out.Result.Summary, "The two whole weeks before this run are Monday 7 December to Sunday 13 December 2026 and Monday 14 December") != c.warned {
			t.Errorf("%s: %d refused, %q", c.name, refusals, out.Result.Summary)
		}
	}
}
