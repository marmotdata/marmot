package tasks

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Several times in one description. A schedule holds any number of hours that share their minutes, so "at midday and again at 6 in the evening" is one agent. Times it cannot hold together are said before anything is saved.

const (
	// readableTime is a time clockTimes reads.
	readableTime = `(?:\d{1,2}(?:[:.][0-5]\d)?\s?(?:am\b|pm\b|a\.m\.|p\.m\.)|\d{1,2}(?::[0-5]\d)?(?: o'clock)? (?:in the (?:morning|afternoon|evening)|at night)|\d{1,2}:[0-5]\d|noon\b|midday\b|midnight\b)`
	betweenTimes = `(?:\s*,\s*(?:(?:and|then|plus)\s+)?|\s*(?:and|&|\+|then|plus|et|und|en|y)\s+)(?:(?:then|again|also|once|more|once more|and|at|à|um|om|a las|on|every|each) )*`
)

var (
	dayWord   = `(?:(?:` + strings.Join(weekdayNames, "|") + `)s? )`
	manyTimes = regexp.MustCompile(dayWord + `?(?:at )?` + readableTime + `(?: on ` + dayWord + `?)?(?:` + betweenTimes + dayWord + `?(?:at )?` + readableTime + `)+`)
	// spanWords come before times that are the ends of a span or are in the data, and not when it runs.
	spanWords = regexp.MustCompile(`\b(?:between|from|between the hours of|from the hours of|(?:\w+ed|due|sent|leaving|arriving)(?: at)?|the)\s+$`)
)

// listedTimes are the times of day text gives as a list, in order, and whether each has days of its own. It is nil where there is no list.
func listedTimes(text string) ([]int, bool) {
	for _, at := range manyTimes.FindAllStringIndex(text, -1) {
		if spanWords.MatchString(text[:at[0]]) {
			continue
		}
		list := text[at[0]:at[1]]
		times := clockTimes(list)
		slices.Sort(times)
		if len(times) > 1 {
			return times, len(weekdays(list)) > 1
		}
	}
	return nil, false
}

// severalTimes checks that a schedule runs at each of the times the person listed. ok is false when there is no list to check, or nothing wrong with it.
func severalTimes(cron, said string) (fix, note string, ok bool) {
	times, perDay := listedTimes(said)
	f := strings.Fields(cron)
	if len(times) < 2 || len(f) != 5 {
		return "", "", false
	}
	at, read := cronTimes(f[0], f[1])
	if !read {
		return "", "", false
	}
	slices.Sort(at)
	missing := slices.DeleteFunc(slices.Clone(times), func(t int) bool { return slices.Contains(at, t) })
	var hours, minutes []string
	for _, t := range times {
		if h := fmt.Sprint(t / 60); !slices.Contains(hours, h) {
			hours = append(hours, h)
		}
		if m := fmt.Sprint(t % 60); !slices.Contains(minutes, m) {
			minutes = append(minutes, m)
		}
	}
	// One expression runs at each of its minutes in each of its hours
	shared := len(hours)*len(minutes) == len(times)
	if shared && !perDay {
		if len(missing) == 0 || len(missing) == len(times) {
			return "", "", false
		}
		f[0], f[1] = strings.Join(minutes, ","), strings.Join(hours, ",")
		return fmt.Sprintf("The description says %s, but when.cron %q runs at %s only. One schedule holds them all: if all of them are when it runs, set when.cron to %q and say so in summary, steps and assumptions.", clockList(times), cron, clockList(at), strings.Join(f, " ")),
			fmt.Sprintf("The description says %s, but this agent runs at %s only. Add the rest under When, or make a second agent.", clockList(times), clockList(at)), true
	}
	kept := slices.DeleteFunc(slices.Clone(at), func(t int) bool { return !slices.Contains(times, t) })
	if len(kept) == 0 {
		return "", "", false
	}
	if len(at) > 1 {
		fix = fmt.Sprintf("One schedule cannot hold %s as the description gives them, and when.cron %q runs at times or on days nobody asked for. Set it to the first of them alone.", clockList(times), cron)
	}
	if len(kept) < len(at) {
		return fix, fmt.Sprintf("One agent cannot keep %s, and this one runs at %s: change it under When. A second agent can take the rest.", clockList(times), clockList(at)), true
	}
	if len(missing) == 0 {
		return fix, fmt.Sprintf("One agent cannot keep %s as you wrote them, so check when this one runs. A second agent can take one of them.", clockList(times)), true
	}
	return fix, fmt.Sprintf("One agent cannot keep both, so this one runs at %s only. Make a second agent for %s.", clockList(kept), clockList(missing)), true
}
