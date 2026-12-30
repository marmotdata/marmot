package tasks

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Every expectation here comes from the published dates of the 2027 clock changes or from what the sentence means, never from what the code gives.

// clockOf is a place's clock in 2027: its offsets from UTC in minutes, and the instants at which summer time starts and ends there.
type clockOf struct {
	zone             string
	standard, summer int
	starts, ends     time.Time
}

func utcAt(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2027, month, day, hour, minute, 0, 0, time.UTC)
}

// The United States and Canada change at 2:00 on 14 March and on 7 November, the United Kingdom at 1:00 UTC on 28 March and on 31 October, India never.
var clocks2027 = []clockOf{
	{"America/Los_Angeles", -480, -420, utcAt(3, 14, 10, 0), utcAt(11, 7, 9, 0)},
	{"America/Toronto", -300, -240, utcAt(3, 14, 7, 0), utcAt(11, 7, 6, 0)},
	{"Europe/London", 0, 60, utcAt(3, 28, 1, 0), utcAt(10, 31, 1, 0)},
	{"Asia/Kolkata", 330, 330, time.Time{}, time.Time{}},
}

func (c clockOf) shows(at time.Time) time.Time {
	offset := c.standard
	if !c.starts.IsZero() && !at.Before(c.starts) && at.Before(c.ends) {
		offset = c.summer
	}
	return at.Add(time.Duration(offset) * time.Minute)
}

func fieldHas(field string, value int) bool {
	for _, part := range strings.Split(field, ",") {
		span, step, stepped := strings.Cut(part, "/")
		every := 1
		if stepped {
			every, _ = strconv.Atoi(step)
		}
		lo, hi := 0, 99
		if span != "*" {
			from, to, ranged := strings.Cut(span, "-")
			lo, _ = strconv.Atoi(from)
			if hi = lo; ranged {
				hi, _ = strconv.Atoi(to)
			}
		}
		if value >= lo && value <= hi && (value-lo)%every == 0 {
			return true
		}
	}
	return false
}

func cronSays(expr string, wall time.Time) bool {
	f := strings.Fields(expr)
	return fieldHas(f[0], wall.Minute()) && fieldHas(f[1], wall.Hour()) && fieldHas(f[2], wall.Day()) && fieldHas(f[3], int(wall.Month())) && fieldHas(f[4], int(wall.Weekday()))
}

// rightRuns are the runs of a schedule after from and up to to. shows says what the clock on the wall shows at an instant.
func rightRuns(expr string, shows func(time.Time) time.Time, from, to time.Time) []string {
	seen, runs := map[time.Time]bool{}, map[time.Time]bool{}
	everyHour := strings.Fields(expr)[1] == "*"
	start := from.Add(-4 * time.Hour)
	last := shows(start.Add(-time.Minute))
	for at := start; !at.After(to.Add(4 * time.Hour)); at = at.Add(time.Minute) {
		wall := shows(at)
		if everyHour {
			if cronSays(expr, wall) {
				runs[at] = true
			}
			last = wall
			continue
		}
		// What the clock jumped over runs as long after the jump as it was meant to
		for skipped := last.Add(time.Minute); skipped.Before(wall); skipped = skipped.Add(time.Minute) {
			if cronSays(expr, skipped) {
				runs[at.Add(skipped.Sub(last.Add(time.Minute)))] = true
			}
			seen[skipped] = true
		}
		if !seen[wall] && cronSays(expr, wall) {
			runs[at] = true
		}
		seen[wall] = true
		last = wall
	}
	var out []string
	for at := range runs {
		if at.After(from) && !at.After(to) {
			out = append(out, at.Format("01-02 15:04"))
		}
	}
	slices.Sort(out)
	return out
}

var changeoverCrons = []string{
	"0 9 * * *",
	"0 2 * * *", "30 2 * * *", // skipped in America in spring
	"0 1 * * *", "30 1 * * *", // twice in autumn, skipped in London in spring
	"0 * * * *", "0 0-5 * * *", "0 5-21 * * *", "*/30 * * * *", "*/30 0-5 * * *",
	"0 9,18 * * *", "30 1,2 * * *",
	"0 9 * * 0", "30 1 * * 0", "30 2 * * 0",
	"0 8 1 * *", "0 0 1 * *",
}

