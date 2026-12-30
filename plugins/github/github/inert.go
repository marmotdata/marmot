package github

import (
	"errors"
	"regexp"
	"strings"
)

// wordJoiner breaks a pattern GitHub or a bot acts on, and cannot be seen.
const wordJoiner = "\u2060"

var (
	// slashCommand is a line a bot could read as a command, such as /approve.
	slashCommand = regexp.MustCompile(`(?m)^([\s>*+-]*/)`)
	// skipCI is what makes GitHub or another CI skip the runs of a commit.
	skipCI = regexp.MustCompile(`(?i)\[(?:skip\b|[a-z]+[ _-]skip\]|no[ _-]ci)|\*\*\*NO_CI|\bskip-checks\s*:`)
	// closing is a word that closes the issue or pull request named after it once the text is merged, in GitHub or in a linked Jira, or marks it a duplicate.
	closing = regexp.MustCompile(`(?i)\b((?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|duplicate\s+of):?\s+)((?:issues?\s+)?(?:\S*#[0-9]|https?://|\[|gh-[0-9]|(?-i:[A-Z][A-Z0-9_]+-[0-9])))`)

	// notAnIssue is what looks like a Jira issue and is a standard's name.
	notAnIssue = regexp.MustCompile(`\s(?:UTF|ISO|SHA|RFC|CVE|AES|IEEE)-[0-9]$`)
	// botWord starts a comment that a bot takes as a command without a slash.
	botWord = regexp.MustCompile(`(?im)^([\s>*+-]*[abd])((?:tlantis|ors|igger)\b)`)
	// entity is a character written as HTML, such as &#64; for @, which GitHub may read before it looks for a mention.
	entity = regexp.MustCompile(`(?i)&(#x?[0-9a-f]|commat|num|sol)`)
	// issueLine and hashWord find Jira's commands, such as DATA-1 #done.
	issueLine = regexp.MustCompile(`(?m)^.*\b[A-Z][A-Z0-9_]+-[0-9]+\b.*$`)
	hashWord  = regexp.MustCompile(`(^|\s)#([A-Za-z])`)

	suggestion = regexp.MustCompile("(?m)^[\\s>*+-]*(?:```|~~~)+[ \\t]*suggestion")
)

// inert keeps what the plugin posts from doing anything: no @-mention notifies, no line is a slash command or one to a common bot, no word closes an issue or marks it a duplicate, and nothing skips CI.
func inert(s string) string {
	s = asWritten(s)
	s = strings.ReplaceAll(s, "@", "@"+wordJoiner)
	s = slashCommand.ReplaceAllString(s, "${1}"+wordJoiner)
	s = botWord.ReplaceAllString(s, "${1}"+wordJoiner+"${2}")
	s = entity.ReplaceAllString(s, "&"+wordJoiner+"${1}")
	s = issueLine.ReplaceAllStringFunc(s, func(line string) string { return hashWord.ReplaceAllString(line, "${1}#"+wordJoiner+"${2}") })
	s = closing.ReplaceAllStringFunc(s, func(m string) string {
		if notAnIssue.MatchString(m) {
			return m
		}
		return closing.ReplaceAllString(m, "${1}"+wordJoiner+"${2}")
	})
	return skipCI.ReplaceAllStringFunc(s, func(m string) string { return m[:1] + wordJoiner + m[1:] })
}

// asWritten is a posted text without what inert added, for an undo that posts it again.
func asWritten(s string) string { return strings.ReplaceAll(s, wordJoiner, "") }

// inertComment is inert for a line comment. A suggested change goes into the file as it is when someone accepts it, so it is refused where inert would change it.
func inertComment(s string) (string, error) {
	out := inert(s)
	if out != s && suggestion.MatchString(s) {
		return "", errors.New("a suggested change cannot hold an @, a command to a bot, an HTML entity, or a word that closes an issue; describe the change instead")
	}
	return out, nil
}
