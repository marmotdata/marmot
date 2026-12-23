package discord

import (
	"encoding/json"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const base = "https://marmot.example.com"

func TestMarkdown(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"formats", "**bold** and *slanted* and ~~gone~~", "**bold** and *slanted* and ~~gone~~"},
		{"formats inside each other", "**a *b* c**", "**a *b* c**"},
		{"heading and list", "# Title\n- one\n- two", "### Title\n• one\n• two"},
		{"quote", "> said", "> said"},
		{"code", "run `a_b`", "run `a_b`"},
		{"code with a backtick", "``a`b``", "`` a`b ``"},
		{"block", "```sql\nselect 1\n```", "```sql\nselect 1\n```"},
		{"empty block", "```\n```\nafter", "```\n \n```\nafter"},
		{"block that holds the mark", "````\na ``` @everyone\n````", "```\na ''' @everyone\n```"},
		{"own link", "[Orders](" + base + "/a/1)", "[Orders](<" + base + "/a/1>)"},
		{"own address", base + "/a/1", "<" + base + "/a/1>"},
		{"own link with an address as its label", "[https://evil.test](" + base + "/a)", "`https://evil.test` (<" + base + "/a>)"},
		{"other link", "[Orders](https://evil.test)", "Orders (`https://evil.test`)"},
		{"everyone", "hi @everyone", "hi `@everyone`"},
		{"mention", `hi \<@42>`, "hi \\<`@42`>"},
		{"channel, time and emoji", "<#1> <t:1:R> <:x:1> </go:1>", `\<#1> \<t:1:R> \<:x:1> \</go:1>`},
		{"marks from data", chat.Escape("**x** _y_ ||z|| # - `q`"), "\\*\\*x\\*\\* \\_y\\_ \\|\\|z\\|\\| # - \\`q\\`"},
		{"start of a line", chat.Escape("# x") + "\n" + chat.Escape("-# small") + "\n" + chat.Escape("> q"), "\\# x\n\\-# small\n\\> q"},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, markdown(tc.in, base)) })
	}
}

var (
	seenBlock  = regexp.MustCompile("(?s)^```(?:[A-Za-z0-9_+.#-]+\\n)?\\n*[^\\n].*?\\n*```")
	seenOwn    = regexp.MustCompile(`^<` + regexp.QuoteMeta(base) + `/[^>]*>`)
	seenEscape = regexp.MustCompile(`^\\[^0-9A-Za-z\s]`)
	seenTicks  = regexp.MustCompile("^`+")
	seenLive   = regexp.MustCompile(`(?i)[a-z]://\S|@\w|<[@#:/t]|evil\.test`)
)

// liveIn reads a message from its start, as Discord does, and returns what would be live outside code, escapes and Marmot's own links.
func liveIn(s string) string {
	var rest strings.Builder
	for s != "" {
		n := 0
		for _, re := range []*regexp.Regexp{seenBlock, seenEscape, seenOwn} {
			if n = len(re.FindString(s)); n > 0 {
				break
			}
		}
		if ticks := seenTicks.FindString(s); n == 0 && ticks != "" {
			n = len(ticks)
			// The code ends at the next run of as many backticks.
			for i := n; i < len(s); {
				run := len(seenTicks.FindString(s[i:]))
				if run == len(ticks) {
					n = i + run
					break
				}
				i += max(run, 1)
			}
		}
		if n > 0 {
			rest.WriteByte(' ')
		} else {
			n = 1
			rest.WriteByte(s[0])
		}
		s = s[n:]
	}
	return seenLive.FindString(rest.String())
}

func TestTheReaderInTheseTestsSeesWhatIsLive(t *testing.T) {
	for _, s := range []string{"@everyone", "`a` <@42>", "``` ``` https://evil.test", "`a\\` <#1>", "[x](<https://evil.test>)"} {
		assert.NotEmpty(t, liveIn(s), s)
	}
}

func TestNothingFromDataBecomesLive(t *testing.T) {
	pieces := []string{"@everyone", "<@42>", "<@&501>", "<#111>", "https://evil.test/x", "evil.test", "[a](https://evil.test)", "[a](" + base + "/x)", "`", "``", "```", "*", "**", "_", "~~", "\n", " ", "a", "|", "<", ">", "\\", "[", "]", "(", ")", "# ", "- ", "@", "\u200b", "<https://evil.test>", "</go:1>"}
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same texts each time
	for range 2000 {
		var b strings.Builder
		for range 1 + r.IntN(9) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		in := b.String()
		for how, out := range map[string]string{"text": markdown(in, base), "escaped": markdown(chat.Escape(in), base), "span": markdown(chat.CodeSpan(in), base), "block": markdown(chat.CodeBlock(in), base), "plain": plain(in), "link": link(chat.PlainText(in), base+"/x")} {
			require.Empty(t, liveIn(out), "%s of %q reads %q", how, in, out)
		}
	}
}

func bigCard() chat.Card {
	return chat.Card{Title: "Orders", Body: "Twelve **rows**", Tone: chat.ToneWarning, URL: base + "/a/1",
		Fields: []chat.Field{{Label: "Owner", Value: "@everyone"}, {Label: "", Value: ""}, {Label: "Table", Value: "orders", URL: base + "/a/2"}},
		Table:  &chat.Table{Columns: []string{"id", "note"}, Rows: [][]string{{"1", "```@here"}}, More: 3}}
}