func TestValidateChangeoverNightsByNext(t *testing.T) {
	// A few counts by hand, so that the reckoning above is itself held to something: Toronto on 14 March and 7 November
	toronto := clocks2027[1]
	assert.Equal(t, []string{"03-14 07:30"}, rightRuns("30 2 * * *", toronto.shows, utcAt(3, 14, 5, 0), utcAt(3, 15, 4, 0)))
	assert.Equal(t, []string{"11-07 05:30"}, rightRuns("30 1 * * *", toronto.shows, utcAt(11, 7, 4, 0), utcAt(11, 8, 5, 0)))
	assert.Len(t, rightRuns("0 * * * *", toronto.shows, utcAt(3, 14, 4, 59), utcAt(3, 15, 3, 59)), 23)
	assert.Len(t, rightRuns("0 * * * *", toronto.shows, utcAt(11, 7, 3, 59), utcAt(11, 8, 4, 59)), 25)

	for _, c := range clocks2027 {
		for _, span := range [][2]time.Time{{utcAt(3, 11, 0, 0), utcAt(4, 2, 12, 0)}, {utcAt(10, 29, 0, 0), utcAt(11, 10, 0, 0)}} {
			for _, expr := range changeoverCrons {
				var got []string
				at := span[0]
				for {
					next, err := Trigger{Type: TriggerSchedule, Cron: expr, TimeZone: c.zone}.next(at)
					require.NoError(t, err)
					require.True(t, next.After(at), "%s %s stands still at %s", c.zone, expr, at)
					if at = next; at.After(span[1]) {
						break
					}
					got = append(got, at.Format("01-02 15:04"))
				}
				assert.Equal(t, rightRuns(expr, c.shows, span[0], span[1]), got, "%s %s", c.zone, expr)
				// Asked at any minute of the nights it gives the same answer
				for _, change := range []time.Time{c.starts, c.ends} {
					if change.IsZero() || change.Before(span[0]) || change.After(span[1]) {
						continue
					}
					for ask := change.Add(-150 * time.Minute); ask.Before(change.Add(150 * time.Minute)); ask = ask.Add(5 * time.Minute) {
						next, err := Trigger{Type: TriggerSchedule, Cron: expr, TimeZone: c.zone}.next(ask)
						require.NoError(t, err)
						if want := rightRuns(expr, c.shows, ask, ask.Add(36*time.Hour)); len(want) > 0 {
							assert.Equal(t, want[0], next.Format("01-02 15:04"), "%s %s asked at %s", c.zone, expr, ask)
						}
					}
				}
			}
		}
	}
}

// Places that change at midnight, by half an hour or by two hours.
func TestValidateOddClockChanges(t *testing.T) {
	for _, zone := range []string{"America/Santiago", "America/Havana", "Africa/Cairo", "Asia/Beirut", "Australia/Lord_Howe", "Antarctica/Troll", "Africa/Casablanca", "Australia/Adelaide", "Pacific/Auckland"} {
		loc, err := time.LoadLocation(zone)
		require.NoError(t, err)
		shows := func(at time.Time) time.Time {
			_, offset := at.In(loc).Zone()
			return at.Add(time.Duration(offset) * time.Second)
		}
		for at := utcAt(1, 1, 0, 0); at.Before(utcAt(12, 31, 0, 0)); {
			_, change := at.In(loc).ZoneBounds()
			if change.IsZero() || change.After(utcAt(12, 30, 0, 0)) {
				break
			}
			change = change.UTC()
			from, to := change.Add(-30*time.Hour), change.Add(30*time.Hour)
			for _, expr := range []string{"0 0 * * *", "30 0 * * *", "0 2 * * *", "15 2 * * *", "30 1 * * *", "30 23 * * *", "0 * * * *", "*/30 * * * *", "0 * * * 0", "0 * * * 5", "0 0-5 * * *", "0 9 * * *", "0 9 * * 0", "0 9 * * 5"} {
				var got []string
				for at := from; ; {
					next, err := Trigger{Type: TriggerSchedule, Cron: expr, TimeZone: zone}.next(at)
					require.NoError(t, err)
					require.True(t, next.After(at), "%s %s", zone, expr)
					if at = next; at.After(to) {
						break
					}
					got = append(got, at.Format("01-02 15:04"))
				}
				assert.Equal(t, rightRuns(expr, shows, from, to), got, "%s %s around %s", zone, expr, change)
			}
			at = change
		}
	}
}

