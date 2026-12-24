package chat

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const base = "https://marmot.example.com"

// show writes blocks in a form that is easy to read in a test: b, i, s and c mark formats and a link is <label|address>.
func show(blocks []Block) string {
	var b strings.Builder
	for i, bl := range blocks {
		if i > 0 {
			b.WriteByte('\n')
		}
		switch bl.Kind {
		case Pre:
			b.WriteString("pre(" + bl.Lang + "){" + bl.Text + "}")
			continue
		case Heading:
			b.WriteString("H:")
		case Quoted:
			b.WriteString("Q:")
		case Line:
		}
		for _, s := range bl.Spans {
			t := s.Text
			if s.URL != "" {
				t = "<" + t + "|" + s.URL + ">"
			}
			for _, f := range []struct {
				f Format
				n string
			}{{Code, "c"}, {Strike, "s"}, {Italic, "i"}, {Bold, "b"}} {
				if s.Format&f.f != 0 {
					t = f.n + "{" + t + "}"
				}
			}
			b.WriteString(t)
		}
	}
	return b.String()
}

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                             "plain",
		"a **b** c":                         "a b{b} c",
		"a *b* _c_ __d__ ~~e~~":             "a i{b} i{c} b{d} s{e}",
		"**a *b* c**":                       "b{a }b{i{b}}b{ c}",
		"***both***":                        "b{i{both}}",
		"2 * 3 * 4 and snake_case_name":     "2 * 3 * 4 and snake_case_name",
		"2*3*4":                             "2*3*4",
		"**open":                            "**open",
		"`a **b**` c":                       "c{a **b**} c",
		"``a ` b``":                         "c{a ` b}",
		"**a `x**` b**":                     "b{a }c{x**}b{ b}",
		`\*a\* \[b\](c)`:                    "*a* [b](c)",
		"# Title #":                         "H:Title",
		"#382 is open":                      "#382 is open",
		"> said\n> - more":                  "Q:said\nQ:• more",
		"- one\n  * two\n1. three":          "• one\n  • two\n1. three",
		"```sql\nselect *\n```\nafter":      "pre(sql){select *}\nafter",
		"```\nopen":                         "pre(){open}",
		"````\n```\n````":                   "pre(){```}",
		"```x y```":                         "c{x y}",
		"| a | b |\n|---|:-:|\n| 1 | `2` |": "pre(){a | b\n1 | 2}",
		"[Orders](/assets/1)":               "<Orders|" + base + "/assets/1>",
		"[Orders](" + base + "/a?b=c)":      "<Orders|" + base + "/a?b=c>",
		"see " + base + "/a.":               "see <" + base + "/a|" + base + "/a>.",
		"[**x**](/a)":                       "<**x**|" + base + "/a>",
		"![pic](/a.png)":                    "!<pic|" + base + "/a.png>",
	} {
		assert.Equal(t, want, show(Parse(in, ParseOptions{LinkBase: base})), "%q", in)
	}
}

func TestTextLinksOnlyToThisMarmot(t *testing.T) {
	for _, target := range []string{
		"https://evil.example/x", "http://marmot.example.com/x", "https://marmot.example.com.evil.example/", "https://marmot.example.com:8443/",
		"https://user@marmot.example.com/", "https://marmot.example.com@evil.example/", "//evil.example/", "javascript:alert(1)", "tg://user?id=1", "evil.example", "/\\evil.example",
		"https:marmot.example.com", "data:text/html,x", "mailto:a@b.example",
	} {
		for _, bl := range Parse("[Open]("+target+") and "+target, ParseOptions{LinkBase: base}) {
			for _, s := range bl.Spans {
				assert.Empty(t, s.URL, "%s", target)
				if strings.Contains(s.Text, "evil") {
					assert.Equal(t, Code, s.Format, "%s", target)
				}
			}
		}
	}
	for _, bl := range Parse("[Open](/x) "+base+"/x", ParseOptions{}) {
		for _, s := range bl.Spans {
			assert.Empty(t, s.URL, "without a base there are no links")
		}
	}
	sub := show(Parse("[a](/x) [b]("+base+"/team/y) [c]("+base+"/teams) [d]("+base+"/team/../z)", ParseOptions{LinkBase: base + "/team/"}))
	assert.Contains(t, sub, "<a|"+base+"/team/x>")
	assert.Contains(t, sub, "<b|"+base+"/team/y>")
	assert.NotContains(t, sub, "<c|")
	assert.NotContains(t, sub, "<d|")
}

