package tasks

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/robfig/cron/v3"
)

// cronWords says when a schedule runs, to follow "It runs", the way the console does. Its times are on the clock of zone. A schedule that has no short way to say it is given as it was written.
func cronWords(expr, zone string) string {
	asWritten := fmt.Sprintf("on the schedule %s, in %s", expr, zoneWords(zone))
	sched, err := parseCron(expr)
	spec, ok := sched.(*cron.SpecSchedule)
	if err != nil || !ok {
		return asWritten
	}
	minutes, hours := cronValues(spec.Minute, 0, 59), cronValues(spec.Hour, 0, 23)
	days, months, weekdays := cronValues(spec.Dom, 1, 31), cronValues(spec.Month, 1, 12), cronValues(spec.Dow, 0, 6)
	if len(months) != 12 {
		return asWritten
	}

	minuteStep, hourStep := evenly(minutes, 60), evenly(hours, 24)
	often := ""
	switch {
	case minuteStep > 0 && hourStep == 1:
		often = every(minuteStep, "minute")
	case len(minutes) == 1 && hourStep > 0:
		often = every(hourStep, "hour")
		if minutes[0] > 0 {
			often += fmt.Sprintf(" at %d minutes past", minutes[0])
		}
	}

	day := ""
	switch {
	case len(days) == 31 && len(weekdays) == 7:
		day = "every day"
	case len(days) == 31 && slices.Equal(weekdays, []int{1, 2, 3, 4, 5}):
		day = "every weekday"
	case len(days) == 31:
		names := make([]string, 0, len(weekdays))
		for _, d := range weekdays {
			names = append(names, time.Weekday(d).String())
		}
		day = "every " + andList(names)
	case len(weekdays) == 7 && len(days) <= 4:
		numbers := make([]string, 0, len(days))
		for _, d := range days {
			numbers = append(numbers, strconv.Itoa(d))
		}
		day = "on day " + andList(numbers) + " of every month"
	default:
		return asWritten
	}

	if first, last, inARow := hourRange(hours); often == "" && inARow && len(minutes) == 1 {
		often = fmt.Sprintf("every hour from %02d:%02d to %02d:%02d %s", first, minutes[0], last, minutes[0], zoneWords(zone))
	}
	switch {
	case often != "" && day == "every day":
		return often
	case often != "":
		return often + ", " + day
	case len(minutes)*len(hours) > 4:
		return asWritten
	}
	var times []string
	for _, h := range hours {
		for _, m := range minutes {
			times = append(times, fmt.Sprintf("%02d:%02d", h, m))
		}
	}
	return day + " at " + andList(times) + " " + zoneWords(zone)
}

// cronValues lists the values a field of a schedule holds.
func cronValues(set uint64, from, to int) []int {
	out := make([]int, 0, bits.OnesCount64(set))
	for v := from; v <= to; v++ {
		if set&(1<<v) != 0 {
			out = append(out, v)
		}
	}
	return out
}

// evenly is the step between values that start at zero and divide size evenly, and 0 for any others.
func evenly(values []int, size int) int {
	if len(values) < 2 || values[0] != 0 || size%len(values) != 0 {
		return 0
	}
	step := size / len(values)
	for i, v := range values {
		if v != i*step {
			return 0
		}
	}
	return step
}

func every(n int, unit string) string {
	if n == 1 {
		return "every " + unit
	}
	return fmt.Sprintf("every %d %ss", n, unit)
}

func andList(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// eventPhrases say what Marmot's own events are, to follow "when".
var eventPhrases = map[string]string{
	EventAssetCreated:       "an asset is added to the catalog",
	EventAssetSchemaChanged: "the schema of an asset changes",
	EventAssetUpdated:       "an asset changes",
	EventAssetDeleted:       "an asset is removed from the catalog",
	EventLineageChanged:     "lineage changes",
	EventAlertFiring:        "an alert starts firing",
	EventAlertResolved:      "an alert is resolved",
	EventWebhookReceived:    "a request reaches the webhook",
}

// titleCapitals are the words plugins write in capitals in the titles of their events.
var titleCapitals = []string{"api", "ci", "dag", "dlq", "etl", "id", "sla", "sql", "url"}

// eventTitle writes an event's name the way its plugin titles it: "DAG run failed" for dag_run_failed. Of a trigger with a condition it says the condition.
func eventTitle(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '.' })
	for i, w := range words {
		switch {
		case slices.Contains(titleCapitals, w):
			words[i] = strings.ToUpper(w)
		case i == 0 && w[0] < utf8.RuneSelf:
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// words says what the trigger waits for, to follow "It runs".
func (on *EventTrigger) words() string {
	var known, titled []string
	of := ""
	for _, e := range on.Events {
		switch {
		case e == EventIngestionFinished:
			run := "an ingestion run"
			if len(on.Filter.Pipelines) > 0 {
				run += " of " + strings.Join(on.Filter.Pipelines, " or ")
			}
			known = append(known, run+" "+cmp.Or(map[string]string{"failed": "fails", "succeeded": "succeeds"}[on.Filter.Result], "finishes"))
		case eventPhrases[e] != "":
			known = append(known, eventPhrases[e])
		default:
			titled = append(titled, eventTitle(e))
		}
	}
	if len(on.Sources) > 0 {
		of = " from " + strings.Join(on.Sources, ", ")
		if len(titled) > 0 {
			of = "," + of
		}
	}
	switch {
	case len(titled) > 0:
		return "when an event arrives: " + strings.Join(append(titled, known...), " or ") + of
	case len(known) > 0:
		return "when " + strings.Join(known, " or ") + of
	}
	return "when events arrive" + of
}
