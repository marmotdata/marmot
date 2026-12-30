package tasks

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// firings lists when a schedule runs from one time on, in UTC.
func firings(t *testing.T, cron, zone, from string, n int) []string {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04", from)
	require.NoError(t, err)
	var out []string
	for range n {
		at, err = (Trigger{Type: TriggerSchedule, Cron: cron, TimeZone: zone}).next(at)
		require.NoError(t, err)
		require.False(t, at.IsZero())
		out = append(out, at.Format("2006-01-02 15:04"))
	}
	return out
}

func TestAScheduleKeepsToTheClockOfItsPlace(t *testing.T) {
	for name, c := range map[string]struct {
		cron, zone, from string
		want             []string
	}{
		"UTC as before":                         {"0 9 * * *", "", "2027-03-13 10:00", []string{"2027-03-14 09:00", "2027-03-15 09:00"}},
		"9 stays 9 in Toronto in spring":        {"0 9 * * *", "America/Toronto", "2027-03-13 10:00", []string{"2027-03-13 14:00", "2027-03-14 13:00", "2027-03-15 13:00"}},
		"and in autumn":                         {"0 9 * * *", "America/Toronto", "2027-11-06 10:00", []string{"2027-11-06 13:00", "2027-11-07 14:00"}},
		"and in Seattle":                        {"0 18 * * *", "America/Los_Angeles", "2027-03-13 10:00", []string{"2027-03-14 02:00", "2027-03-15 01:00"}},
		"and in London":                         {"0 9 * * 0", "Europe/London", "2027-03-20 10:00", []string{"2027-03-21 09:00", "2027-03-28 08:00"}},
		"a time the clocks skip is made up for": {"30 2 * * *", "America/Toronto", "2027-03-13 08:00", []string{"2027-03-14 07:30", "2027-03-15 06:30"}},
		"a time that comes twice runs once":     {"30 1 * * *", "America/Toronto", "2027-11-06 12:00", []string{"2027-11-07 05:30", "2027-11-08 06:30"}},
		"every hour is every hour that passes":  {"0 * * * *", "America/Toronto", "2027-11-07 04:30", []string{"2027-11-07 05:00", "2027-11-07 06:00", "2027-11-07 07:00"}},
		"and none is missed in spring":          {"0 * * * *", "Europe/London", "2027-03-28 00:30", []string{"2027-03-28 01:00", "2027-03-28 02:00"}},
		"hours of a half hour zone":             {"0 5-7 * * *", "Asia/Kolkata", "2027-01-04 12:00", []string{"2027-01-04 23:30", "2027-01-05 00:30", "2027-01-05 01:30", "2027-01-05 23:30"}},
		"two times either side of midnight UTC": {"0 12,18 * * *", "America/Los_Angeles", "2027-01-04 12:00", []string{"2027-01-04 20:00", "2027-01-05 02:00", "2027-01-05 20:00"}},
		"the first of the month where it is":    {"0 8 1 * *", "Pacific/Auckland", "2027-01-04 12:00", []string{"2027-01-31 19:00", "2027-02-28 19:00"}},
		"asked in the hour that comes twice":    {"30 1 * * *", "America/Toronto", "2027-11-07 05:40", []string{"2027-11-08 06:30"}},
		"asked before what the change put off":  {"30 2 * * *", "America/Toronto", "2027-03-14 07:10", []string{"2027-03-14 07:30"}},
	} {
		assert.Equal(t, c.want, firings(t, c.cron, c.zone, c.from, len(c.want)), name)
	}
}

func TestATimeZoneIsHeldToOneThatExists(t *testing.T) {
	for in, want := range map[string]string{"": "", "UTC": "UTC", "Etc/UTC": "UTC", "Europe/London\n": "Europe/London", "Asia/Calcutta": "Asia/Kolkata"} {
		tr, err := validateTrigger(Trigger{Type: TriggerSchedule, Cron: "0 9 * * *", TimeZone: in})
		require.NoError(t, err, in)
		assert.Equal(t, want, tr.TimeZone, in)
	}
	for _, in := range []string{"Local", "Toronto", "../etc/passwd", "Europe/Atlantis"} {
		_, err := validateTrigger(Trigger{Type: TriggerSchedule, Cron: "0 9 * * *", TimeZone: in})
		var ve *ValidationError
		require.ErrorAs(t, err, &ve, in)
		assert.Equal(t, "trigger.time_zone", ve.Field)
	}
}

func TestAnAgentRunsOnTheClockItWasSavedWith(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.clock = time.Date(2027, 3, 13, 15, 0, 0, 0, time.UTC)
	in := Input{Name: "Late parcels", Prompt: "List the parcels that are late.", Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * *", TimeZone: "America/Toronto"}}
	task, err := a.svc.Create(ctx, a.alice, in)
	require.NoError(t, err)
	assert.Equal(t, in.Trigger, task.Trigger)
	assert.Equal(t, time.Date(2027, 3, 14, 13, 0, 0, 0, time.UTC), *task.NextRunAt, "9:00 on the first day of summer time")

	n, err := a.svc.store.enqueueDue(ctx, *task.NextRunAt)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	task, err = a.svc.Get(ctx, task.ID)
	require.NoError(t, err)
	assert.Equal(t, time.Date(2027, 3, 15, 13, 0, 0, 0, time.UTC), *task.NextRunAt)

	// One from before schedules had a time zone stays in UTC
	in.Name, in.Trigger.TimeZone = "In UTC", ""
	task, err = a.svc.Create(ctx, a.alice, in)
	require.NoError(t, err)
	assert.Equal(t, time.Date(2027, 3, 14, 9, 0, 0, 0, time.UTC), *task.NextRunAt)
}

func TestARunIsToldTheTimeOnTheClockOfItsAgent(t *testing.T) {
	a := newActionHarness(t)
	// Early on the 24th in Kolkata, still the 23rd in UTC and Toronto
	a.clock = time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	for zone, want := range map[string]string{
		"":                "Current time: 2026-12-23T20:00:00Z (UTC).",
		"UTC":             "Current time: 2026-12-23T20:00:00Z (UTC).",
		"Asia/Kolkata":    "Current time: 2026-12-24T01:30:00+05:30 (Asia/Kolkata).",
		"America/Toronto": "Current time: 2026-12-23T15:00:00-05:00 (America/Toronto).",
		"Etc/GMT-8":       "Current time: 2026-12-24T04:00:00+08:00 (UTC+8).",
	} {
		a.model.turns, a.model.replies = nil, nil
		task, err := a.svc.Create(t.Context(), a.alice, Input{Name: "On " + zone, Prompt: "List the parcels that are late today.", Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * *", TimeZone: zone}})
		require.NoError(t, err, zone)
		_, err = a.svc.RunNow(t.Context(), a.alice, task.ID)
		require.NoError(t, err, zone)
		a.runOne(t)
		require.NotEmpty(t, a.model.turns, zone)
		assert.Contains(t, a.model.turns[0].Text, want, zone)
	}
}
