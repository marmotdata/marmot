package tasks

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What a draft measures by, where a wrong choice reads as well as the right one: which of several columns of money it adds up, and whether a week is a whole week.

var (
	moneyType   = regexp.MustCompile(`(?i)money|(?:numeric|decimal|number)\s*\(\s*\d+\s*,\s*[2-4]\s*\)`)
	numberType  = regexp.MustCompile(`(?i)int|numeric|decimal|number|float|double|real|money`)
	camelBreak  = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	moneyWords  = strings.Fields(`amount bill billed charge charged cost price fee revenue income sale spend spent paid payment payout refund turnover takings invoiced value gross net tax total balance budget salary wage debit credit profit margin discount deposit earnings owed due`)
	amountNever = strings.Fields(`id count qty quantity number num kg kilo gram weight lb litre liter ml km mile metre meter cm mm hour minute min second sec day week month year percent percentage pct rate ratio score rating lat latitude lon lng longitude temperature temp degree size length width height distance speed age bag item row page version rank position stock unit date at on`)
)

// holdsMoney reports whether a column holds an amount of money, by its type and the words of its name.
func holdsMoney(name, typ string) bool {
	if !numberType.MatchString(typ) || dateType.MatchString(typ) {
		return false
	}
	var words []string
	for _, w := range strings.Split(strings.ToLower(camelBreak.ReplaceAllString(name, "${1}_${2}")), "_") {
		words = append(words, w, strings.TrimSuffix(w, "s"))
	}
	has := func(list []string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(list, w) })
	}
	return !has(amountNever) && (moneyType.MatchString(typ) || has(moneyWords))
}

// moneyIssues tells the person which column of money the instructions use where the tables have another, unless they named it themselves: repair bills read as well as billing does.
func (c *draftCatalogue) moneyIssues(prompt string) []draftIssue {
	if c.keep != nil {
		return nil
	}
	prompt = strings.ToLower(prompt)
	names := func(text, name string) bool { return containsWord(text, strings.ToLower(name)) }
	namesTable := func(t draftTable) bool { return names(prompt, t.Name) || names(prompt, lastPart(t.Name)) }
	anyTable := slices.ContainsFunc(c.Tables, namesTable)
	var used, others []string
	for _, t := range c.Tables {
		for _, col := range t.money {
			full := lastPart(t.Name) + "." + col
			if !names(prompt, col) || anyTable && !namesTable(t) {
				others = append(others, full)
				continue
			}
			if names(c.said, full) || strings.Contains(col, "_") && names(c.said, col) {
				return nil
			}
			used = append(used, full)
		}
	}
	if len(used) == 0 || len(others) == 0 {
		return nil
	}
	more := ""
	if len(others) > 3 {
		others, more = others[:3], ", among others"
	}
	verb := "holds"
	if len(others) > 1 {
		verb = "hold"
	}
	return []draftIssue{{Code: "money_chosen", Note: sanitizeLine(truncate(fmt.Sprintf("The amounts come from %s. %s %s amounts too%s: name the one you mean in the instructions if this is not it.", joinAnd(used[:min(len(used), 3)]), joinAnd(others), verb, more), draftNoteRunes))}}
}

func joinAnd(in []string) string {
	if len(in) < 2 {
		return strings.Join(in, "")
	}
	return strings.Join(in[:len(in)-1], ", ") + " and " + in[len(in)-1]
}

const wholeWord = `(?:full |whole |complete |calendar )?`

var (
	// weekNamed is a week by where it stands, and weekBefore one that is only ever named beside another.
	weekNamed   = regexp.MustCompile(`\b(?:week before last|(?:last|past|previous|prior|preceding|latest) ` + wholeWord + `week|week (?:before|prior|earlier)|one before(?: it| that)?|(?:last|past|previous) (?:two|2) ` + wholeWord + `weeks|(?:two|2) weeks (?:ago|before))\b`)
	weekBefore  = regexp.MustCompile(`\b(?:(?:previous|prior|preceding) ` + wholeWord + `week|week (?:before|prior|earlier)|(?:two|2) ` + wholeWord + `weeks)\b`)
	weekOnWeek  = regexp.MustCompile(`\bweek[- ](?:on|over|by|to)[- ]week\b|\bfrom one week to the next\b|\bw[/o]w\b`)
	compareWord = regexp.MustCompile(`\b(?:compar\w*|against|versus|vs|than|beside|next to|side by side|differ\w*|chang\w*|up or down|gone (?:up|down)|grew|dropped|rose|fell)\b`)
	// ownWeek is a week the person defined, or days, which stay as they say.
	ownWeek = regexp.MustCompile(`\b(?:(?:7|seven|8|eight|14|fourteen)[- ]days?|rolling|this week|so far|weeks? (?:start|begin|run)\w*|(?:sun|mon|tues|wednes|thurs|fri|satur)day (?:to|until|through) (?:sun|mon|tues|wednes|thurs|fri|satur)day)\b`)
	// dayWindow is a span of days in instructions, where weeks were meant.
	dayWindow  = regexp.MustCompile(`(?i)\b(?:7|seven|8|eight|14|fourteen|15|fifteen)[- \x{2011}\x{202f}\x{a0}]*days?\b|\b(?:current_date|today|now)\b[\s()]*(?:-|minus)\s*(?:interval\s*)?'?\d+`)
	possessive = regexp.MustCompile(`'s?\b|'`)
)

// comparesWeeks reports whether the person sets one week beside another, without saying themselves what a week is.
func comparesWeeks(said string) bool {
	said = possessive.ReplaceAllString(strings.ReplaceAll(strings.ToLower(said), "\u2019", "'"), " ")
	said = strings.Join(strings.Fields(said), " ")
	if ownWeek.MatchString(said) {
		return false
	}
	said = scheduleWords.ReplaceAllString(said, " ")
	if weekOnWeek.MatchString(said) {
		return true
	}
	named := weekNamed.FindAllString(said, -1)
	slices.Sort(named)
	named = slices.Compact(named)
	return len(named) > 1 || len(named) == 1 && weekBefore.MatchString(said) && compareWord.MatchString(said)
}

// weekIssues asks for whole weeks where the instructions count days back and the person compares weeks.
func (c *draftCatalogue) weekIssues(prompt string) []draftIssue {
	if c.keep != nil || !comparesWeeks(c.said) || !dayWindow.MatchString(prompt) {
		return nil
	}
	return []draftIssue{{Code: "week_not_whole", Fix: "The person compares weeks, and the instructions count a number of days back from the day the task runs. Use the last two whole weeks, each from Monday to Sunday, and write no number of days."}}
}

// tellWeeks ends the instructions of an agent that compares weeks with what a week is, which a run is then held to.
func (c *draftCatalogue) tellWeeks(d *Draft) {
	if c.keep != nil || !comparesWeeks(c.said) || strings.Contains(d.Prompt, agent.WholeWeeks) {
		return
	}
	line := agent.WholeWeeks
	if dayWindow.MatchString(d.Prompt) {
		line += " This goes before any number of days given above."
	}
	prompt := strings.TrimSpace(d.Prompt) + "\n\n" + line
	if checkText("prompt", prompt, 1, maxPromptRunes, true) != nil {
		return
	}
	d.Prompt = prompt
	d.Dropped = append(d.Dropped, "Weeks are counted as whole weeks, Monday to Sunday. Change the last line of the instructions if yours are not.")
}
