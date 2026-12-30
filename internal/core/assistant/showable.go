package assistant

import (
	"regexp"
	"slices"
	"strings"
)

// A reply streams as the model writes it, and what is cut from the kept answer must not be read before it is cut. So the text that may yet turn into a tool call, chat markup or a list of Marmot's tools waits until it is clear what it is, which ordinary text is after a letter or two. It is decided here for every place an answer is shown, in Marmot or in a chat app.

// startsOf is a regexp of every start of some words, the whole of them included.
func startsOf(words ...string) string {
	var out []string
	for _, w := range words {
		for i := len(w); i > 0; i-- {
			if s := regexp.QuoteMeta(w[:i]); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return "(?:" + strings.Join(out, "|") + ")"
}

const (
	// markBefore and markAfter are what may stand around a tool's name on a line of nothing but names.
	markBefore = "[*_(\\[`]*"
	markAfter  = "[*_)\\]`]*"
	// toolNamed is one of the tools on such a line, with a remark such as (tool) or the name or id of a source.
	toolNamed = markBefore + `(?:` + assistantTools + `)\b` + markAfter + `(?:[ \t]*\((?:[^\n0-9)]*|[\w.-]*[A-Za-z_][\w.-]*)\))?`
	// betweenTools is what stands between two.
	betweenTools = `(?:[ \t]*[,;/](?:[ \t]*and\b)?|[ \t]+and\b)[ \t]*`
)

var (
	// lastTools is a last line of nothing but the names of tools, as Gemma ended an answer with "list_queryable_sources, fetch, query_data": a paragraph of its own, which may say that these are the tools used, or several names under the paragraph before.
	lastTools = regexp.MustCompile(`\r?\n(?:[ \t]*\r?\n[ \t]*(?:[*_]*(?:Tools?|Query) used[ \t*_]*:[ \t*_]*)?(` + toolNamed + `(?:` + betweenTools + toolNamed + `)*)|[ \t]*(` + toolNamed + `(?:` + betweenTools + toolNamed + `)+))[ \t.,*_)\]]*\s*$`)
	oneTool   = regexp.MustCompile(`\b(?:` + assistantTools + `)\b`)
	// onlyOurs is a tool whose name a table or a column hardly has.
	onlyOurs = regexp.MustCompile(`\b(?:` + ourTools + `)\b`)
	// asksForTools is a question the names of tools may answer.
	asksForTools = regexp.MustCompile(`(?i)\b(?:what|which|your|list)\b[^.?!\n]{0,20}\btools?\b|\b(?:did|have) you\b|\b(?:do|can) you use\b|` + onlyOurs.String())
	// openFence is a code block that was opened and has nothing in it yet.
	openFence   = regexp.MustCompile("(?:^|\\n)[ \\t]*```[A-Za-z_]*[ \\t]*\\n?$")
	closedFence = regexp.MustCompile("\\n[ \\t]*```+[ \\t]*(?:\\n|$)")
	// undecided is an end of a reply that may yet become a list of tools, a call to one, or markup.
	undecided = regexp.MustCompile(`(?:^|\n)[ \t>•-]*(?:` +
		// A list of tools, and the headings such a list has had
		`[*_]*(?:` + startsOf("Tools used", "Tool used", "Query used", "Operations that may fit") + `[ \t*_]*|(?:(?:Tools?|Query) used|Operations that may fit)[ \t*_]*:[\s*_•-]*(?:` + ownItem + `(?:(?:,| and|, and)[ \t]*|[ \t]*\n[ \t]*[-*•][ \t]+))*` + "`?" + startsOf(toolNames()...) + `?` + "`?" + `[ \t]*(?:\([^\n)0-9]{0,80})?)` +
		`|(?:` + toolNamed + betweenTools + `)*` + markBefore + `(?:(?:` + ourTools + `)` + markAfter + `[ \t]*\([^\n)]{0,200}|` + startsOf(toolNames()...) + markAfter + `[ \t]*(?:\([^\n)]{0,80}\)?)?(?:[ \t]*[,;/]|[ \t]+a(?:nd?)?)?)?[ \t.*_)\]]*` +
		// A call: its name, then a bracket or a brace, then the first field's name
		"|[.\\[*_]*(?:" + startsOf("functions.") + "?|functions\\." + startsOf(toolNames()...) + "|(?:functions\\.)?(?:" + assistantTools + ")[*_`]*:?\\s*(?:(?:```)?" + startsOf("json") + "?\\s*)?(?:\\(\\s*\\{?|\\{)?\\s*[\"']?[A-Za-z_]*[\"']?\\s*[=:]?\\s*)" +
		`)\s*$` +
		// Markup, wherever it begins
		`|(?i:</?[ \t]*[a-z_:]*|<commentary[^\n>]*|<\|[a-z_|]*|<｜?|｜[A-Z]*|\bto=[a-z]*|\b(?:` + startsOf(strings.Split(ourTools, "|")...) + `|(?:` + ourTools + `)\(\s*[a-z_]*\s*=?\s*))$|` + startsOf("[TOOL_CALLS]") + `$` +
		`|\{\s*(?:"type"\s*:\s*"function"\s*,\s*)?(?:"[a-z]*(?:"\s*(?::\s*(?:"[a-z_]*(?:"\s*(?:,\s*(?:"[a-z]*"?\s*:?\s*)?)?)?)?)?)?)?$`)
)

// maxUndecided is more than an end that is still undecided can be long, but for a list of most of the tools, which can wait no longer.
const maxUndecided = 400

// toolNames are the names in assistantTools.
func toolNames() []string { return strings.Split(assistantTools, "|") }

// withoutLastTools is a reply without a last line of nothing but tools of Marmot, one of which the turn called. It stays where it may be the answer: the person asked which tools there are, or the text leads up to it with a colon.
func (r *review) withoutLastTools(text string) string {
	if len(r.called) == 0 || !onlyOurs.MatchString(text) {
		return text
	}
	at := lastTools.FindStringIndex(text)
	if at == nil || asksForTools.MatchString(r.asked) {
		return text
	}
	line := text[at[0]:]
	before := strings.TrimRight(text[:at[0]], " \t\r\n*_")
	if before == "" || strings.HasSuffix(before, ":") || !onlyOurs.MatchString(line) || !slices.ContainsFunc(oneTool.FindAllString(line, -1), func(name string) bool { return slices.Contains(r.called, name) }) {
		return text
	}
	return strings.TrimRight(text[:at[0]], " \t\r\n")
}

// withoutOpenFence is a text without a code block that was opened at its end, where what was in it was cut.
func withoutOpenFence(text string) string {
	if at := openFence.FindStringIndex(text); at != nil && strings.Count(text, "```")%2 == 1 {
		return strings.TrimRight(text[:at[0]], " \t\r\n")
	}
	return text
}

// showable is what can be shown of a reply still being written: without what the kept answer will not have, and without an end that may yet be such.
func (r *review) showable(partial string) string {
	text := r.withoutLastTools(withoutLeaks(partial))
	if (strings.Contains(text, " used") || strings.Contains(text, " may fit")) && ownList.MatchString(text) {
		// There is nothing else yet, and a list that turns out to be the whole answer is shown with it
		return ""
	}
	// What is undecided is short, so only the last lines are looked at
	from := strings.LastIndexByte(text[:max(len(text)-maxUndecided, 0)], '\n') + 1
	if at := undecided.FindStringIndex(text[from:]); at != nil {
		text = text[:from+at[0]]
	}
	return withoutOpenFence(strings.TrimRight(text, " \t\r\n"))
}
