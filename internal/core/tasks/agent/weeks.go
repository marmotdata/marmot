package agent

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// A comparison of last week with the week before means whole weeks. A query that counts back from the day it runs takes in eight days for one and seven for the other, and the result reads just as well. So instructions that compare weeks end with WholeWeeks, and a run that has them must show which days it counted.

// WholeWeeks is the line that ends the instructions of an agent that compares weeks. Taking it out lets the agent count weeks some other way.
const WholeWeeks = "Weeks here are whole weeks, Monday to Sunday, that ended before the day this runs. Give the first and last day of each week in the result."

const wholeWeeksMark = "weeks here are whole weeks, monday to sunday"

var (
	// countsBack is a span counted back from today in days, and weekStart a query that finds where a week begins.
	countsBack = regexp.MustCompile(`(?i)\b(?:current_date|current_timestamp|curdate|getdate|sysdate|today|now)\b[\s()]*(?:::\s*\w+\s*)?\)*\s*-\s*(?:interval\s*)?\(?'?\d+|\b(?:date_sub|dateadd|date_add|subtractdays|timestamp_sub|datetime_sub)\s*\(`)
	weekStart  = regexp.MustCompile(`(?i)trunc\w*\s*\(\s*(?:'(?:iso)?week'|[^()']*(?:\([^()]*\))?[^()']*,\s*'?(?:iso)?week)|startofweek|tomonday|\bmonday\b|\b(?:iso)?dow\b|weekday|dayofweek|strftime|yearweek|isoweek|\bweek\s*\(|(?:extract|date_part|datepart)\s*\(\s*'?(?:iso)?week`)
)

// week is a whole week by its first day.
type week struct{ first time.Time }

func (w week) last() time.Time { return w.first.AddDate(0, 0, 6) }

func (w week) String() string {
	return w.first.Format("Monday 2 January") + " to " + w.last().Format("Monday 2 January 2006")
}

// lastWeeks are the two whole weeks before the one now is in, the later first.
func lastWeeks(now time.Time) [2]week {
	now = now.UTC()
	monday := time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+6)%7, 0, 0, 0, 0, time.UTC)
	return [2]week{{monday.AddDate(0, 0, -7)}, {monday.AddDate(0, 0, -14)}}
}

// comparesWeeks reports whether the run's instructions hold it to whole weeks.
func (r *run) comparesWeeks() bool {
	return strings.Contains(strings.ToLower(r.cfg.Goal), wholeWeeksMark)
}

// written are the ways people and databases write the week's days. both is the two in one, such as 14 to 20 December.
func (w week) written() (first, last, both *regexp.Regexp) {
	const (
		th  = `(?:st|nd|rd|th)?`
		day = `(?:(?:mon|sun)(?:day)?,?\s+(?:the\s+)?)?`
		to  = `\s*(?:-|\x{2013}|to|until|through|and)\s*`
	)
	number := func(at time.Time) string { return fmt.Sprintf(`0?%d%s`, at.Day(), th) }
	month := func(at time.Time) string {
		name := at.Month().String()
		if at.Month() == time.September {
			return `Sept?(?:ember)?\.?`
		}
		return name[:3] + `(?:` + name[3:] + `)?\.?`
	}
	one := func(at time.Time) *regexp.Regexp {
		numbered := fmt.Sprintf(`(?:,?\s+%d)?`, at.Year())
		return regexp.MustCompile(`(?i)\b(?:` + at.Format("2006-01-02") + `|` + day + number(at) + `\s+(?:of\s+)?` + month(at) + numbered + `|` + day + month(at) + `\s+` + number(at) + numbered + `)(?:\b|$)`)
	}
	f, l := w.first, w.last()
	span := number(f) + to + day + number(l)
	return one(f), one(l), regexp.MustCompile(`(?i)\b(?:` + day + span + `\s+(?:of\s+)?` + month(l) + `|` + month(f) + `\s+` + span + `)(?:\b|$)`)
}

// shownIn reports whether text gives both ends of the week.
func (w week) shownIn(text string) bool {
	first, last, both := w.written()
	return w.first.Month() == w.last().Month() && both.MatchString(text) || first.MatchString(text) && last.MatchString(text)
}

// weekProblem says what is wrong with the days a result about weeks covers, and is empty when nothing is. told is for the model, and stands for the person.
func (r *run) weekProblem(res *Result) (told, stands string) {
	if !r.comparesWeeks() || len(res.Figures)+len(res.Tables) == 0 {
		return "", ""
	}
	weeks := lastWeeks(r.cfg.Now)
	const fix = "The weeks to compare are %s and %s. Count those days and no others, then submit again with the first and last day of each week in the summary"
	should := fmt.Sprintf("The two whole weeks before this run are %s and %s.", weeks[1], weeks[0])
	for _, q := range res.Queries {
		if countsBack.MatchString(q.Statement) && !weekStart.MatchString(q.Statement) {
			return fmt.Sprintf("%s counts days back from today, which is not a whole week. "+fix, q.Query, weeks[0], weeks[1]),
				"A query behind this result counts days back from the day of the run, so check that these are whole weeks. " + should
		}
	}
	shown := res.Summary
	for _, t := range res.Tables {
		shown += "\n" + renderTable(&t)
	}
	for _, w := range weeks {
		if !w.shownIn(shown) {
			return fmt.Sprintf("the result does not say which days each week covers, or they are others than asked for. "+fix, weeks[0], weeks[1]),
				"Marmot could not tell which days this result counted, so check them. " + should
		}
	}
	return "", ""
}