func (a *actionHarness) slotsOf(t *testing.T, taskID string) []string {
	t.Helper()
	rows, err := a.svc.store.db.Query(t.Context(), `SELECT scheduled_for FROM task_runs WHERE task_id = $1 ORDER BY scheduled_for`, taskID)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var at time.Time
		require.NoError(t, rows.Scan(&at))
		out = append(out, at.UTC().Format("01-02 15:04"))
	}
	return out
}

func (a *actionHarness) tick(t *testing.T, to time.Time, step time.Duration) {
	t.Helper()
	for a.clock.Before(to) {
		a.clock = a.clock.Add(step)
		_, err := a.svc.store.enqueueDue(t.Context(), a.clock)
		require.NoError(t, err)
	}
}

func (a *actionHarness) scheduled(t *testing.T, name, cron, zone string) *Task {
	t.Helper()
	task, err := a.svc.Create(t.Context(), a.alice, Input{Name: name, Prompt: "List the parcels that are late.", Trigger: Trigger{Type: TriggerSchedule, Cron: cron, TimeZone: zone}})
	require.NoError(t, err, name)
	return task
}

func TestValidateChangeoverNightsByTheScheduler(t *testing.T) {
	for _, span := range [][2]time.Time{{utcAt(3, 13, 0, 0), utcAt(4, 2, 0, 0)}, {utcAt(10, 30, 0, 0), utcAt(11, 9, 0, 0)}} {
		t.Run(span[0].Format("January"), func(t *testing.T) {
			a := newActionHarness(t)
			a.clock = span[0]
			ids := map[string]string{}
			for _, c := range clocks2027 {
				for _, expr := range changeoverCrons {
					ids[c.zone+expr] = a.scheduled(t, c.zone+" "+expr, expr, c.zone).ID
				}
			}
			a.tick(t, span[1], 10*time.Minute)
			for _, c := range clocks2027 {
				for _, expr := range changeoverCrons {
					assert.Equal(t, rightRuns(expr, c.shows, span[0], span[1]), a.slotsOf(t, ids[c.zone+expr]), "%s %s", c.zone, expr)
				}
			}
		})
	}
}

func TestValidateAServerDownOverTheChange(t *testing.T) {
	a := newActionHarness(t)
	for i, c := range []struct {
		zone, cron           string
		create, down, up, to time.Time
		want                 []string
	}{
		// 2:30 is skipped, the server is down from 1:00 to 12:00: one run for it, and the next night as ever
		{"America/Toronto", "30 2 * * *", utcAt(3, 13, 12, 0), utcAt(3, 14, 6, 0), utcAt(3, 14, 16, 0), utcAt(3, 15, 12, 0), []string{"03-14 07:30", "03-15 06:30"}},
		// Back between the change and the time made up for, so nothing was missed
		{"America/Toronto", "30 2 * * *", utcAt(3, 13, 12, 0), utcAt(3, 14, 6, 0), utcAt(3, 14, 7, 10), utcAt(3, 15, 12, 0), []string{"03-14 07:30", "03-15 06:30"}},
		// 1:30 comes twice, and the server is back in the second hour
		{"America/Los_Angeles", "30 1 * * *", utcAt(11, 6, 12, 0), utcAt(11, 7, 8, 0), utcAt(11, 7, 9, 10), utcAt(11, 8, 12, 0), []string{"11-07 08:30", "11-08 09:30"}},
		{"Europe/London", "30 1 * * *", utcAt(3, 27, 12, 0), utcAt(3, 28, 0, 30), utcAt(3, 28, 9, 0), utcAt(3, 29, 12, 0), []string{"03-28 01:30", "03-29 00:30"}},
		// Hourly: one run for all that was missed, then each hour
		{"Europe/London", "0 * * * *", utcAt(10, 30, 22, 30), utcAt(10, 30, 23, 30), utcAt(10, 31, 3, 30), utcAt(10, 31, 5, 30), []string{"10-30 23:00", "10-31 00:00", "10-31 04:00", "10-31 05:00"}},
		{"Asia/Kolkata", "30 2 * * *", utcAt(3, 13, 12, 0), utcAt(3, 13, 20, 0), utcAt(3, 14, 6, 0), utcAt(3, 15, 6, 0), []string{"03-13 21:00", "03-14 21:00"}},
	} {
		a.clock = c.create
		task := a.scheduled(t, fmt.Sprint("Down ", i), c.cron, c.zone)
		a.tick(t, c.down, 10*time.Minute)
		a.clock = c.up.Add(-10 * time.Minute)
		a.tick(t, c.to, 10*time.Minute)
		assert.Equal(t, c.want, a.slotsOf(t, task.ID), "%s %s", c.zone, c.cron)
		_, err := a.svc.Pause(t.Context(), a.alice, task.ID)
		require.NoError(t, err)
	}
}

