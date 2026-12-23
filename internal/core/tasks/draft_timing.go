package tasks

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Words about when an agent runs belong to its trigger. Left in its instructions they are read as work: an agent told "do this every 5 minutes" reports that it cannot set up a schedule. When someone changes when it runs by writing so, the trigger takes it and the sentence that said it goes.

var (
	// unwantedTime is a time someone gives up, as in "every hour instead of on weekday mornings", up to the end of the clause.
	unwantedTime = regexp.MustCompile(`\b(?:instead of|rather than|in place of|no longer|(?:and |but )?not (?:just |only )?(?:on|at|in|every|each|daily|weekly|hourly|monthly|nightly|weekdays|weekends))\b[^,.;:\n]*?(?:,|;|:|\.|\n|\bbut\b|\band\b|$)`)
	// timeOfDay are the ways to write a time that the schedule words leave behind.
	timeOfDay = regexp.MustCompile(`\b(?:[01]?\d|2[0-3])(?:[:.][0-5]\d)?\s?(?:am|pm|a\.m\.?|p\.m\.?|o'clock)?|\b(?:noon|midday|midnight)\b`)
	// timingWords are what is left of a sentence that says only when.
	timingWords = regexp.MustCompile(`(?i)^(?:do|does|run|runs|running|start|starts|starting|repeat|go|make|have|change|set|switch|move|keep|let|want|need|like|should|must|will|would|can|could|please|now|from|onwards?|then|also|just|only|instead|rather|than|again|it|its|this|that|the|a|an|i|we|you|agent|task|report|check|job|schedule|scheduled|time|times|to|be|is|at|on|in|of|by|for|and|or|not|but|so|past|half|quarter|utc|gmt|bst|local|london|everything|all|once|twice|day|days|week|weeks|weekday|weekdays|weekend|weekends|month|months|hour|hours|minute|minutes|morning|mornings|afternoon|afternoons|evening|evenings|night|nights|early|late|daily|hourly|weekly|monthly|nightly|every|each|other|second|few|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|fifteen|twenty|thirty|january|february|march|april|may|june|july|august|september|october|november|december|asked|ask|when|manually|hand|sundays?|mondays?|tuesdays?|wednesdays?|thursdays?|fridays?|saturdays?)$`)
	lettersOnly = regexp.MustCompile(`[\p{L}']+`)
	// sentenceEnd is where one sentence of instructions stops.
	sentenceEnd = regexp.MustCompile(`[.!?]+(?:\s+|$)|\n+`)
)

// wantedTimes is text without the times it gives up.
func wantedTimes(text string) string { return unwantedTime.ReplaceAllString(text, " ") }

// onlySaysWhen reports whether a sentence says when the agent runs and nothing of what it does. event is set for an agent that something starts, whose clause for it says when too.
func onlySaysWhen(sentence string, event bool) bool {
	said := strings.ToLower(strings.ReplaceAll(sentence, "\u2019", "'"))
	times := scheduleWords.MatchString(said) || len(clockTimes(said)) > 0 || len(weekdays(said)) > 0 || manualWords.MatchString(said)
	if event {
		if starts := startsWhen.FindString(said); starts != "" {
			times, said = true, strings.Replace(said, starts, " ", 1)
		}
	}
	if !times {
		return false
	}
	said = timeOfDay.ReplaceAllString(scheduleWords.ReplaceAllString(said, " "), " ")
	return !slices.ContainsFunc(lettersOnly.FindAllString(said, -1), func(w string) bool { return !timingWords.MatchString(w) })
}

// withoutTiming takes the sentences that say only when an agent runs out of its instructions, and gives them back. A sentence that was there before stays, as it may say what to count, and so do instructions that say nothing else.
func withoutTiming(prompt, was string, event bool) (string, []string) {
	var out strings.Builder
	var taken []string
	for rest := prompt; rest != ""; {
		end := len(rest)
		if at := sentenceEnd.FindStringIndex(rest); at != nil {
			end = at[1]
		}
		sentence := rest[:end]
		rest = rest[end:]
		if onlySaysWhen(sentence, event) && !strings.Contains(was, strings.TrimSpace(sentence)) {
			taken = append(taken, strings.TrimRight(strings.TrimSpace(sentence), "."))
			// The line it ended still ends
			if strings.Contains(sentence, "\n") {
				out.WriteString("\n")
			}
			continue
		}
		out.WriteString(sentence)
	}
	left := strings.TrimSpace(out.String())
	if left == "" || len(taken) == 0 {
		return prompt, nil
	}
	return left, taken
}

