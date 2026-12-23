package chat

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func visibleSize(s string) int { return utf8.RuneCountInString(Visible(s, base)) }

func TestSplitPrefersParagraphsThenLinesThenWords(t *testing.T) {
	a, b := strings.Repeat("a", 50), strings.Repeat("b", 50)
	parts, more := Split(a+"\n"+a[:10]+"\n\n"+b, 80, 0, visibleSize)
	assert.Equal(t, []string{a + "\n" + a[:10], b}, parts)
	assert.False(t, more)
	parts, _ = Split(a+"\n"+b, 80, 0, visibleSize)
	assert.Equal(t, []string{a, b}, parts)
	parts, _ = Split(a+" "+b, 80, 0, visibleSize)
	assert.Equal(t, []string{a, b}, parts)
	parts, _ = Split(strings.Repeat("x", 200), 80, 0, visibleSize)
	assert.Equal(t, []string{strings.Repeat("x", 80), strings.Repeat("x", 80), strings.Repeat("x", 40)}, parts)
	parts, more = Split(strings.Repeat("x", 200), 80, 2, visibleSize)
	assert.Len(t, parts, 2)
	assert.True(t, more)
	parts, more = Split(" \n ", 80, 2, visibleSize)
	assert.Empty(t, parts)
	assert.False(t, more)
}

func TestSplitClosesAndReopensACodeBlock(t *testing.T) {
	line := strings.Repeat("c", 30)
	parts, _ := Split("Intro\n```sql\n"+line+"\n"+line+"\n"+line+"\n```\nAfter", 80, 0, visibleSize)
	require.Len(t, parts, 2)
	assert.Equal(t, "Intro\n```sql\n"+line+"\n"+line+"\n```", parts[0])
	assert.Equal(t, "```sql\n"+line+"\n```\nAfter", parts[1])
}

func TestSplitClosesAndReopensFormatsAndKeepsLinksWhole(t *testing.T) {
	word := strings.Repeat("w", 9) + " "
	parts, _ := Split("**"+strings.Repeat(word, 7)+"`"+strings.Repeat(word, 7)+"`end**", 70, 0, visibleSize)
	for _, p := range parts {
		for _, bl := range Parse(p, ParseOptions{}) {
			for _, s := range bl.Spans {
				assert.NotZero(t, s.Format&(Bold|Code), "%q in %q", s.Text, p)
				assert.NotContains(t, s.Text, "*")
				assert.NotContains(t, s.Text, "`")
			}
		}
	}
	link := "[the orders table with a long name](/assets/1)"
	parts, _ = Split(strings.Repeat("w", 50)+" "+link, 70, 0, visibleSize)
	assert.Equal(t, []string{strings.Repeat("w", 50), link}, parts)
	parts, _ = Split("> "+strings.Repeat(word, 14), 70, 0, visibleSize)
	for _, p := range parts {
		assert.True(t, strings.HasPrefix(p, "> "), p)
	}
}

func TestSplitKeepsACharacterWhole(t *testing.T) {
	family := "\U0001F468\u200d\U0001F469\u200d\U0001F467"
	parts, _ := Split(strings.Repeat(family, 40), 64, 0, visibleSize)
	for _, p := range parts {
		assert.Zero(t, utf8.RuneCountInString(p)%5, "%q", p)
	}
}

// squash drops what a cut may change: white space, which it takes away, and list and quote marks.
func squash(s string) string { return strings.Join(strings.Fields(s), "") }

// TestSplitLosesNothing builds texts of every kind of markup and checks that each part fits, that together they read as the whole did and that nothing that was code or escaped is ever anything else.
func TestSplitLosesNothing(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a fixed seed keeps the test the same
	words := []string{"orders", "é", "日本語", "**bold words here**", "*it*", "`code @x`", "[a link](/assets/1)", "\\*", "\\@who", "~~gone~~", "2 * 3", "@name", "evil.example", "**bold `code` in**", "🙂", strings.Repeat("long", 30)}
	for range 150 {
		var b strings.Builder
		for range 1 + r.IntN(12) {
			switch r.IntN(6) {
			case 0:
				b.WriteString("```go\n")
				for range r.IntN(8) {
					b.WriteString(strings.Repeat("x := *y ", r.IntN(12)) + "\n")
				}
				b.WriteString("```\n")
			case 1:
				b.WriteString("\n")
			default:
				b.WriteString([]string{"", "", "- ", "> ", "## "}[r.IntN(5)])
				for range 1 + r.IntN(25) {
					b.WriteString(words[r.IntN(len(words))] + " ")
				}
				b.WriteString("\n")
			}
		}
		text, limit := b.String(), 64+r.IntN(300)
		parts, more := Split(text, limit, 0, visibleSize)
		require.False(t, more)
		var got strings.Builder
		for _, p := range parts {
			require.LessOrEqual(t, visibleSize(p), limit, "part %q of\n%s", p, text)
			got.WriteString(Visible(p, base))
		}
		require.Equal(t, squash(Visible(text, base)), squash(got.String()), "limit %d, text\n%s\nparts %q", limit, text, parts)
		require.Equal(t, code(text), code(parts...), "limit %d, text\n%s\nparts %q", limit, text, parts)
	}
}

func code(texts ...string) string {
	var b strings.Builder
	for _, t := range texts {
		for _, bl := range Parse(t, ParseOptions{LinkBase: base}) {
			b.WriteString(bl.Text)
			for _, s := range bl.Spans {
				if s.Format&Code != 0 {
					b.WriteString(s.Text)
				}
			}
		}
	}
	return squash(b.String())
}

func FuzzSplit(f *testing.F) {
	f.Add("**a `b** c` [x](/y) \\", 70)
	f.Add("```\n```\n````x\n", 64)
	f.Fuzz(func(t *testing.T, s string, limit int) {
		if len(s) > 4000 {
			return
		}
		limit = 64 + max(limit, 0)%500
		parts, _ := Split(s, limit, 0, visibleSize)
		for _, p := range parts {
			if visibleSize(p) > limit {
				t.Fatalf("part of %d over %d: %q", visibleSize(p), limit, p)
			}
		}
		Settled(s)
	})
}

func TestSplitFitsHostileText(t *testing.T) {
	for _, s := range []string{"*a ", "[", "[a](", "`", "`` ` ", "_a *b ~~c ", "**", "a@", "\\", "***a", "[a]( ` ", "```\n", "```a\n", "\n", " ", "| a |\n", "[" + strings.Repeat("a", 5000) + "](/x)", "**a `b` c** ", "`" + strings.Repeat("a ", 3000) + "`"} {
		text := strings.Repeat(s, max(20_000/len(s), 2))
		parts, _ := Split(text, 4096, 6, visibleSize)
		for _, p := range parts {
			assert.LessOrEqual(t, visibleSize(p), 4096, "%.20q", s)
		}
	}
}
