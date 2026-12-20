package temporal

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	schedulepb "go.temporal.io/api/schedule/v1"
	"google.golang.org/protobuf/types/known/durationpb"
)

func r(start, end, step int32) *schedulepb.Range {
	return &schedulepb.Range{Start: start, End: end, Step: step}
}

func TestRenderCalendar(t *testing.T) {
	every := func(min, max int32) []*schedulepb.Range { return []*schedulepb.Range{r(min, max, 1)} }
	for name, tc := range map[string]struct {
		cal  *schedulepb.StructuredCalendarSpec
		want string
	}{
		// What the server stores for the cron string "0 6 * * *".
		"daily at six": {&schedulepb.StructuredCalendarSpec{
			Second: []*schedulepb.Range{{Step: 1}}, Minute: []*schedulepb.Range{{Step: 1}}, Hour: []*schedulepb.Range{r(6, 6, 1)},
			DayOfMonth: every(1, 31), Month: every(1, 12), DayOfWeek: []*schedulepb.Range{{End: 6, Step: 1}},
		}, "0 6 * * *"},
		"every fifteen minutes on weekdays": {&schedulepb.StructuredCalendarSpec{
			Minute: []*schedulepb.Range{r(0, 59, 15)}, Hour: every(0, 23), DayOfWeek: []*schedulepb.Range{r(1, 5, 1)},
		}, "*/15 * * * 1-5"},
		"seconds, lists, a year and a comment": {&schedulepb.StructuredCalendarSpec{
			Second: []*schedulepb.Range{r(30, 30, 1)}, Minute: []*schedulepb.Range{r(5, 5, 0), r(35, 35, 0)}, Hour: []*schedulepb.Range{r(9, 17, 2)},
			Month: []*schedulepb.Range{r(1, 1, 1)}, Year: []*schedulepb.Range{r(2027, 2027, 1)}, Comment: "quarter\nclose",
		}, "30 5,35 9-17/2 * 1 * 2027 (quarter close)"},
		"empty fields take Temporal's defaults": {&schedulepb.StructuredCalendarSpec{}, "0 0 * * *"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, renderCalendar(tc.cal))
		})
	}
}

func TestScheduleSpec(t *testing.T) {
	fires, excludes := scheduleSpec(&schedulepb.ScheduleSpec{
		Calendar:        []*schedulepb.CalendarSpec{{Hour: "3", DayOfWeek: "Fri"}},
		CronString:      []string{"@daily"},
		Interval:        []*schedulepb.IntervalSpec{{Interval: durationpb.New(6 * time.Hour), Phase: durationpb.New(5 * time.Minute)}, {Interval: durationpb.New(90 * time.Second)}},
		ExcludeCalendar: []*schedulepb.CalendarSpec{{Month: "12", DayOfMonth: "25"}},
	})
	assert.Equal(t, []string{"0 3 * * Fri", "@daily", "every 6h offset 5m", "every 90s"}, fires)
	assert.Equal(t, []string{"0 0 25 12 *"}, excludes)
}

func TestFormatting(t *testing.T) {
	assert.Equal(t, "7d", formatDuration(7*24*time.Hour))
	assert.Equal(t, "36h", formatDuration(36*time.Hour))
	assert.Equal(t, "0s", formatDuration(0))
	assert.Equal(t, "1.5s", formatDuration(1500*time.Millisecond))
	assert.Equal(t, "", durationIf(nil))
	assert.Equal(t, "buffer_one", snake("BufferOne"))
	assert.Equal(t, "timed_out", snake("TimedOut"))
	assert.Equal(t, "skip", overlapPolicy(0))
	assert.Equal(t, `'it\'s a \\ test'`, quote(`it's a \ test`))
	assert.Equal(t, "a b", oneLine(" a\n\tb "))
}
