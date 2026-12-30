package tasks

import (
	"errors"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // a schedule must not stop because the machine has no time zones

	"github.com/robfig/cron/v3"
)

// oldZones are names browsers still send for places that go by another.
var oldZones = map[string]string{
	"Asia/Calcutta": "Asia/Kolkata", "Asia/Katmandu": "Asia/Kathmandu", "Asia/Rangoon": "Asia/Yangon", "Asia/Saigon": "Asia/Ho_Chi_Minh", "Europe/Kiev": "Europe/Kyiv",
	"Etc/UTC": "UTC", "Etc/GMT": "UTC", "GMT": "UTC", "Etc/UCT": "UTC", "Zulu": "UTC", "Universal": "UTC", "Etc/Universal": "UTC", "UCT": "UTC", "Etc/Zulu": "UTC",
}

// readZone reads the name of a time zone as a trigger keeps it. None is UTC too, and stays empty, as that tells a schedule from before there were time zones.
func readZone(name string) (string, *time.Location, error) {
	name = strings.TrimSpace(name)
	if now, ok := oldZones[name]; ok {
		name = now
	}
	if name == "" {
		return "", time.UTC, nil
	}
	// Local is the server's own zone
	if name == "Local" || !timeZonePattern.MatchString(name) {
		return "", nil, errors.New("is not a time zone, such as Europe/London")
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return "", nil, errors.New("is not a time zone Marmot knows, such as Europe/London")
	}
	return name, loc, nil
}

// zoneWords says whose clock a time is on, to follow it: "Toronto time", or "UTC".
func zoneWords(zone string) string {
	if name, ok := oldZones[zone]; ok {
		zone = name
	}
	place := strings.ReplaceAll(zone[strings.LastIndexByte(zone, '/')+1:], "_", " ")
	if rest, ok := strings.CutPrefix(zone, "Etc/GMT"); ok {
		// The names of these have the sign the other way round
		return "UTC" + strings.NewReplacer("+", "-", "-", "+").Replace(rest)
	}
	if place == "" || place == "UTC" {
		return "UTC"
	}
	return place + " time"
}

// clock is the time zone a run is told its time in, UTC when the trigger has none.
func (t Trigger) clock() *time.Location {
	name, loc, err := readZone(t.TimeZone)
	if err != nil {
		return time.UTC
	}
	if strings.HasPrefix(name, "Etc/") {
		// The names of these have the sign the other way round
		_, offset := time.Time{}.In(loc).Zone()
		return time.FixedZone(zoneWords(name), offset)
	}
	return loc
}

// next is the first time after from that a schedule runs, in UTC, and zero when it never does. Its times are read on the clock of its time zone. A time that the clocks skip runs as long after the change as it was meant to, and one that comes twice runs the first time only. A schedule for every hour of the day keeps to the hours that pass.
func (t Trigger) next(from time.Time) (time.Time, error) {
	sched, err := parseCron(t.Cron)
	if err != nil {
		return time.Time{}, err
	}
	_, loc, err := readZone(t.TimeZone)
	if err != nil {
		return time.Time{}, err
	}
	if spec, ok := sched.(*cron.SpecSchedule); loc == time.UTC || ok && len(cronValues(spec.Hour, 0, 23)) == 24 {
		// Between two changes a clock is a fixed number of hours from UTC
		for {
			_, end := from.In(loc).ZoneBounds()
			_, offset := from.In(loc).Zone()
			at := sched.Next(from.In(time.FixedZone("", offset)))
			if end.IsZero() || at.IsZero() || at.Before(end) {
				return at.UTC(), nil
			}
			// A run on the change itself is on the clock as it is from then on
			_, offset = end.In(loc).Zone()
			if at = sched.Next(end.Add(-time.Nanosecond).In(time.FixedZone("", offset))); at.Equal(end) {
				return at.UTC(), nil
			}
			from = end
		}
	}
	// The clock's own times are walked as if they were in UTC, where none is skipped or comes twice, from before any change that is still being made up for
	for wall := onClock(from.Add(-3*time.Hour), loc); ; {
		if wall = sched.Next(wall); wall.IsZero() {
			return wall, nil
		}
		if at := clockToTime(wall, loc); at.After(from) {
			return at.UTC(), nil
		}
	}
}

// onClock is what the clock in loc shows at t, written as a time in UTC.
func onClock(t time.Time, loc *time.Location) time.Time {
	l := t.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), l.Nanosecond(), time.UTC)
}

// clockToTime is when the clock in loc shows wall: the first time where it does so twice, and as long after the change where it skips it.
func clockToTime(wall time.Time, loc *time.Location) time.Time {
	offset := func(at time.Time) time.Duration {
		_, seconds := at.In(loc).Zone()
		return time.Duration(seconds) * time.Second
	}
	// Read by the clock as it was before any change near by
	at := wall.Add(-offset(wall.Add(-26 * time.Hour)))
	if later := wall.Add(-offset(at)); !onClock(at, loc).Equal(wall) && onClock(later, loc).Equal(wall) {
		return later
	}
	return at
}

// hourRange is the first and last of three or more hours in a row, and false for any others.
func hourRange(hours []int) (int, int, bool) {
	first, last := slices.Min(hours), slices.Max(hours)
	return first, last, len(hours) >= 3 && last-first == len(hours)-1
}
