package mediawiki

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func testSite() *site {
	return &site{
		Server: "https://wiki.example.com", Article: "/wiki/$1", Case: "first-letter",
		Namespaces: map[int]namespace{14: {ID: 14, Name: "Kategorie", Canonical: "Category"}},
		aliases:    map[string]int{"kategorie": 14, "category": 14, "datei": 6, "file": 6},
	}
}

func TestWikitextToMarkdown(t *testing.T) {
	in := `<!-- a hidden note -->{{Infobox|name={{nested|x}}}}
'''Orders''' is ''the'' pipeline<ref name="a">Source</ref>.<ref name="b" />

== Steps ==
=== Load ===
* Extract from [[Source system|the source]]
** with [[retry]]s
# First
; Term : Definition
: An indented line
See [https://example.com/docs the docs] or [https://example.com/raw].
[[Datei:Diagram.png|thumb|A [[nested]] caption]]
[[:Kategorie:Pipelines|all pipelines]]
[[Kategorie:Pipelines]]
[[Category:Other|sort key]]
<syntaxhighlight lang="sql">SELECT '''1''';</syntaxhighlight>
Line one<br />line two &amp; more&nbsp;text
__NOTOC__
{| class="wikitable"
|-
! Name !! Type
|-
| style="x" | id || int
|}
----`
	want := "**Orders** is *the* pipeline.\n\n" +
		"## Steps\n\n### Load\n\n" +
		"- Extract from [the source](https://wiki.example.com/wiki/Source_system)\n" +
		"  - with [retrys](https://wiki.example.com/wiki/Retry)\n" +
		"1. First\n" +
		"**Term**: Definition\n" +
		"> An indented line\n" +
		"See [the docs](https://example.com/docs) or <https://example.com/raw>.\n\n" +
		"[all pipelines](https://wiki.example.com/wiki/Kategorie:Pipelines)\n\n\n" +
		"```sql\nSELECT '''1''';\n```\n\n" +
		"Line one\nline two & more text\n\n" +
		"Name | Type\nid | int\n---"
	got := wikitextToMarkdown(in, testSite())
	assert.Equal(t, normalizeBlank(want), got)
}

func normalizeBlank(s string) string { return blankLines.ReplaceAllString(s, "\n\n") }

func TestWikitextToPlain(t *testing.T) {
	got := wikitextToPlain("'''Bold''' and [[Target|label]] and [https://x.example y].\n\n== H ==\nMore", testSite())
	assert.Equal(t, "Bold and label and y.\n\nH\n\nMore", got)
	assert.Equal(t, "Bold and label and y.", firstParagraph(got))
}

func TestWikitextUnbalancedMarkupIsKept(t *testing.T) {
	assert.Equal(t, "{{open and text", wikitextToPlain("{{open and text", nil))
	assert.Equal(t, "a [[b", wikitextToPlain("a [[b", nil))
}

func TestPageURL(t *testing.T) {
	s := testSite()
	assert.Equal(t, "https://wiki.example.com/wiki/Help:Contents_(old)", s.pageURL("Help:Contents (old)"))
	assert.Equal(t, "https://wiki.example.com/wiki/A%3Fb%26c", s.pageURL("A?b&c"))
	assert.Equal(t, "Pipelines", s.categoryName("Kategorie:pipelines"))
	assert.Equal(t, "Data platform", s.categoryName("category:data_platform"))
	assert.Equal(t, "Kategorie:Data platform", s.categoryTitle("data platform"))
}

func TestFirstParagraphCaps(t *testing.T) {
	long := ""
	for len(long) < 2*maxDescription {
		long += "word "
	}
	assert.LessOrEqual(t, len(firstParagraph(long)), maxDescription)
	assert.Equal(t, "", firstParagraph("\n\n  \n"))
}
