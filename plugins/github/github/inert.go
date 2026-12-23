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
	skipCI = regexp.MustCompile(`(?i)\[(ci[ _-]skip|skip[ _-]ci|no[ _-]ci|skip[ _-]actions|actions[ _-]skip)|\b(skip-checks\s*:)`)
	// closing is a word that closes the issue or pull request named after it once the text is merged, in GitHub or in a linked Jira, or marks it a duplicate.
	closing = regexp.MustCompile(`(?i)\b((?:close[sd]?|fix(?:e[sd])?|resolve[sd]?|duplicate\s+of):?\s+)((?:issues?\s+)?(?:\S*#[0-9]|https?://|\[|gh-[0-9]|(?-i:[A-Z][A-Z0-9_]+-[0-9])))`)

	suggestion = regexp.MustCompile("(?m)^[\\s>*+-]*(?:```|~~~)+[ \\t]*suggestion")
)

// inert keeps what the plugin posts from doing anything: no @-mention notifies, no line is a bot's command, no word closes an issue or marks it a duplicate, and nothing skips CI.
func inert(s string) string {
	s = asWritten(s)
	s = strings.ReplaceAll(s, "@", "@"+wordJoiner)
	s = slashCommand.ReplaceAllString(s, "${1}"+wordJoiner)
	s = closing.ReplaceAllString(s, "${1}"+wordJoiner+"${2}")
	return skipCI.ReplaceAllStringFunc(s, func(m string) string { return m[:1] + wordJoiner + m[1:] })
}

// asWritten is a posted text without what inert added, for an undo that posts it again.
func asWritten(s string) string { return strings.ReplaceAll(s, wordJoiner, "") }

// inertComment is inert for a line comment. A suggested change goes into the file as it is when someone accepts it, so it is refused where inert would change it.
func inertComment(s string) (string, error) {
	out := inert(s)
	if out != s && suggestion.MatchString(s) {
		return "", errors.New("a suggested change cannot hold an @, a line that starts with a slash, or a word that closes an issue; describe the change instead")
	}
	return out, nil
}