// takeTiming moves what the person newly wrote about when the agent runs from its instructions to its trigger, once the trigger says it.
func (k *draftKeep) takeTiming(r reviewedDraft) {
	if k == nil || !k.when || k.prompt == "" || slices.ContainsFunc(r.issues, func(i draftIssue) bool {
		return strings.HasPrefix(i.Code, "when_") || strings.HasPrefix(i.Code, "schedule_") || strings.HasPrefix(i.Code, "event_") || strings.HasPrefix(i.Code, "alerts_")
	}) {
		return
	}
	prompt, taken := withoutTiming(r.d.Prompt, k.current.Prompt, r.d.Trigger.Type == TriggerEvent)
	if len(taken) == 0 || checkText("prompt", prompt, 1, maxPromptRunes, true) != nil {
		return
	}
	r.d.Prompt = prompt
	r.d.Dropped = append(r.d.Dropped, plainLine(truncate(fmt.Sprintf("%q was read as when the agent runs: it is set under When and is no longer in the instructions. Put it back if it says what to do.", strings.Join(taken, " ")), draftNoteRunes)))
}

// tellZone says what a schedule kept in UTC is on the person's own clock, in place of what the model wrote of it: a draft whose trigger said 08:00 UTC and whose assumptions said 08:00 London time is right for half the year.
func (c *draftCatalogue) tellZone(d *Draft, now time.Time) {
	at := now
	switch f := strings.Fields(d.Trigger.Cron); {
	case d.Trigger.Type == TriggerSchedule && len(f) == 5:
		times, ok := cronTimes(f[0], f[1])
		if !ok || len(times) == 0 {
			return
		}
		at = time.Date(now.Year(), now.Month(), now.Day(), times[0]/60, times[0]%60, 0, 0, time.UTC)
	case d.Trigger.Type == TriggerOnce && d.Trigger.RunAt != nil:
		at = *d.Trigger.RunAt
	default:
		return
	}
	place := strings.ReplaceAll(lastZonePart(c.loc.String()), "_", " ")
	_, ends := at.In(c.loc).ZoneBounds()
	abroad := func(t time.Time) string {
		out := t.In(c.loc).Format("15:04")
		switch day := t.In(c.loc).Weekday(); {
		case day == t.UTC().Weekday():
			return out
		case day == t.UTC().AddDate(0, 0, 1).Weekday():
			return out + " the next day"
		}
		return out + " the day before"
	}
	d.Assumptions = slices.DeleteFunc(d.Assumptions, func(a string) bool {
		said := strings.ToLower(a)
		zoned := false
		for _, name := range []string{place, c.loc.String(), at.In(c.loc).Format("MST"), "UTC", "GMT", "local"} {
			if name != "" && containsWord(said, strings.ToLower(name)) {
				said, zoned = strings.ReplaceAll(said, strings.ToLower(name), " "), true
			}
		}
		return zoned && onlySaysWhen(said, false)
	})
	if _, offset := at.In(c.loc).Zone(); offset == 0 && ends.IsZero() || c.keep != nil && !c.keep.when {
		return
	}
	line := fmt.Sprintf("%s UTC is %s in %s", at.UTC().Format("15:04"), abroad(at), place)
	if d.Trigger.Type == TriggerSchedule && !ends.IsZero() {
		// The same UTC time on the first day after the clocks change
		later := time.Date(ends.UTC().Year(), ends.UTC().Month(), ends.UTC().Day()+1, at.UTC().Hour(), at.UTC().Minute(), 0, 0, time.UTC)
		if abroad(later) != abroad(at) {
			line += fmt.Sprintf(" now and %s once the clocks change on %s, as schedules keep to UTC", abroad(later), ends.Add(-time.Second).In(c.loc).Format("2 January"))
		}
	}
	d.Assumptions = append(d.Assumptions, plainLine(line+"."))
}

func lastZonePart(name string) string { return name[strings.LastIndex(name, "/")+1:] }
