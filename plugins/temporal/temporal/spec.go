package temporal

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	schedulepb "go.temporal.io/api/schedule/v1"
	"google.golang.org/protobuf/types/known/durationpb"
)

// calendarField is one field of a structured calendar with the range of values that means "every".
type calendarField struct {
	ranges   []*schedulepb.Range
	min, max int32
	// empty is how the field reads when it has no ranges.
	empty string
}

// renderCalendar writes a structured calendar as cron-style fields: minute, hour, day of month, month and day of week, led by the second when it is not just 0 and followed by the year when it is limited. The server turns cron strings into structured calendars when it stores a schedule, so this is how a cron string reads back: "0 6 * * *" stays "0 6 * * *".
func renderCalendar(c *schedulepb.StructuredCalendarSpec) string {
	second := renderField(calendarField{c.GetSecond(), 0, 59, "0"})
	fields := []string{
		renderField(calendarField{c.GetMinute(), 0, 59, "0"}),
		renderField(calendarField{c.GetHour(), 0, 23, "0"}),
		renderField(calendarField{c.GetDayOfMonth(), 1, 31, "*"}),
		renderField(calendarField{c.GetMonth(), 1, 12, "*"}),
		renderField(calendarField{c.GetDayOfWeek(), 0, 6, "*"}),
	}
	if second != "0" {
		fields = append([]string{second}, fields...)
	}
	if len(c.GetYear()) > 0 {
		fields = append(fields, renderField(calendarField{c.GetYear(), 0, 0, "*"}))
	}
	out := strings.Join(fields, " ")
	if comment := oneLine(c.GetComment()); comment != "" {
		out += " (" + comment + ")"
	}
	return out
}

// renderField writes one field's ranges. An empty list means the field's default, which Temporal takes as its lowest value for seconds, minutes and hours and as every value otherwise; the server always fills them in, so this only matters for a spec it did not clean.
func renderField(f calendarField) string {
	if len(f.ranges) == 0 {
		return f.empty
	}
	parts := make([]string, 0, len(f.ranges))
	for _, r := range f.ranges {
		start, end, step := r.GetStart(), r.GetEnd(), r.GetStep()
		if end < start {
			end = start
		}
		if step < 1 {
			step = 1
		}
		var p string
		switch {
		case f.max > 0 && start == f.min && end == f.max:
			p = "*"
		case start == end:
			p = strconv.Itoa(int(start))
		default:
			p = fmt.Sprintf("%d-%d", start, end)
		}
		if step > 1 && start != end {
			p += "/" + strconv.Itoa(int(step))
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ",")
}

// renderCalendarSpec writes an uncleaned calendar spec, whose fields are already strings.
func renderCalendarSpec(c *schedulepb.CalendarSpec) string {
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	fields := []string{or(c.GetMinute(), "0"), or(c.GetHour(), "0"), or(c.GetDayOfMonth(), "*"), or(c.GetMonth(), "*"), or(c.GetDayOfWeek(), "*")}
	if s := or(c.GetSecond(), "0"); s != "0" {
		fields = append([]string{s}, fields...)
	}
	if c.GetYear() != "" {
		fields = append(fields, c.GetYear())
	}
	out := strings.Join(fields, " ")
	if comment := oneLine(c.GetComment()); comment != "" {
		out += " (" + comment + ")"
	}
	return out
}

func renderInterval(iv *schedulepb.IntervalSpec) string {
	out := "every " + formatDuration(iv.GetInterval().AsDuration())
	if p := iv.GetPhase().AsDuration(); p > 0 {
		out += " offset " + formatDuration(p)
	}
	return out
}

// scheduleSpec lists when a schedule fires and what it skips, in the order the server returns them.
func scheduleSpec(s *schedulepb.ScheduleSpec) (fires, excludes []string) {
	for _, c := range s.GetStructuredCalendar() {
		fires = append(fires, renderCalendar(c))
	}
	for _, c := range s.GetCalendar() {
		fires = append(fires, renderCalendarSpec(c))
	}
	fires = append(fires, s.GetCronString()...)
	for _, iv := range s.GetInterval() {
		fires = append(fires, renderInterval(iv))
	}
	for _, c := range s.GetExcludeStructuredCalendar() {
		excludes = append(excludes, renderCalendar(c))
	}
	for _, c := range s.GetExcludeCalendar() {
		excludes = append(excludes, renderCalendarSpec(c))
	}
	return fires, excludes
}

// formatDuration writes a duration in the largest whole unit that fits, such as 7d, 6h or 90s, and in Go's form otherwise.
func formatDuration(d time.Duration) string {
	switch {
	case d == 0:
		return "0s"
	case d%(24*time.Hour) == 0:
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	case d%time.Minute == 0:
		return strconv.FormatInt(int64(d/time.Minute), 10) + "m"
	case d%time.Second == 0:
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	}
	return d.String()
}

// durationIf returns a formatted duration, or "" when it is unset or zero.
func durationIf(d *durationpb.Duration) string {
	if d == nil || d.AsDuration() <= 0 {
		return ""
	}
	return formatDuration(d.AsDuration())
}

// snake turns an enum's CamelCase name, such as BufferOne, into buffer_one.
func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// oneLine collapses whitespace runs, line breaks included, to single spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
