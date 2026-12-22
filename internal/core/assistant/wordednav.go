package assistant

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/marmotdocs"
)

// navigateLine is a reply's last line when all it says is where to go, the way gpt-oss writes navigate in words instead of calling it: "navigate to API reference", or as a link, "[navigate to Single sign-on page](/settings/sso)". A link to a page that does not exist leaves only its words, so the person read "navigate to API reference" as the end of the answer.
var navigateLine = regexp.MustCompile(`(?i)^[\s>*_•-]*\[?[\s*_]*navigate\s+to\s+(.+?)[\s*_]*(?:\]\(\s*([^)\s]*)\s*\))?[\s.:*_]*$`)

// arrowNavigate is the same line the other way round, as gpt-oss also writes it: "**Next step:** Create or view your API key → navigate", its spaces often narrow no-break ones.
var arrowNavigate = regexp.MustCompile(`(?i)^[\s\p{Zs}>*_•-]*(.+?)[\s\p{Zs}*_]*(?:→|->|⇒)[\s\p{Zs}*_]*navigate[\s\p{Zs}.*_]*$`)

// fillerWords are the words around a page's name in such a line, which name no page.
var fillerWords = map[string]bool{"page": true, "marmot": true, "doc": true, "docs": true, "documentation": true, "section": true, "screen": true, "tab": true, "guide": true}

// trailingNavigate splits off a reply's last line when it only says to navigate somewhere: the reply without it, the words it named the page by and the link it gave, if any.
func trailingNavigate(text string) (rest, label, dest string, ok bool) {
	trimmed := strings.TrimRight(text, " \t\r\n")
	cut := strings.LastIndex(trimmed, "\n")
	m := navigateLine.FindStringSubmatch(trimmed[cut+1:])
	if m == nil {
		if m = arrowNavigate.FindStringSubmatch(trimmed[cut+1:]); m == nil {
			return text, "", "", false
		}
		m = append(m, "")
	}
	label = strings.NewReplacer("*", "", "_", "", "`", "", "\u202f", " ", "\u00a0", " ").Replace(m[1])
	// A lead such as "Next step:" names no page
	if _, after, ok := strings.Cut(label, ": "); ok {
		label = after
	}
	label = strings.Trim(label, " \t.:[]")
	label = strings.TrimPrefix(strings.TrimPrefix(label, "the "), "The ")
	if strings.HasSuffix(strings.ToLower(label), " page") {
		label = label[:len(label)-len(" page")]
	}
	if r := []rune(label); len(r) > 0 {
		label = strings.ToUpper(string(r[0])) + string(r[1:])
	}
	return strings.TrimRight(trimmed[:cut+1], " \t\r\n"), truncate(oneLine(label), 60), m[2], true
}

// nameTokens are the words that name a page, as the docs search compares them, without the filler around a name.
func nameTokens(s string) []string {
	var out []string
	for _, t := range marmotdocs.Tokens(strings.ReplaceAll(s, "-", " ")) {
		if !fillerWords[t] {
			out = append(out, t)
		}
	}
	return out
}

// pageNamed is the page of Marmot a name means, when it is a page's own name: the last part of a route with no parameters, such as members for /settings/members or API keys for /account/api-keys. Where two routes share a name the shorter one is the page.
func pageNamed(name string) (string, bool) {
	want := nameTokens(name)
	if len(want) == 0 {
		return "", false
	}
	best := ""
	for _, p := range pagePatterns {
		if strings.Contains(p, "[") || p == "/" {
			continue
		}
		segs := pathSegments(p)
		if slices.Equal(nameTokens(segs[len(segs)-1]), want) && (best == "" || len(p) < len(best)) {
			best = p
		}
	}
	return best, best != ""
}

// docsNamed is the page of the documentation a name means: the best match for it that the turn read, then a page titled so, then the best match when its title holds every word of the name.
func docsNamed(docs *marmotdocs.Docs, name string, read []string) (*marmotdocs.Page, bool) {
	want := nameTokens(name)
	if docs == nil || len(want) == 0 {
		return nil, false
	}
	var pages []*marmotdocs.Page
	for _, h := range docs.Search(strings.Join(want, " "), maxDocsHits) {
		if p, ok := docs.Page(h.URL); ok {
			pages = append(pages, p)
		}
	}
	for _, p := range pages {
		if slices.Contains(read, p.URL) {
			return p, true
		}
	}
	for _, p := range docs.Pages() {
		if slices.Equal(nameTokens(p.Title), want) {
			return p, true
		}
	}
	if len(pages) > 0 {
		title := nameTokens(pages[0].Title)
		if !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(title, w) }) {
			return pages[0], true
		}
	}
	return nil, false
}

// wordedPage is what a last line that says to navigate somewhere becomes: a button to the page of Marmot it names, or a link to the page of the documentation it names when the reply does not link it already. A page it names that is neither is dropped with the line, never shown as words.
type wordedPage struct {
	path, label string
	docs        *marmotdocs.Page
}

// resolveWorded finds the page a navigate written in words means, by the link it gave and then by its name. read is the documentation pages the turn read.
func resolveWorded(docs *marmotdocs.Docs, label, dest string, read []string) (wordedPage, bool) {
	if dest != "" {
		if p, ok := cleanPath(dest); ok {
			return wordedPage{path: p, label: label}, true
		}
		if docs != nil {
			if p, ok := docs.Page(dest); ok {
				return wordedPage{docs: p}, true
			}
		}
	}
	if p, ok := pageNamed(label); ok {
		return wordedPage{path: p, label: label}, true
	}
	if p, ok := docsNamed(docs, label, read); ok {
		return wordedPage{docs: p}, true
	}
	return wordedPage{}, false
}