func TestValidatePausingAndResumingThatNight(t *testing.T) {
	for i, c := range []struct {
		zone, cron                string
		create, pause, resume, to time.Time
		want                      []string
	}{
		{"America/Toronto", "30 2 * * *", utcAt(3, 13, 12, 0), utcAt(3, 14, 6, 50), utcAt(3, 14, 7, 10), utcAt(3, 15, 12, 0), []string{"03-14 07:30", "03-15 06:30"}},
		{"America/Toronto", "30 2 * * *", utcAt(3, 13, 12, 0), utcAt(3, 14, 6, 50), utcAt(3, 14, 7, 40), utcAt(3, 15, 12, 0), []string{"03-15 06:30"}},
		// It ran at the first 1:30, so resuming before the second does not run it again
		{"America/Toronto", "30 1 * * *", utcAt(11, 6, 12, 0), utcAt(11, 7, 5, 50), utcAt(11, 7, 6, 10), utcAt(11, 8, 12, 0), []string{"11-07 05:30", "11-08 06:30"}},
		{"America/Los_Angeles", "0 * * * *", utcAt(11, 7, 7, 30), utcAt(11, 7, 8, 30), utcAt(11, 7, 9, 30), utcAt(11, 7, 12, 0), []string{"11-07 08:00", "11-07 10:00", "11-07 11:00", "11-07 12:00"}},
		{"Europe/London", "0 1 * * *", utcAt(3, 27, 12, 0), utcAt(3, 28, 0, 20), utcAt(3, 28, 0, 50), utcAt(3, 29, 12, 0), []string{"03-28 01:00", "03-29 00:00"}},
	} {
		a := newActionHarness(t)
		a.clock = c.create
		task := a.scheduled(t, fmt.Sprint("Paused ", i), c.cron, c.zone)
		a.tick(t, c.pause, 10*time.Minute)
		_, err := a.svc.Pause(t.Context(), a.alice, task.ID)
		require.NoError(t, err)
		a.tick(t, c.resume, 10*time.Minute)
		_, err = a.svc.Resume(t.Context(), a.alice, task.ID)
		require.NoError(t, err)
		a.tick(t, c.to, 10*time.Minute)
		assert.Equal(t, c.want, a.slotsOf(t, task.ID), "%d %s %s", i, c.zone, c.cron)
	}
}

