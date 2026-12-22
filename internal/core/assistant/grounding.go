package assistant

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/marmotdocs"
)

// A docs answer names where things are, such as **Account → API keys**, and gpt-oss named places no page it read named: "register a loopback redirect URI under **Settings → OAuth**", where the page said the client registers it itself. The prompt already asks for only the page's own names; a path the answer bolds is checked against the pages the turn read, and an answer with one they do not hold is asked for once more.

// boldSpan is a phrase the reply bolds.
var boldSpan = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)

// menuArrow is how a path through menus is written: an arrow, or > between words.
var menuArrow = regexp.MustCompile(`\s*(?:→|->|=>|›|>)\s*`)

// menuPath is a path through menus written the one way, lower case and with single spaces, so the reply's and a page's compare.
func menuPath(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(s, " ", " ")), " "))
	s = strings.NewReplacer("‑", "-", "‐", "-", " ", " ").Replace(s)
	return menuArrow.ReplaceAllString(s, " → ")
}

// ungroundedPaths are the menu paths a reply bolds that none of the pages read names, in the reply's order.
func ungroundedPaths(reply string, pages []*marmotdocs.Page) []string {
	if len(pages) == 0 {
		return nil
	}
	var read strings.Builder
	for _, p := range pages {
		read.WriteString(menuPath(strings.ReplaceAll(p.Text, "**", "")))
		read.WriteByte('\n')
	}
	text := read.String()
	var out []string
	for _, m := range boldSpan.FindAllStringSubmatch(reply, -1) {
		phrase := strings.TrimSpace(m[1])
		if !menuArrow.MatchString(phrase) || !strings.ContainsAny(phrase, "→>›") {
			continue
		}
		if !strings.Contains(text, menuPath(phrase)) {
			out = append(out, phrase)
		}
	}
	return out
}

// groundAgain is what the model hears when its docs answer named a place the pages it read do not.
func groundAgain(paths []string) string {
	return fmt.Sprintf("Your answer names %s, which the documentation you read does not name. Name only the screens, menus and settings the page names, where it says they are, and leave out what it does not say. Write your answer again, in full.", strings.Join(paths, " and "))
}

// pagesRead is the bundled pages at the addresses a turn read.
func pagesRead(docs *marmotdocs.Docs, urls []string) []*marmotdocs.Page {
	if docs == nil {
		return nil
	}
	var out []*marmotdocs.Page
	for _, u := range urls {
		if p, ok := docs.Page(u); ok {
			out = append(out, p)
		}
	}
	return out
}