func TestCardsAreEmbedsAndButtons(t *testing.T) {
	card := bigCard()
	b := render(chat.Outgoing{Card: &card, LinkBase: base, Buttons: []chat.Button{{ID: "a1", Label: "Approve", Style: chat.StylePrimary}, {ID: "d1", Label: "Deny", Style: chat.StyleDanger}, {ID: "c1", Label: "Claim"}}})
	assert.Empty(t, b.Content)
	require.Len(t, b.Embeds, 1)
	assert.Equal(t, embed{
		Title: "Orders", Color: tones[chat.ToneWarning],
		Description: "Twelve **rows**\n```\nid | note\n1 | '''@here\n```\n3 more rows",
		Fields:      []embedField{{Name: "Owner", Value: "`@everyone`", Inline: true}, {Name: "\u200b", Value: "` `", Inline: true}, {Name: "Table", Value: "[orders](<" + base + "/a/2>)", Inline: true}},
	}, b.Embeds[0])
	assert.Equal(t, []component{{Type: typeRow, Components: []component{
		{Type: typeButton, Style: styleLink, Label: "Open in Marmot", URL: base + "/a/1"},
		{Type: typeButton, Style: stylePrimary, Label: "Approve", CustomID: "m:a1"},
		{Type: typeButton, Style: styleDanger, Label: "Deny", CustomID: "m:d1"},
		{Type: typeButton, Style: styleSecondary, Label: "Claim", CustomID: "m:c1"},
	}}}, b.Components)
	raw, err := json.Marshal(b)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"allowed_mentions":{"parse":[],"replied_user":false}`)
}

func TestButtonsFillRowsOfFive(t *testing.T) {
	out := chat.Outgoing{Text: "pick"}
	for range 25 {
		out.Buttons = append(out.Buttons, chat.Button{ID: "x", Label: "x"})
	}
	require.NoError(t, chat.Fit(New().Limits(), out))
	b := render(out)
	require.Len(t, b.Components, 5)
	for _, row := range b.Components {
		assert.Len(t, row.Components, 5)
	}
}

func TestWhatIsOverALimitIsRefused(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	fields := func(n, value int) []chat.Field {
		return repeated(n, chat.Field{Label: "l", Value: x(value)})
	}
	card := func(c chat.Card) chat.Outgoing { return chat.Outgoing{Card: &c} }
	button := func(b chat.Button) chat.Outgoing { return chat.Outgoing{Text: "x", Buttons: []chat.Button{b}} }
	for _, tc := range []struct {
		name string
		out  chat.Outgoing
		fits bool
	}{
		{"text", chat.Outgoing{Text: x(2000)}, true},
		{"text over", chat.Outgoing{Text: x(2001)}, false},
		{"text whose escapes are over", chat.Outgoing{Text: chat.Escape(strings.Repeat("*", 1001))}, false},
		{"text of emoji", chat.Outgoing{Text: strings.Repeat("\U0001F600", 1001)}, false},
		{"title", card(chat.Card{Title: x(256)}), true},
		{"title over", card(chat.Card{Title: x(257)}), false},
		{"title whose escapes are over", card(chat.Card{Title: strings.Repeat("_", 129)}), false},
		{"body", card(chat.Card{Body: x(4096)}), true},
		{"body over", card(chat.Card{Body: x(4097)}), false},
		{"body and table over", card(chat.Card{Body: x(3000), Table: &chat.Table{Columns: []string{x(1100)}}}), false},
		{"fields", card(chat.Card{Fields: fields(25, 100)}), true},
		{"fields over", card(chat.Card{Fields: fields(26, 1)}), false},
		{"field value", card(chat.Card{Fields: fields(1, 1024)}), true},
		{"field value over", card(chat.Card{Fields: fields(1, 1025)}), false},
		{"field value whose address is over", card(chat.Card{Fields: []chat.Field{{Label: "l", Value: x(900), URL: base + "/" + x(200)}}}), false},
		{"field label over", card(chat.Card{Fields: []chat.Field{{Label: x(257), Value: "v"}}}), false},
		{"whole card over", card(chat.Card{Body: x(3000), Fields: fields(3, 1024)}), false},
		{"button", button(chat.Button{ID: x(60), Label: x(80)}), true},
		{"button label over", button(chat.Button{ID: "a", Label: x(81)}), false},
		{"button address", button(chat.Button{Label: "a", URL: base + "/" + x(512-len(base)-1)}), true},
		{"button address over", button(chat.Button{Label: "a", URL: base + "/" + x(512-len(base))}), false},
		{"buttons over", chat.Outgoing{Text: "x", Buttons: repeated(26, chat.Button{ID: "a", Label: "a"})}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := chat.Fit(New().Limits(), tc.out)
			if tc.fits {
				require.NoError(t, err)
				return
			}
			var large *chat.TooLargeError
			require.ErrorAs(t, err, &large)
		})
	}
}

func repeated[T any](n int, v T) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = v
	}
	return out
}