func TestValidateWhoseClock(t *testing.T) {
	const la = "America/Los_Angeles"
	for _, c := range []struct{ says, mine, want string }{
		// A place that the data is about
		{"at 9am list the Toronto parcels", la, la},
		{"every day at 9am, Toronto parcels first", la, la},
		{"every day at 9am, Toronto and Montreal parcels", la, la},
		{"every day at 9am, north and south depots", la, la},
		{"every day at 9am central and western depots", la, la},
		{"count the vans in London at 9am", la, la},
		{"every day at 9am list orders placed before 5pm London time", la, la},
		{"every day at 9am give the average Boston time per delivery", la, la},
		{"every day at 9am email the London office", la, la},
		{"at 9am mountain bikes sold yesterday", la, la},
		{"every day at 9am flag loads that went up by 10 MT", la, la},
		// Written lazily
		{"9am toronto time every day late parcels", la, "America/Toronto"},
		{"every day 9am toronto", la, "America/Toronto"},
		{"run at 9 new york time", la, "America/New_York"},
		{"every day 9am et", la, "America/New_York"},
		{"every day at 9 est", la, "America/New_York"},
		{"every day at 17:00 cet list the parcels", la, "Europe/Berlin"},
		{"every day at 9:00 pst", "Europe/London", la},
		{"every day at noon jst", la, "Asia/Tokyo"},
		{"every day 9 ET", la, "America/New_York"},
		{"hourly from 8 to 5 ET", la, "America/New_York"},
		{"every weekday 0900 toronto time", la, "America/Toronto"},
		// A short name straight after "at 9am", the commonest way of all to write it
		{"every day at 9am ET list the parcels", la, "America/New_York"},
		{"every day at 9am ET", la, "America/New_York"},
		{"every weekday at 9am EST list the parcels", la, "America/New_York"},
		{"every day at 9am PT list the parcels", "America/Toronto", la},
		{"every day at 9am CET list the parcels", la, "Europe/Berlin"},
		{"every day at 9am UTC list the parcels", la, "UTC"},
		{"every day at 9 am ET list the parcels", la, "America/New_York"},
		{"every day at 9:00 ET list the parcels", la, "America/New_York"},
		{"every day at 9:30am ET list the parcels", la, "America/New_York"},
		{"every day at 9am et", la, "America/New_York"},
		{"every day at noon ET list the parcels", la, "America/New_York"},
		// French
		{"tous les jours à 9h et 17h compter les colis", "Europe/Paris", "Europe/Paris"},
		{"à 9:00 et 17:00 compter les colis", "Europe/Paris", "Europe/Paris"},
		{"tous les jours à 9:00 est-ce que tout est livré", "Europe/Paris", "Europe/Paris"},
		{"le rapport de 9h est vide, refais-le chaque jour", "Europe/Paris", "Europe/Paris"},
		// Irish time
		{"every day at 9am IST", "Europe/Dublin", "Europe/Dublin"},
		{"every day at 9am ist", "Europe/Dublin", "Europe/Dublin"},
		{"every day at 9am IST for the Mumbai office", "Europe/Dublin", "Asia/Kolkata"},
		{"every day at 9am IST", "Europe/London", "Asia/Kolkata"},
		// Hours from UTC: Etc/GMT-2 is two hours ahead
		{"every day at 9am UTC+2", la, "Etc/GMT-2"},
		{"every day at 9:00 utc +2", la, "Etc/GMT-2"},
		{"every day at 9:00 GMT-5", la, "Etc/GMT+5"},
		// One's own
		{"every day at 9am my time", la, la},
		{"every day at 6am my time (9am New York time)", la, la},
		{"every day at 9am New York time (6am my time)", la, "America/New_York"},
		{"every day at 9am Narnia time", la, la},
		{"9am London time, not Toronto time", la, "Europe/London"},
		{"every day at 9am Mexico City time", la, "America/Mexico_City"},
	} {
		zone, _ := draftZone(DraftInput{Description: c.says, TimeZone: c.mine})
		got, _, err := readZone(zone)
		require.NoError(t, err, c.says)
		assert.Equal(t, c.want, got, c.says)
	}
}

// What cannot be followed is said, as a schedule on another clock than the person wrote is a wrong time.
func TestValidateAClockThatCannotBeKeptIsSaid(t *testing.T) {
	a := newActionHarness(t)
	for _, says := range []string{"every day at 9am Narnia time list the parcels", "every day at 9:00 UTC+5:30 list the parcels", "every day at 9am MSK list the parcels"} {
		d := a.drafted(t, DraftInput{Description: says, TimeZone: "America/Los_Angeles"}, onCron("0 9 * * *"))
		assert.Equal(t, "0 9 * * *", d.Trigger.Cron)
		assert.True(t, len(d.Dropped)+len(d.Assumptions)+len(d.Questions) > 0 || d.Trigger.TimeZone != "America/Los_Angeles", "nothing says that %q is on Los Angeles time", says)
	}
	d := a.drafted(t, DraftInput{Description: "every day at 9am London time and 9am Toronto time list the parcels", TimeZone: "America/Los_Angeles"}, onCron("0 9 * * *"))
	assert.Equal(t, "Europe/London", d.Trigger.TimeZone)
	assert.Contains(t, strings.Join(d.Dropped, " "), "Toronto")
	d = a.drafted(t, DraftInput{Description: "every day at 6am my time (9am New York time) list the parcels", TimeZone: "America/Los_Angeles"}, onCron("0 6 * * *"))
	assert.Empty(t, d.Dropped, "both are the same moment")
}

