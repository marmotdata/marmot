package chat

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var tight = Limits{Text: 100, Title: 10, Body: 20, Fields: 2, FieldLabel: 5, FieldValue: 8, Card: 40, Buttons: 2, ButtonLabel: 6, ButtonBytes: 10, URL: 40}

func TestFitAcceptsWhatIsWithinEveryLimit(t *testing.T) {
	require.NoError(t, Fit(tight, Outgoing{Text: strings.Repeat("x", 100)}))
	require.NoError(t, Fit(tight, Outgoing{
		Card:    &Card{Title: "0123456789", Body: "**0123456789**", Fields: []Field{{"label", "12345678", ""}, {"l", "v", ""}}, URL: base, LinkLabel: "Open"},
		Buttons: []Button{{ID: "abcdefgh", Label: "Claim"}},
	}))
}

func TestFitRefusesWhatIsOver(t *testing.T) {
	for what, out := range map[string]Outgoing{
		"text":         {Text: strings.Repeat("x", 101)},
		"card title":   {Card: &Card{Title: "01234567890"}},
		"card body":    {Card: &Card{Body: strings.Repeat("x", 21)}},
		"card fields":  {Card: &Card{Fields: make([]Field, 3)}},
		"field label":  {Card: &Card{Fields: []Field{{Label: "labels"}}}},
		"field value":  {Card: &Card{Fields: []Field{{Value: "123456789"}}}},
		"card":         {Card: &Card{Title: "t", Table: &Table{Rows: [][]string{{strings.Repeat("x", 40)}}}}},
		"buttons":      {Text: "x", Buttons: []Button{{ID: "a", Label: "a"}, {ID: "b", Label: "b"}, {ID: "c", Label: "c"}}},
		"button label": {Text: "x", Buttons: []Button{{ID: "a", Label: "1234567"}}},
		"button id":    {Text: "x", Buttons: []Button{{ID: "123456789", Label: "a"}}},
		"link":         {Text: "x", Buttons: []Button{{URL: base + "/" + strings.Repeat("x", 40), Label: "a"}}},
	} {
		var large *TooLargeError
		require.ErrorAs(t, Fit(tight, out), &large, what)
		assert.Equal(t, what, large.What)
	}
}

func TestFitRefusesWhatMakesNoSense(t *testing.T) {
	require.ErrorIs(t, Fit(tight, Outgoing{}), ErrEmpty)
	require.ErrorIs(t, Fit(tight, Outgoing{Text: " \u200b "}), ErrEmpty)
	require.ErrorIs(t, Fit(tight, Outgoing{Card: &Card{}}), ErrEmpty)
	for _, b := range []Button{{Label: "x"}, {ID: "a", URL: base, Label: "x"}, {ID: "a b", Label: "x"}, {ID: "a", Label: " "}, {URL: "javascript:alert(1)", Label: "x"}, {URL: "https://u:p@h.example", Label: "x"}, {URL: "/relative", Label: "x"}} {
		require.Error(t, Fit(tight, Outgoing{Text: "x", Buttons: []Button{b}}), "%+v", b)
	}
	require.Error(t, Fit(tight, Outgoing{Card: &Card{Title: "x", URL: "tg://user?id=1"}}))
	require.Error(t, Fit(tight, Outgoing{Card: &Card{Title: "x", Fields: []Field{{Value: "x", URL: "javascript:x"}}}}))
	boom := errors.New("too many blocks")
	require.ErrorIs(t, Fit(Limits{Check: func(Outgoing) error { return boom }}, Outgoing{Text: "x"}), boom)
}

func TestInterval(t *testing.T) {
	l := Limits{EditInterval: time.Second}
	assert.Equal(t, time.Second, l.Interval(false))
	l.GroupEditInterval = 3 * time.Second
	assert.Equal(t, 3*time.Second, l.Interval(false))
	assert.Equal(t, time.Second, l.Interval(true))
}

func TestButtonID(t *testing.T) {
	id, ok := ButtonID(ButtonData("abc_-1"))
	assert.True(t, ok)
	assert.Equal(t, "abc_-1", id)
	for _, s := range []string{"abc", "m:", "m:a b", "x:abc", "m:" + strings.Repeat("a", 61)} {
		_, ok := ButtonID(s)
		assert.False(t, ok, s)
	}
}

func TestPlain(t *testing.T) {
	rows := make([][]string, 8)
	for i := range rows {
		rows[i] = []string{"r`1", "@all"}
	}
	c := &Card{Title: "Costs **up**", Body: "By `team`.", Fields: []Field{{"Owner", "[x](https://evil.example)", ""}, {"Asset", "orders", base + "/a"}}, Table: &Table{Columns: []string{"a", "b"}, Rows: rows, More: 4}, URL: base + "/runs/1", LinkLabel: "Open the run"}
	text := Plain(c, 2000)
	assert.Equal(t, "b{Costs **up**}\n\nBy c{team}.\n\nOwner: c{[x](https://evil.example)}\nAsset: <orders|"+base+"/a>\n\npre(){a | b"+strings.Repeat("\nr`1 | @all", 5)+"}\n\n7 more rows\n\n<Open the run|"+base+"/runs/1>", show(Parse(text, ParseOptions{LinkBase: base})))
	require.NoError(t, Fit(Limits{Text: 2000}, Outgoing{Text: text, LinkBase: base}))

	for limit := 1; limit < 700; limit += 7 {
		got := Plain(c, limit)
		assert.LessOrEqual(t, len([]rune(got)), limit)
		if limit > 200 {
			assert.Contains(t, Visible(got, base), "Open the run")
		}
		if limit > 200 && len(got) < len(text) {
			assert.Contains(t, got, "(shortened)")
		}
	}
	assert.Empty(t, Plain(nil, 10))
}