func TestWhatAppsMakeLiveIsShownAsCode(t *testing.T) {
	for in, want := range map[string]string{
		"ask @everyone now":            "ask c{@everyone} now",
		"@**name** x":                  "c{@name} x",
		"@\u200bname":                  "c{@name}",
		"ana@example.com, or":          "c{ana@example.com}, or",
		"go to evil.example/path.":     "go to c{evil.example/path}.",
		"**evil**.example":             "c{evil.example}",
		"see (https://evil.example/a)": "see (c{https://evil.example/a})",
		"at 192.0.2.7:8080 today":      "at c{192.0.2.7:8080} today",
		"evil。example":                 "c{evil。example}",
		"xn--80ak6aa92e.xn--p1ai":      "c{xn--80ak6aa92e.xn--p1ai}",
		"3.5GB, e.g. 1.2 or v1.2.3":    "3.5GB, e.g. 1.2 or v1.2.3",
		"The end. The start":           "The end. The start",
		"tel:+15550100":                "c{tel:+15550100}",
	} {
		assert.Equal(t, want, show(Parse(in, ParseOptions{LinkBase: base})), "%q", in)
	}
	cmd := regexp.MustCompile(`/[a-z]+`)
	assert.Equal(t, "run c{/new} or c{a@b} c{/ask}", show(Parse("run /new or a@b /ask", ParseOptions{Literal: cmd})))
	cmd = regexp.MustCompile(`(?:^|\W)(/[a-z]+)`)
	assert.Equal(t, "c{/a} c{/b} and/or", show(Parse("/a /b and/or", ParseOptions{Literal: cmd})), "only the group is shown as code")
}

func TestEscapedDataIsShownAsItIs(t *testing.T) {
	for _, data := range []string{"**bold** _it_ ~~s~~ `c`", "[x](https://evil.example)", "# title", "> quote", "- item", "```", "| a | b |", `back\slash \* end\`, "<b>&amp;</b>", "@here <!channel> <@1>"} {
		blocks := Parse(Escape(data), ParseOptions{LinkBase: base})
		require.Len(t, blocks, 1, "%q", data)
		assert.Equal(t, Line, blocks[0].Kind, "%q", data)
		var text strings.Builder
		for _, s := range blocks[0].Spans {
			text.WriteString(s.Text)
			assert.Empty(t, s.URL)
			assert.Zero(t, s.Format&^Code)
		}
		assert.Equal(t, data, text.String())
	}
	assert.Equal(t, "a b", Visible(Escape("a\nb"), ""))
	assert.Equal(t, "c{a 'b' [x](y) @z}", show(Parse(CodeSpan("a\n`b` [x](y) @z"), ParseOptions{})))
	assert.Equal(t, "<a](b) @x|"+base+"/a%28b%29?q=1%20\u00e9>", show(Parse(Link("a](b)\n@x", base+"/a(b)?q=1 \u00e9"), ParseOptions{LinkBase: base})))
	assert.Equal(t, "` `", CodeSpan("\u200b"))
	assert.Equal(t, "pre(){a\n''' b}\nc", show(Parse(CodeBlock("a\n``` b")+"\nc", ParseOptions{})))
	assert.Equal(t, "abc", PlainText("a\u202eb\x00c"))
}

// TestParseIsLinearOnHostileText counts the characters the reader of a line looks at, since a time depends on what else the machine does. Four times the text takes four times as many; a quadratic read takes 16 times.
func TestParseIsLinearOnHostileText(t *testing.T) {
	steps := func(text string) int {
		p := &inline{base: linkBase(base)}
		p.parse(text, 0)
		return p.steps
	}
	for _, s := range []string{"*a ", "[", "[a](", "`", "`` ` ", "_a *b ~~c ", "**", "a@", "a.", "\\", "***a", "[a]( ` ", "** ", "~~~~a "} {
		short, long := steps(strings.Repeat(s, 20_000/len(s))), steps(strings.Repeat(s, 80_000/len(s)))
		t.Logf("%q: %d and %d", s, short, long)
		require.Less(t, long, 6*short, "%q", s)

		// Work that is not counted shows in the time. The two take turns and the fastest of each counts, so a busy machine costs more turns while a quadratic read stays 16 times as long.
		least := map[int]time.Duration{20_000: time.Hour, 80_000: time.Hour}
		for turn, began := 1, time.Now(); ; turn++ {
			for size := range least {
				text, start := strings.Repeat(s, size/len(s)), time.Now()
				Parse(text, ParseOptions{LinkBase: base})
				Settled(text)
				least[size] = min(least[size], time.Since(start))
			}
			if turn >= 3 && (least[80_000] < 100*time.Millisecond || least[80_000] < 10*least[20_000]) {
				break
			}
			require.False(t, turn >= 3 && time.Since(began) > 20*time.Second, "%q: the fastest of %d readings each: %v", s, turn, least)
		}
	}
}

func TestSettled(t *testing.T) {
	for in, want := range map[string]string{
		"done **bold** and":                  "done **bold** and",
		"half **bo":                          "half ",
		"half **":                            "half ",
		"half `co":                           "half ",
		"a [link](/as":                       "a ",
		"a [lin":                             "a ",
		"a\n``":                              "a\n",
		"a\n```sq":                           "a\n",
		"a\n```sql\n":                        "a\n```sql\n",
		"a\n```\ncode\n``":                   "a\n```\ncode\n",
		"a\n```\ncode\n```":                  "a\n```\ncode\n```",
		"a\n```\n**code":                     "a\n```\n**code",
		"end\\":                              "end",
		"2 * 3":                              "2 * 3",
		"`open\nnext line":                   "`open\nnext line",
		"**a** " + `\*b`:                     "**a** " + `\*b`,
		"x *" + strings.Repeat("long ", 100): "x *" + strings.Repeat("long ", 100),
	} {
		assert.Equal(t, want, Settled(in), "%q", in)
	}
}