func onCron(cron string) map[string]any { return map[string]any{"type": "schedule", "cron": cron} }

func onPipelines(result string, names ...string) map[string]any {
	return map[string]any{"type": "event", "event": map[string]any{"source_kind": "pipelines", "events": []string{EventIngestionFinished}, "filter": map[string]any{"pipelines": names, "result": result}}}
}

// drafted is the draft of a model that answers with the same start however often it is asked.
func (a *actionHarness) drafted(t *testing.T, in DraftInput, when map[string]any) *Draft {
	t.Helper()
	a.model.turns, a.model.replies = nil, nil
	for range 6 {
		a.model.replies = append(a.model.replies, func(turn llm.Turn) *llm.Reply { return proposes(map[string]any{"when": when})(turn) })
	}
	d, err := a.svc.Draft(t.Context(), a.alice, in)
	require.NoError(t, err, in.Description)
	a.clock = a.clock.Add(time.Hour)
	return d
}

func TestValidateAnEditKeepsTheAgentsClock(t *testing.T) {
	a := newActionHarness(t)
	const la, toronto = "America/Los_Angeles", "America/Toronto"
	for _, c := range []struct {
		was, adds, zone, cron, model, want string
	}{
		{"List the late parcels.", "Run it at 10am.", toronto, "0 9 * * 1", "0 10 * * 1", toronto},
		{"List the late parcels.", "Run it at 10am London time.", toronto, "0 9 * * 1", "0 10 * * 1", "Europe/London"},
		{"List the late parcels every monday 9am Toronto time.", "Run it at 10am.", toronto, "0 9 * * 1", "0 10 * * 1", toronto},
		{"List the late parcels every monday 9am Toronto time.", "Run it on tuesdays.", "Europe/London", "0 9 * * 1", "0 9 * * 2", "Europe/London"},
		{"List the late parcels.", "Run it at 10am, and list the London parcels.", toronto, "0 9 * * 1", "0 10 * * 1", toronto},
		{"List the late parcels.", "Run it at 10am ET every day.", la, "0 9 * * 1", "0 10 * * *", "America/New_York"},
		// UTC that a person chose is a zone like any other
		{"List the late parcels every day at 17:00 UTC.", "Run it on weekdays only, every weekday.", "UTC", "0 17 * * *", "0 17 * * 1-5", "UTC"},
	} {
		d := a.drafted(t, DraftInput{Description: c.was + " " + c.adds, TimeZone: la, Current: &DraftCurrent{Name: "L", Prompt: c.was, Trigger: Trigger{Type: TriggerSchedule, Cron: c.cron, TimeZone: c.zone}}}, onCron(c.model))
		assert.Equal(t, Trigger{Type: TriggerSchedule, Cron: c.model, TimeZone: c.want}, d.Trigger, "%s %s", c.was, c.adds)
	}
}

