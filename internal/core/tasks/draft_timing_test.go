package tasks

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestWhenItRunsIsNotInItsInstructions(t *testing.T) {
	const work = "Query the vans table. Return the vans off the road for two weeks."
	for _, c := range []struct {
		prompt, want string
		event        bool
	}{
		{prompt: work + " Do this every 5 minutes instead of on weekday mornings.", want: work},
		{prompt: "Run daily at 07:30 from now on.\n\n" + work, want: work},
		{prompt: work + "\nEvery Monday and Thursday at half past 8 in the morning, please", want: work},
		{prompt: work + " It should run hourly, not daily.", want: work},
		{prompt: work + " Make it the first of every month.", want: work},
		{prompt: work + " I'd rather it ran at noon on Fridays.", want: work + " I'd rather it ran at noon on Fridays."},
		{prompt: work + " Only run this when I ask.", want: work},
		{prompt: work + " Start whenever the stock pipeline finishes.", want: work, event: true},
		{prompt: work + " Whenever the stock pipeline finishes, run this.", want: work, event: true},

		// Each says something of the work too
		{prompt: work + " Count the weekday mornings too.", want: work + " Count the weekday mornings too."},
		{prompt: "Every Monday at 9, list the vans.", want: "Every Monday at 9, list the vans."},
		{prompt: work + " Compare with every Monday since March.", want: work + " Compare with every Monday since March."},
		{prompt: work + " Say which van is off for 2 weeks at 9 depots.", want: work + " Say which van is off for 2 weeks at 9 depots."},
		{prompt: work + " If the stock pipeline failed, say so.", want: work + " If the stock pipeline failed, say so.", event: true},
		{prompt: "Run every day at 8.", want: "Run every day at 8."},
		{prompt: work, want: work},
	} {
		got, taken := withoutTiming(c.prompt, "", c.event)
		if got != c.want || (len(taken) > 0) != (c.want != c.prompt) {
			t.Errorf("%q: %q %q", c.prompt, got, taken)
		}
	}
}

func TestASentenceThatWasThereBeforeStaysInTheInstructions(t *testing.T) {
	const was = "Count the pickups. Only Mondays."
	if got, taken := withoutTiming(was+" Run it every Monday at 8.", was, false); got != was || len(taken) != 1 {
		t.Errorf("%q %q", got, taken)
	}
}

func TestATimeGivenUpIsNotAskedFor(t *testing.T) {
	for said, days := range map[string][]int{
		"do this every 5 minutes instead of on weekday mornings": nil,
		"every hour rather than on mondays, and list them":       nil,
		"on tuesdays, not on mondays":                            {2},
		"run it on fridays instead of mondays":                   {5},
		"no longer at weekends but every wednesday":              {3},
		"every weekday, and not just mondays":                    {1, 2, 3, 4, 5},
		"not every row matters. list them on sundays":            {0},
		"every saturday and sunday":                              {0, 6},
	} {
		if got := weekdays(wantedTimes(said)); !slices.Equal(got, days) {
			t.Errorf("%q: %v, want %v", said, got, days)
		}
	}
}

func TestChangingWhenAnAgentRunsTakesTheWordsOutOfItsInstructions(t *testing.T) {
	a := newActionHarness(t)
	const was = "List the vans off the road for two weeks."
	current := DraftCurrent{Name: "Vans", Prompt: was, Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1-5"}}
	a.model.replies = []func(llm.Turn) *llm.Reply{draftProposal("*/5 * * * *")}
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: was + " Do this every 5 minutes instead of on weekday mornings.", Current: &current})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.model.turns) != 1 || d.Trigger.Cron != "*/5 * * * *" || d.Prompt != was || !slices.ContainsFunc(d.Dropped, func(s string) bool {
		return strings.Contains(s, "every 5 minutes") && strings.Contains(s, "no longer in the instructions")
	}) {
		t.Fatalf("%d calls, %+v", len(a.model.turns), d)
	}
}

func TestAScheduleInUTCSaysWhatItIsOnThePersonsClock(t *testing.T) {
	winter, summer := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), time.Date(2027, 7, 1, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		zone, cron string
		now        time.Time
		says       []string
		want       []string
	}{
		{"Europe/London", "0 8 1 * *", winter, []string{"Runs at 08:00 London time on the 1st of each month.", "Empty bills count as not billed."},
			[]string{"Empty bills count as not billed.", "08:00 UTC is 08:00 in London now and 09:00 once the clocks change on 28 March, as schedules keep to UTC."}},
		{"Europe/Berlin", "30 6 * * 1-5", summer, []string{"The schedule is every weekday at 08:30 in Berlin"},
			[]string{"06:30 UTC is 08:30 in Berlin now and 07:30 once the clocks change on 31 October, as schedules keep to UTC."}},
		{"Asia/Tokyo", "0 23 * * *", winter, []string{"8am local time every day", "Tokyo depots only"},
			[]string{"Tokyo depots only", "23:00 UTC is 08:00 the next day in Tokyo."}},
		{"America/New_York", "0 2 * * *", winter, nil,
			[]string{"02:00 UTC is 21:00 the day before in New York now and 22:00 the day before once the clocks change on 14 March, as schedules keep to UTC."}},
		{"UTC", "0 8 * * *", winter, []string{"Runs daily at 08:00 UTC", "Days are UTC days"}, []string{"Days are UTC days"}},
		{"Europe/London", "*/5 * * * *", winter, []string{"Weeks start on Monday"}, []string{"Weeks start on Monday"}},
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		d := &Draft{Trigger: Trigger{Type: TriggerSchedule, Cron: c.cron}, Assumptions: c.says}
		(&draftCatalogue{loc: loc}).tellZone(d, c.now)
		if !slices.Equal(d.Assumptions, c.want) {
			t.Errorf("%s %s:\n%q\nwant\n%q", c.zone, c.cron, d.Assumptions, c.want)
		}
	}
}