func TestValidateListsOfTimes(t *testing.T) {
	a := newActionHarness(t)
	for _, c := range []struct {
		says, cron string
		noted      bool
	}{
		{"every day at midday and again at 6 in the evening list the parcels", "0 12,18 * * *", false},
		{"every day at midday and again at 6 in the evening list the parcels", "0 12 * * *", true},
		{"every day at 12:15 and 18:30 list the parcels", "15 12 * * *", true},
		{"mondays at 9am and thursdays at 2pm list the parcels", "0 9 * * 1", true},
		{"mondays and thursdays at 9am and 5pm list the parcels", "0 9,17 * * 1,4", false},
		{"every monday at 9am and every thursday at 9am list the parcels", "0 9 * * 1,4", false},
		{"every day at 8 list orders sent between 9 and 5", "0 8 * * *", false},
		{"every day at 9am list orders sent between 9am and 5pm", "0 9 * * *", false},
		{"every day at 9am list orders sent between the hours of 9am and 5pm", "0 9 * * *", false},
		{"every day at 9:00 list the vans due at 9:00, 12:30 and 15:15", "0 9 * * *", false},
		{"every day at 9am list the vans that missed the 9am and 5pm slots", "0 9 * * *", false},
		{"every hour between 9am and 5pm list the parcels", "0 9-17 * * *", false},
		// One schedule holds two times within an hour, and any that make a full grid
		{"every day at 9:00 and 9:30 list the parcels", "0,30 9 * * *", false},
		{"every day at 9:00, 9:30, 10:00 and 10:30 list the parcels", "0,30 9,10 * * *", false},
	} {
		d := a.drafted(t, DraftInput{Description: c.says, TimeZone: "America/Los_Angeles"}, onCron(c.cron))
		assert.Equal(t, c.cron, d.Trigger.Cron, c.says)
		if c.noted {
			assert.NotEmpty(t, d.Dropped, c.says)
		} else {
			assert.Empty(t, d.Dropped, c.says)
			assert.Len(t, a.model.turns, 1, "%s: the model was sent back to change it", c.says)
		}
	}
}

func TestValidateWatchingAnotherPipeline(t *testing.T) {
	a := newActionHarness(t)
	for _, name := range []string{"booking-sync", "timetable-load"} {
		a.localPipeline(t, name, "postgresql")
	}
	a.access.perms = append(slices.Clone(a.access.perms), "ingestion:view")
	was := "When a run of booking-sync fails, say when it failed."
	moved := was + " booking-sync is someone else's problem now, make it watch timetable-load instead."
	for _, c := range []struct {
		why, was, adds, on string
		model              []string
		want               []string
		said               bool
	}{
		{"told to move", was, "booking-sync is someone else's problem now, make it watch timetable-load instead.", "booking-sync", []string{"timetable-load"}, []string{"timetable-load"}, false},
		{"told to move, and the model does not", was, "booking-sync is someone else's problem now, make it watch timetable-load instead.", "booking-sync", []string{"booking-sync"}, nil, true},
		{"a mention", was, "Say when timetable-load last ran as well.", "booking-sync", []string{"booking-sync"}, []string{"booking-sync"}, false},
		{"a mention the model takes for a move", was, "Say when timetable-load last ran as well.", "booking-sync", []string{"timetable-load"}, []string{"timetable-load"}, true},
		{"the same where the old words have watch in them", "Watch booking-sync. When a run of booking-sync fails, say when it failed.", "Say when timetable-load last ran as well.", "booking-sync", []string{"timetable-load"}, []string{"timetable-load"}, true},
		{"told to watch both", was, "Watch timetable-load as well.", "booking-sync", []string{"booking-sync", "timetable-load"}, []string{"booking-sync", "timetable-load"}, false},
		{"told to move back", moved, "Go back to booking-sync, watch that again.", "timetable-load", []string{"booking-sync"}, []string{"booking-sync"}, false},
		{"another change after a move", moved, "Keep it to two lines.", "timetable-load", []string{"timetable-load"}, []string{"timetable-load"}, false},
		{"a change of when after a move", moved, "Do it every time, whenever it fails.", "timetable-load", []string{"timetable-load"}, []string{"timetable-load"}, false},
	} {
		d := a.drafted(t, DraftInput{Description: c.was + " " + c.adds, Current: &DraftCurrent{Name: "F", Prompt: c.was, Trigger: onRuns(ResultFailed, c.on)}}, onPipelines("failed", c.model...))
		if assert.Equal(t, TriggerEvent, d.Trigger.Type, c.why) && c.want != nil {
			assert.ElementsMatch(t, c.want, d.Trigger.On.Filter.Pipelines, "%s: %v", c.why, d.Dropped)
		}
		if c.said {
			assert.NotEmpty(t, d.Dropped, "%s: nothing says so", c.why)
		}
	}
}
